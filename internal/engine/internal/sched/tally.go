package sched

import (
	"context"
	"errors"
	"io"

	"github.com/srliao/snzbd/internal/core/article"
	"github.com/srliao/snzbd/internal/metrics"
)

type segState uint8

const (
	// segHeld is a recovery volume segment nobody asked for yet.
	segHeld segState = iota
	segQueued
	segInFlight
	segDone
	segLost
)

type ref struct{ file, seg int }

type evKind uint8

const (
	evHead     evKind = iota // segment 0 is on disk
	evLost                   // a segment is missing or damaged for good
	evComplete               // every requested segment of the file is done or lost
)

type event struct {
	kind      evKind
	file, seg int
}

// maxTries bounds fetches of an article whose error is neither missing nor
// storage nor provider trouble, such as a timeout on every provider.
const maxTries = 3

type fetched struct {
	res     article.Result
	err     error
	storage bool
}

// writer remembers the first write error, so a Fetch error is classed as
// storage trouble no matter how the pool wraps it.
type writer struct {
	w   io.WriterAt
	err error
}

func (w *writer) WriteAt(p []byte, off int64) (int, error) {
	n, err := w.w.WriteAt(p, off)
	if err != nil && w.err == nil {
		w.err = err
	}
	return n, err
}

// reader reads never-written bytes past the end as zeros, so a file with a
// missing tail article still parses, and remembers the first real error.
type reader struct {
	r   io.ReaderAt
	err error
}

func (r *reader) ReadAt(p []byte, off int64) (int, error) {
	n, err := r.r.ReadAt(p, off)
	if errors.Is(err, io.EOF) {
		clear(p[n:])
		return len(p), nil
	}
	if err != nil && r.err == nil {
		r.err = err
	}
	return n, err
}

func (r *run) fetch(f Fetcher, a ref) fetched {
	h, err := r.w.Files.Open(a.file)
	if err != nil {
		return fetched{err: err, storage: true}
	}
	w := &writer{w: h}
	res, err := f.Fetch(r.ctx, r.article(a), w)
	if w.err != nil {
		return fetched{res: res, err: w.err, storage: true}
	}
	return fetched{res: res, err: err}
}

// apply folds one fetch into the tally. A bit is set only when the write
// succeeded and the CRC did not mismatch. It reports whether the article was
// given up after maxTries. The caller holds Sched.mu.
func (r *run) apply(a ref, f fetched) (gaveUp bool) {
	for _, at := range f.res.Attempts {
		if at.Kind == article.KindMissing {
			r.missing[at.Provider]++
		}
	}
	st := &r.state[a.file][a.seg]
	switch {
	case f.storage, errors.Is(f.err, article.ErrNoProvider), errors.Is(f.err, article.ErrClosed):
		*st = segQueued
		if r.stop == nil {
			r.stop = f.err
		}
	case f.err != nil && r.ctx.Err() != nil:
		*st = segQueued
		if r.stop == nil && !r.failed {
			r.stop = context.Cause(r.ctx)
		}
	case errors.Is(f.err, article.ErrMissing):
		r.lose(a)
	case f.err != nil:
		r.tries[a]++
		if r.tries[a] < maxTries {
			*st = segQueued
			r.queue = append(r.queue, a)
			return false
		}
		r.lose(a)
		return true
	case crcMismatch(f.res):
		r.lose(a)
	default:
		*st = segDone
		r.setBit(a)
		r.size[a.file] = max(r.size[a.file], f.res.FileSize)
		if !f.res.CRCOK {
			r.progress.Damaged = true
		}
		if a.seg == 0 && r.wantHeads {
			r.events = append(r.events, event{kind: evHead, file: a.file})
		}
		r.settle(a.file)
	}
	return false
}

func (r *run) lose(a ref) {
	r.state[a.file][a.seg] = segLost
	r.lost[a.file] = append(r.lost[a.file], a.seg)
	r.progress.Damaged = true
	r.events = append(r.events, event{kind: evLost, file: a.file, seg: a.seg})
	r.settle(a.file)
}

func (r *run) settle(file int) {
	r.left[file]--
	if r.left[file] == 0 {
		r.events = append(r.events, event{kind: evComplete, file: file})
	}
}

func (r *run) setBit(a ref) {
	b := r.progress.Done[a.file]
	if b == nil {
		b = make([]byte, bitmapLen(len(r.files[a.file].Segments)))
		r.progress.Done[a.file] = b
	}
	b[a.seg/8] |= 1 << (a.seg % 8)
}

func bitmapLen(segments int) int { return (segments + 7) / 8 }

func bitSet(b []byte, seg int) bool { return b[seg/8]&(1<<(seg%8)) != 0 }

// crcMismatch is false for an article that sent no CRC: yEnc leaves the
// expected CRC zero then, and that article only marks the job damaged.
func crcMismatch(res article.Result) bool { return !res.CRCOK && res.ExpectedCRC != 0 }

var outcomes = map[article.Kind]metrics.Outcome{
	article.KindServed:  metrics.OutcomeServed,
	article.KindMissing: metrics.OutcomeMissing,
	article.KindTimeout: metrics.OutcomeTimeout,
	article.KindAuth:    metrics.OutcomeAuth,
	article.KindConn:    metrics.OutcomeNetwork,
}

func (s *Sched) observe(f fetched) {
	if f.storage {
		s.m.StorageError(metrics.OpWrite, f.err)
	}
	n := len(f.res.Attempts)
	for i, at := range f.res.Attempts {
		o, ok := outcomes[at.Kind]
		switch {
		case !ok:
			o = metrics.OutcomeOther
		case i == n-1 && o == metrics.OutcomeServed && crcMismatch(f.res):
			o = metrics.OutcomeCRC
		}
		s.m.ArticleOutcome(at.Provider, o)
	}
	if f.err != nil || n == 0 || f.res.Attempts[n-1].Kind != article.KindServed {
		return
	}
	s.m.ObserveArticle(metrics.Article{
		Provider:   f.res.Attempts[n-1].Provider,
		Bytes:      int(f.res.Bytes),
		FirstByte:  f.res.FirstByte,
		Total:      f.res.Total,
		Decode:     f.res.Decode,
		Write:      f.res.Write,
		BufferWait: f.res.BufferWait,
	})
}
