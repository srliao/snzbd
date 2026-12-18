package sched

import (
	"context"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"go.uber.org/goleak"

	"github.com/srliao/snzbd/internal/core/article"
	"github.com/srliao/snzbd/internal/core/job"
	"github.com/srliao/snzbd/internal/core/nzb"
	"github.com/srliao/snzbd/internal/metrics"
)

func TestMain(m *testing.M) { goleak.VerifyTestMain(m) }

const par2Data = "../../../core/par2/testdata"

// fakeFetcher serves registered articles. With hold set, each Fetch waits
// until the test releases its call or its context ends.
type fakeFetcher struct {
	capacity atomic.Int64
	hold     chan *call

	mu      sync.Mutex
	arts    map[string]fakeArticle
	starts  []string
	tries   map[string]int
	missing map[string]bool
	// errs scripts the error of each try of an article; nil serves it.
	errs  map[string][]error
	crc   map[string]article.Result
	stats []string
}

type fakeArticle struct {
	name      string
	data      []byte
	off, size int64
}

type call struct {
	a       article.Article
	ctx     context.Context
	release chan struct{}
}

func newFetcher(capacity int) *fakeFetcher {
	f := &fakeFetcher{
		arts:    map[string]fakeArticle{},
		tries:   map[string]int{},
		missing: map[string]bool{},
		errs:    map[string][]error{},
		crc:     map[string]article.Result{},
	}
	f.capacity.Store(int64(capacity))
	return f
}

func (f *fakeFetcher) Capacity() int { return int(f.capacity.Load()) }

func (f *fakeFetcher) Stat(_ context.Context, a article.Article) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.stats = append(f.stats, a.MessageID)
	if f.missing[a.MessageID] {
		return article.ErrMissing
	}
	return nil
}

func (f *fakeFetcher) Fetch(ctx context.Context, a article.Article, w io.WriterAt) (article.Result, error) {
	f.mu.Lock()
	f.starts = append(f.starts, a.MessageID)
	try := f.tries[a.MessageID]
	f.tries[a.MessageID]++
	f.mu.Unlock()
	if f.hold != nil {
		c := &call{a: a, ctx: ctx, release: make(chan struct{})}
		select {
		case f.hold <- c:
		case <-ctx.Done():
			return article.Result{}, ctx.Err()
		}
		select {
		case <-c.release:
		case <-ctx.Done():
			return article.Result{}, ctx.Err()
		}
	}

	f.mu.Lock()
	art, missing := f.arts[a.MessageID], f.missing[a.MessageID]
	var scripted error
	if errs := f.errs[a.MessageID]; try < len(errs) {
		scripted = errs[try]
	}
	crc, crcScripted := f.crc[a.MessageID]
	f.mu.Unlock()
	switch {
	case missing:
		return article.Result{Attempts: []article.Attempt{{Provider: "p1", Kind: article.KindMissing}, {Provider: "p2", Kind: article.KindMissing}}}, article.ErrMissing
	case scripted != nil:
		return article.Result{Attempts: []article.Attempt{{Provider: "p1", Kind: article.KindTimeout}}}, scripted
	}
	res := article.Result{
		Name: art.name, FileSize: art.size, Bytes: int64(len(art.data)),
		Part:  article.Part{Begin: art.off + 1, End: art.off + int64(len(art.data))},
		CRC:   crc32.ChecksumIEEE(art.data),
		CRCOK: true, Attempts: []article.Attempt{{Provider: "p1", Kind: article.KindServed}},
		FirstByte: time.Millisecond, Total: 2 * time.Millisecond,
	}
	res.ExpectedCRC = res.CRC
	if crcScripted {
		res.CRCOK, res.ExpectedCRC = crc.CRCOK, crc.ExpectedCRC
	}
	if _, err := w.WriteAt(art.data, art.off); err != nil {
		return res, fmt.Errorf("fetch %s: %w", a.MessageID, err)
	}
	return res, nil
}

func (f *fakeFetcher) started() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.starts)
}

// add registers data as an NZB file cut into segSize segments.
func (f *fakeFetcher) add(name string, data []byte, segSize int) nzb.File {
	f.mu.Lock()
	defer f.mu.Unlock()
	file := nzb.File{Name: name}
	for k, off := 0, 0; off < len(data) || k == 0; k, off = k+1, off+segSize {
		end := min(off+segSize, len(data))
		id := fmt.Sprintf("%s.%d@test", name, k)
		f.arts[id] = fakeArticle{name: name, data: data[off:end], off: int64(off), size: int64(len(data))}
		file.Segments = append(file.Segments, nzb.Segment{Number: k + 1, Bytes: int64(end - off), MessageID: id})
	}
	return file
}

func msgID(name string, seg int) string { return fmt.Sprintf("%s.%d@test", name, seg) }

// synth is a job of files with n segments of 100 bytes each.
func (f *fakeFetcher) synth(id string, files, n int) nzb.NZB {
	var out nzb.NZB
	for i := range files {
		data := []byte(strings.Repeat(fmt.Sprintf("%s-%d|", id, i), 100*n))[:100*n]
		out.Files = append(out.Files, f.add(fmt.Sprintf("%s-%d.bin", id, i), data, 100))
	}
	return out
}

// dir is a job made of the real files in a par2 testdata folder.
func (f *fakeFetcher) dir(t *testing.T, name string, segSize int) (nzb.NZB, map[string][]byte) {
	t.Helper()
	ents, err := os.ReadDir(filepath.Join(par2Data, name))
	if err != nil {
		t.Fatal(err)
	}
	var n nzb.NZB
	src := map[string][]byte{}
	for _, e := range ents {
		b, err := os.ReadFile(filepath.Join(par2Data, name, e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		src[e.Name()] = b
		n.Files = append(n.Files, f.add(e.Name(), b, segSize))
	}
	return n, src
}

// fakeFiles keeps files in memory and records opens and closes.
type fakeFiles struct {
	mu        sync.Mutex
	files     map[int]*memFile
	open      map[int]bool
	dones     map[int]int
	failWrite func(file int, off int64) error
	failDone  func(file int) error
}

func newFiles() *fakeFiles {
	return &fakeFiles{files: map[int]*memFile{}, open: map[int]bool{}, dones: map[int]int{}}
}

type handle struct {
	fs *fakeFiles
	i  int
	m  *memFile
}

func (h handle) ReadAt(p []byte, off int64) (int, error) { return h.m.ReadAt(p, off) }

func (h handle) WriteAt(p []byte, off int64) (int, error) {
	h.fs.mu.Lock()
	open := h.fs.open[h.i]
	h.fs.mu.Unlock()
	if !open {
		return 0, os.ErrClosed
	}
	if h.fs.failWrite != nil {
		if err := h.fs.failWrite(h.i, off); err != nil {
			return 0, err
		}
	}
	return h.m.WriteAt(p, off)
}

func (fs *fakeFiles) Open(i int) (interface {
	io.ReaderAt
	io.WriterAt
}, error) {
	fs.mu.Lock()
	defer fs.mu.Unlock()
	if fs.files[i] == nil {
		fs.files[i] = &memFile{}
	}
	fs.open[i] = true
	return handle{fs: fs, i: i, m: fs.files[i]}, nil
}

func (fs *fakeFiles) Done(i int) error {
	fs.mu.Lock()
	defer fs.mu.Unlock()
	fs.open[i] = false
	fs.dones[i]++
	if fs.failDone != nil {
		return fs.failDone(i)
	}
	return nil
}

func (fs *fakeFiles) bytes(i int) []byte {
	fs.mu.Lock()
	defer fs.mu.Unlock()
	if fs.files[i] == nil {
		return nil
	}
	return slices.Clone(fs.files[i].b)
}

func (fs *fakeFiles) stillOpen() []int {
	fs.mu.Lock()
	defer fs.mu.Unlock()
	var out []int
	for i, o := range fs.open {
		if o {
			out = append(out, i)
		}
	}
	return out
}

func newSched(t *testing.T, f Fetcher) (*Sched, *prometheus.Registry) {
	t.Helper()
	reg := prometheus.NewRegistry()
	return New(f, metrics.New(reg)), reg
}

// engine admits works in order the way the engine's queue loop does, and
// returns a func that waits for their outcomes.
func engine(ctx context.Context, t *testing.T, s *Sched, works ...Work) func() []Outcome {
	t.Helper()
	outs := make([]Outcome, len(works))
	var wg sync.WaitGroup
	wg.Go(func() {
		var jobs sync.WaitGroup
		defer jobs.Wait()
		for i, w := range works {
			if err := s.WaitForWork(ctx); err != nil {
				t.Errorf("WaitForWork: %v", err)
				return
			}
			jobs.Go(func() { outs[i] = s.Download(ctx, w) })
		}
	})
	return func() []Outcome {
		wg.Wait()
		return outs
	}
}

func work(id string, n nzb.NZB, fs Files) Work {
	return Work{ID: job.ID(id), NZB: n, Files: fs}
}

func next(t *testing.T, hold chan *call) *call {
	t.Helper()
	select {
	case c := <-hold:
		return c
	case <-time.After(5 * time.Second):
		t.Fatal("no Fetch call within 5s")
		return nil
	}
}

func noCall(t *testing.T, hold chan *call) {
	t.Helper()
	select {
	case c := <-hold:
		t.Fatalf("unexpected Fetch of %s", c.a.MessageID)
	case <-time.After(50 * time.Millisecond):
	}
}

func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); !cond(); {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(time.Millisecond)
	}
}

func isSet(p Progress, file, seg int) bool {
	b := p.Done[file]
	return b != nil && bitSet(b, seg)
}

var errTimeout = errors.New("every provider timed out")
