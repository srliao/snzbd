package sched

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"sync"

	"github.com/srliao/snzbd/internal/core/article"
	"github.com/srliao/snzbd/internal/core/job"
	"github.com/srliao/snzbd/internal/core/par2"
)

// statWorkers bounds concurrent STATs; the pool pipelines them on its STAT
// lane, which has a few connections.
const statWorkers = 16

// maxIndexSize bounds the par2 index a pre-check holds in memory.
const maxIndexSize = 32 << 20

// Verdict is what a pre-check learned about a queued job.
type Verdict struct {
	job.Precheck
	// Reason is job.ReasonMissingArticles when par2 cannot repair what is missing.
	Reason job.Reason
	// Err is why the check stopped early: the context, article.ErrNoProvider
	// or article.ErrClosed. The counts then cover only what was checked.
	Err error
}

// Precheck STATs every article of w, then fetches each damaged set's par2
// index into memory and asks par2.Assess whether the damage is repairable.
// It writes nothing to w.Files.
func (s *Sched) Precheck(ctx context.Context, w Work) Verdict {
	s.mu.Lock()
	s.prechecks++
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.prechecks--
		s.tickLocked()
		s.mu.Unlock()
	}()

	r := newRun(ctx, w)
	defer r.cancel()
	var refs []ref
	for f, file := range r.files {
		for k := range file.Segments {
			refs = append(refs, ref{f, k})
		}
	}

	var (
		mu   sync.Mutex
		v    Verdict
		lost = map[int][]int{}
		wg   sync.WaitGroup
	)
	work := make(chan ref)
	for range min(statWorkers, len(refs)) {
		wg.Go(func() {
			for a := range work {
				err := s.f.Stat(r.ctx, r.article(a))
				mu.Lock()
				switch {
				case err == nil:
					v.Checked++
				case errors.Is(err, article.ErrMissing):
					v.Checked++
					v.Missing++
					lost[a.file] = append(lost[a.file], a.seg)
				case r.ctx.Err() != nil, errors.Is(err, article.ErrNoProvider), errors.Is(err, article.ErrClosed):
					if v.Err == nil {
						v.Err = err
					}
					r.cancel()
				}
				mu.Unlock()
			}
		})
	}
feed:
	for _, a := range refs {
		select {
		case work <- a:
		case <-r.ctx.Done():
			break feed
		}
	}
	close(work)
	wg.Wait()
	if v.Err == nil {
		v.Err = ctx.Err()
	}
	if v.Err != nil || v.Missing == 0 {
		return v
	}

	for _, set := range par2.Sets(r.files, nil) {
		ix, err := s.fetchIndex(r, set.IndexFile, lost)
		if err != nil {
			r.log.Debug("pre-check: no par2 index", "file", r.files[set.IndexFile].Name, "err", err)
			continue
		}
		var cs []par2.Candidate
		var files []int
		for f, file := range r.files {
			if r.plan.role[f] == roleData {
				files = append(files, f)
				cs = append(cs, par2.Candidate{Name: file.Name})
			}
		}
		got := par2.MatchNames(ix, cs)
		if len(got) < len(ix.Files) {
			continue
		}
		set.Data = make(map[int]int, len(got))
		for c, e := range got {
			set.Data[files[c]] = e
		}
		if b := par2.Assess(set, ix, r.files, lost); !b.Repairable() {
			v.Reason = job.ReasonMissingArticles
			return v
		}
	}
	return v
}

// fetchIndex fetches the present articles of file f into memory and parses them.
func (s *Sched) fetchIndex(r *run, f int, lost map[int][]int) (par2.Index, error) {
	m := &memFile{}
	var size int64
	for k := range r.files[f].Segments {
		if slices.Contains(lost[f], k) {
			continue
		}
		res, err := s.f.Fetch(r.ctx, r.article(ref{f, k}), m)
		if err != nil {
			continue
		}
		size = max(size, res.FileSize)
	}
	if size == 0 {
		size = int64(len(m.b))
	}
	var ra io.ReaderAt = &reader{r: m}
	return par2.ParseIndex(ra, size)
}

// memFile is an in-memory file that grows on write.
type memFile struct {
	mu sync.Mutex
	b  []byte
}

func (m *memFile) WriteAt(p []byte, off int64) (int, error) {
	end := off + int64(len(p))
	if off < 0 || end > maxIndexSize {
		return 0, fmt.Errorf("sched: write [%d,%d) outside the %d-byte index limit", off, end, maxIndexSize)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if end > int64(len(m.b)) {
		m.b = append(m.b, make([]byte, end-int64(len(m.b)))...)
	}
	return copy(m.b[off:], p), nil
}

func (m *memFile) ReadAt(p []byte, off int64) (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if off >= int64(len(m.b)) {
		return 0, io.EOF
	}
	n := copy(p, m.b[off:])
	if n < len(p) {
		return n, io.EOF
	}
	return n, nil
}
