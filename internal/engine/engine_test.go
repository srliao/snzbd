package engine

import (
	"bytes"
	"context"
	"errors"
	"io"
	"io/fs"
	"log/slog"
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

	"github.com/srliao/snzbd/internal/core/job"
	"github.com/srliao/snzbd/internal/core/settings"
	"github.com/srliao/snzbd/internal/engine/enginetest"
	"github.com/srliao/snzbd/internal/metrics"
	"github.com/srliao/snzbd/internal/store"
)

func TestMain(m *testing.M) { goleak.VerifyTestMain(m) }

const segSize = 1000

type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *clock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

type harness struct {
	t    *testing.T
	root string
	f    Folders
	st   *store.Store
	pool *enginetest.Pool
	// real, when set, is the pool the engine gets in place of pool.
	real  Pool
	tools *enginetest.Tools
	clock *clock
	ready atomic.Bool
	// free is what the free-space stub reports.
	free atomic.Uint64
	e    *Engine
	stop func()
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	root := t.TempDir()
	h := &harness{
		t:     t,
		root:  root,
		f:     Folders{Incomplete: filepath.Join(root, "incomplete"), Staging: filepath.Join(root, "staging"), Complete: filepath.Join(root, "complete")},
		pool:  enginetest.NewPool(8),
		tools: &enginetest.Tools{},
		clock: &clock{t: time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)},
	}
	h.free.Store(1 << 40)
	if err := os.Mkdir(h.f.Complete, 0o777); err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(t.Context(), filepath.Join(root, "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	h.st = st
	set := settings.Default()
	set.APIKey = "key"
	set.Categories = append(set.Categories, settings.Category{Name: "tv", Folder: "tv"})
	if err := st.SaveSettings(t.Context(), set); err != nil {
		t.Fatal(err)
	}
	h.open()
	return h
}

// open builds a fresh engine over the same store and folders, as a restart
// does.
func (h *harness) open() {
	h.t.Helper()
	out := io.Discard
	if testing.Verbose() {
		out = os.Stderr
	}
	log := slog.New(&failedCheck{Handler: slog.NewTextHandler(out, nil), h: h})
	var pool Pool = h.pool
	if h.real != nil {
		pool = h.real
	}
	e, err := New(h.st, pool, h.tools, h.f, metrics.New(prometheus.NewRegistry()), log,
		WithReady(&h.ready), WithClock(h.clock.now),
		WithFreeSpace(func(string) (uint64, error) { return h.free.Load(), nil }))
	if err != nil {
		h.t.Fatal(err)
	}
	e.watchEvery = 10 * time.Millisecond
	e.checkpointEvery = 20 * time.Millisecond
	h.e = e
}

// failedCheck fails the test when a job is logged as moving to failed while
// its work folders are still on disk: history must never show a failed job
// with partial data left behind.
type failedCheck struct {
	slog.Handler
	h  *harness
	id string
}

func (c *failedCheck) WithAttrs(as []slog.Attr) slog.Handler {
	id := c.id
	for _, a := range as {
		if a.Key == "job_id" {
			id = a.Value.String()
		}
	}
	return &failedCheck{Handler: c.Handler.WithAttrs(as), h: c.h, id: id}
}

func (c *failedCheck) WithGroup(name string) slog.Handler {
	return &failedCheck{Handler: c.Handler.WithGroup(name), h: c.h, id: c.id}
}

func (c *failedCheck) Handle(ctx context.Context, r slog.Record) error {
	if r.Message == "job state" && c.id != "" {
		r.Attrs(func(a slog.Attr) bool {
			if a.Key == "to" && a.Value.String() == string(job.Failed) {
				for _, root := range []string{c.h.f.Incomplete, c.h.f.Staging} {
					if _, err := os.Stat(filepath.Join(root, c.id)); err == nil {
						c.h.t.Errorf("job %s logged failed while %s still holds its folder", c.id, filepath.Base(root))
					}
				}
			}
			return true
		})
	}
	return c.Handler.Handle(ctx, r)
}

func (h *harness) start() {
	h.t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- h.e.Run(ctx) }()
	var once sync.Once
	h.stop = func() {
		once.Do(func() {
			cancel()
			if err := <-done; err != nil {
				h.t.Errorf("Run: %v", err)
			}
		})
	}
	h.t.Cleanup(h.stop)
	h.eventually("ready", h.ready.Load)
}

func (h *harness) add(nzb []byte, name, cat string) job.ID {
	h.t.Helper()
	id, existed, err := h.e.Add(h.t.Context(), nzb, AddInput{Name: name, Category: cat, Source: job.SourceArr})
	if err != nil || existed {
		h.t.Fatalf("Add: %v existed=%v", err, existed)
	}
	return id
}

func (h *harness) eventually(what string, cond func() bool) {
	h.t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			h.t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// row reads the job's stored row.
func (h *harness) row(id job.ID) job.Job {
	h.t.Helper()
	jobs, err := h.st.Jobs(context.Background())
	if err != nil {
		h.t.Fatal(err)
	}
	for _, j := range jobs {
		if j.ID == id {
			return j
		}
	}
	h.t.Fatalf("job %s not in store", id)
	return job.Job{}
}

func (h *harness) waitState(id job.ID, s job.State) job.Job {
	h.t.Helper()
	h.eventually(string(id)+" "+string(s), func() bool { return h.row(id).State == s })
	return h.row(id)
}

func (h *harness) view(id job.ID) JobView {
	h.t.Helper()
	for _, final := range []bool{false, true} {
		views, err := h.e.Jobs(h.t.Context(), Filter{Final: final})
		if err != nil {
			h.t.Fatal(err)
		}
		for _, v := range views {
			if v.ID == id {
				return v
			}
		}
	}
	h.t.Fatalf("job %s not in any view", id)
	return JobView{}
}

// files lists every entry under the three roots except the roots and the
// category folders.
func (h *harness) files() []string {
	h.t.Helper()
	var out []string
	for _, root := range []string{h.f.Incomplete, h.f.Staging, h.f.Complete} {
		err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			rel, _ := filepath.Rel(h.root, p)
			if p == root || (root == h.f.Complete && d.IsDir() && filepath.Dir(p) == root) {
				return nil
			}
			out = append(out, rel)
			return nil
		})
		if err != nil {
			h.t.Fatal(err)
		}
	}
	slices.Sort(out)
	return out
}

func data(n int, seed byte) []byte {
	b := make([]byte, n)
	for i := range b {
		b[i] = seed + byte(i*7)
	}
	return b
}

func TestAddToCompleted(t *testing.T) {
	h := newHarness(t)
	movie := data(3500, 1)
	nzb := h.pool.Post(segSize,
		enginetest.File{Name: "release.rar", Data: enginetest.Archive("movie.mkv", movie)},
		enginetest.File{Name: "release.nfo", Data: []byte("info")},
	)
	var atMoving job.Job
	var outputThen error
	h.e.onMoving = func(id job.ID) {
		atMoving = h.row(id)
		_, outputThen = os.Stat(atMoving.OutputPath)
	}
	h.start()
	id := h.add(nzb, "Show.S01E01", "TV")

	j := h.waitState(id, job.Completed)
	want := filepath.Join(h.f.Complete, "tv", "Show.S01E01")
	if atMoving.State != job.Moving || atMoving.OutputPath != want || !errors.Is(outputThen, fs.ErrNotExist) {
		t.Fatalf("at moving: row %s %q, folder stat err %v; want the path recorded before the rename", atMoving.State, atMoving.OutputPath, outputThen)
	}
	if j.OutputPath != want || j.OutputName != "Show.S01E01" || j.Category != "tv" {
		t.Fatalf("completed row: %+v", j)
	}
	if !j.Finished.Equal(h.clock.now()) {
		t.Fatalf("Finished = %v, want %v", j.Finished, h.clock.now())
	}
	got, err := os.ReadFile(filepath.Join(want, "movie.mkv"))
	if err != nil || !bytes.Equal(got, movie) {
		t.Fatalf("movie.mkv: %v, equal=%v", err, bytes.Equal(got, movie))
	}
	wantFiles := []string{"complete/tv/Show.S01E01", "complete/tv/Show.S01E01/movie.mkv", "complete/tv/Show.S01E01/release.nfo"}
	if f := h.files(); !slices.Equal(f, wantFiles) {
		t.Fatalf("files = %q, want %q", f, wantFiles)
	}

	v := h.view(id)
	if v.State != job.Completed || v.Percent != 100 || v.OutputPath != want || v.Stale {
		t.Fatalf("view = %+v", v)
	}
	rep, err := h.e.Report(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.ToolRuns) != 1 || rep.ToolRuns[0].Tool != "unrar" || rep.Key == "" {
		t.Fatalf("report = %+v", rep)
	}
	for _, s := range []job.State{job.Queued, job.Downloading, job.Downloaded, job.Verifying, job.Extracting, job.Moving} {
		if _, ok := rep.Stages[s]; !ok {
			t.Errorf("report has no time for stage %s: %v", s, rep.Stages)
		}
	}

	h.clock.advance(15 * 24 * time.Hour)
	if v := h.view(id); !v.Stale {
		t.Fatal("an *arr job past the cleanup days is not flagged stale")
	}
}

func TestDuplicateAdd(t *testing.T) {
	h := newHarness(t)
	nzb := h.pool.Post(segSize, enginetest.File{Name: "a.bin", Data: data(1500, 2)})
	id := h.add(nzb, "A", "")
	again, existed, err := h.e.Add(t.Context(), nzb, AddInput{Name: "other"})
	if err != nil || !existed || again != id {
		t.Fatalf("second Add = %s, existed %v, %v; want %s, true", again, existed, err, id)
	}
	if err := h.e.Delete(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	third, existed, err := h.e.Add(t.Context(), nzb, AddInput{Name: "A"})
	if err != nil || existed || third == id {
		t.Fatalf("Add after delete = %s, existed %v, %v; want a new job", third, existed, err)
	}
	if _, _, err := h.e.Add(t.Context(), []byte("<nzb>not really</nzb>"), AddInput{}); !errors.Is(err, ErrInvalidNZB) {
		t.Fatalf("Add of a bad NZB: %v, want ErrInvalidNZB", err)
	}
}

// assertDeleted checks the end state of every delete: the row hidden with
// its times set, no files left, and the report still readable.
func (h *harness) assertDeleted(id job.ID) {
	h.t.Helper()
	j := h.row(id)
	if j.State != job.Deleted || j.PurgePending || !j.Deleted.Equal(h.clock.now()) {
		h.t.Fatalf("row after delete: %s purge=%v deleted=%v", j.State, j.PurgePending, j.Deleted)
	}
	if f := h.files(); len(f) != 0 {
		h.t.Fatalf("files left after delete: %q", f)
	}
	if _, err := h.e.Report(h.t.Context(), id); err != nil {
		h.t.Fatalf("report after delete: %v", err)
	}
	for _, final := range []bool{false, true} {
		views, _ := h.e.Jobs(h.t.Context(), Filter{Final: final})
		if slices.ContainsFunc(views, func(v JobView) bool { return v.ID == id }) {
			h.t.Fatal("deleted job still listed")
		}
	}
	if err := h.e.Delete(h.t.Context(), id); !errors.Is(err, ErrNotFound) {
		h.t.Fatalf("second delete: %v, want ErrNotFound", err)
	}
}

func TestDeleteWhileDownloading(t *testing.T) {
	h := newHarness(t)
	nzb := h.pool.Post(segSize, enginetest.File{Name: "a.bin", Data: data(4000, 3)})
	h.pool.Stall("a.bin", 3)
	h.start()
	id := h.add(nzb, "A", "tv")
	h.eventually("three articles written", func() bool { return h.view(id).Downloaded == 3*segSize })
	if v := h.view(id); v.State != job.Downloading || v.Percent != 75 {
		t.Fatalf("view mid-download = %+v", v)
	}
	if err := h.e.Delete(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	h.assertDeleted(id)
}

func TestDeleteWhileToolRuns(t *testing.T) {
	h := newHarness(t)
	h.tools.Slow = true
	nzb := h.pool.Post(segSize, enginetest.File{Name: "r.rar", Data: enginetest.Archive("m.mkv", data(2500, 4))})
	h.start()
	id := h.add(nzb, "R", "tv")
	h.waitState(id, job.Extracting)
	if err := h.e.Delete(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	h.assertDeleted(id)
}

func TestDeleteWhileMoving(t *testing.T) {
	h := newHarness(t)
	nzb := h.pool.Post(segSize, enginetest.File{Name: "m.mkv", Data: data(2500, 5)})
	moving, resume := make(chan struct{}), make(chan struct{})
	h.e.onMoving = func(job.ID) {
		close(moving)
		<-resume
	}
	h.start()
	id := h.add(nzb, "M", "tv")
	<-moving
	deleted := make(chan error, 1)
	go func() { deleted <- h.e.Delete(context.Background(), id) }()
	h.eventually("delete intent recorded", func() bool { return h.row(id).State == job.Deleted })
	close(resume)
	if err := <-deleted; err != nil {
		t.Fatal(err)
	}
	h.assertDeleted(id)
}

func TestDeleteCompleted(t *testing.T) {
	h := newHarness(t)
	a := h.pool.Post(segSize, enginetest.File{Name: "a.mkv", Data: data(1200, 6)})
	b := h.pool.Post(segSize, enginetest.File{Name: "b.mkv", Data: data(1300, 7)})
	h.start()
	ida, idb := h.add(a, "A", "tv"), h.add(b, "B", "tv")
	ja, jb := h.waitState(ida, job.Completed), h.waitState(idb, job.Completed)

	h.clock.advance(time.Hour)
	if err := h.e.Delete(t.Context(), ida); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(ja.OutputPath); err != nil {
		t.Fatalf("delete without files removed the output: %v", err)
	}
	if err := h.e.Delete(t.Context(), idb, WithFiles); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(jb.OutputPath); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("delete with files kept the output: %v", err)
	}
	for _, id := range []job.ID{ida, idb} {
		j := h.row(id)
		if j.State != job.Deleted || !j.Deleted.Equal(h.clock.now()) || j.Finished.IsZero() {
			t.Fatalf("row %s: %s deleted=%v finished=%v", id, j.State, j.Deleted, j.Finished)
		}
	}
}

func TestStorageErrorPausesAndRequeues(t *testing.T) {
	h := newHarness(t)
	h.pool = enginetest.NewPool(1)
	h.open()
	nzb := h.pool.Post(segSize,
		enginetest.File{Name: "a.bin", Data: data(500, 8)},
		enginetest.File{Name: "b.bin", Data: data(900, 9)},
	)
	h.pool.Stall("a.bin", 0)
	// The storage probe writes only in the roots, which stay writable here,
	// so it would lift the pause at once; the test lifts it by hand.
	h.e.watchEvery = time.Hour
	h.start()
	id := h.add(nzb, "S", "tv")
	h.waitState(id, job.Downloading)
	dir := filepath.Join(h.f.Incomplete, string(id))
	h.eventually("a.bin opened", func() bool { _, err := os.Stat(filepath.Join(dir, "a.bin")); return err == nil })
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })
	h.pool.Release()

	j := h.waitState(id, job.Queued)
	h.eventually("storage_error", func() bool { return slices.Equal(h.e.Status().PauseReasons, []PauseReason{PauseStorageError}) })
	p, err := h.st.Progress(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Done) != 1 || !bytes.Equal(p.Done[0], []byte{1}) {
		t.Fatalf("saved bitmap = %v, want file 0 segment 0", p.Done)
	}
	if v := h.view(id); !v.Paused || v.Downloaded != 500 || j.State != job.Queued {
		t.Fatalf("view = %+v", v)
	}

	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	h.e.setPause(PauseStorageError, false)
	h.waitState(id, job.Completed)
}

func TestShutdownMidDownloadKeepsBitmap(t *testing.T) {
	h := newHarness(t)
	payload := data(4000, 10)
	nzb := h.pool.Post(segSize, enginetest.File{Name: "a.bin", Data: payload})
	h.pool.Stall("a.bin", 3)
	h.start()
	id := h.add(nzb, "A", "tv")
	h.eventually("three articles written", func() bool { return h.view(id).Downloaded == 3*segSize })
	h.stop()

	if j := h.row(id); j.State != job.Queued {
		t.Fatalf("after shutdown: %s, want queued", j.State)
	}
	p, err := h.st.Progress(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(p.Done[0], []byte{0b0111}) {
		t.Fatalf("saved bitmap = %08b, want 00000111", p.Done[0])
	}
	if _, _, err := h.e.Add(t.Context(), nzb, AddInput{}); !errors.Is(err, ErrShuttingDown) {
		t.Fatalf("Add after shutdown: %v, want ErrShuttingDown", err)
	}

	h.pool.Release()
	served := h.pool.Fetched()
	h.open()
	h.start()
	j := h.waitState(id, job.Completed)
	if n := h.pool.Fetched() - served; n != 1 {
		t.Fatalf("restart fetched %d articles, want only the 1 not saved", n)
	}
	got, err := os.ReadFile(filepath.Join(j.OutputPath, "a.bin"))
	if err != nil || !bytes.Equal(got, payload) {
		t.Fatalf("a.bin after resume: %v, equal=%v", err, bytes.Equal(got, payload))
	}
}

func TestPauseAndNoProvider(t *testing.T) {
	h := newHarness(t)
	h.start()
	if err := h.e.SetPaused(t.Context(), true); err != nil {
		t.Fatal(err)
	}
	nzb := h.pool.Post(segSize, enginetest.File{Name: "a.bin", Data: data(1500, 11)})
	id := h.add(nzb, "A", "tv")
	time.Sleep(50 * time.Millisecond)
	if v := h.view(id); v.State != job.Queued || !v.Paused || h.pool.Fetched() != 0 {
		t.Fatalf("paused queue admitted a job: %+v", v)
	}
	if s := h.e.Status(); !slices.Equal(s.PauseReasons, []PauseReason{PauseUser}) || s.Idle != "paused" {
		t.Fatalf("status = %+v", s)
	}

	h.pool.SetNoProvider(true)
	if err := h.e.SetPaused(t.Context(), false); err != nil {
		t.Fatal(err)
	}
	h.eventually("no_provider", func() bool {
		return slices.Contains(h.e.Status().PauseReasons, PauseNoProvider) && h.row(id).State == job.Queued
	})
	h.pool.SetNoProvider(false)
	h.waitState(id, job.Completed)
	if s := h.e.Status(); len(s.PauseReasons) != 0 {
		t.Fatalf("pause reasons after recovery: %v", s.PauseReasons)
	}
}

func TestEncryptedFails(t *testing.T) {
	h := newHarness(t)
	h.tools.Encrypted = true
	nzb := h.pool.Post(segSize, enginetest.File{Name: "r.rar", Data: enginetest.Archive("m.mkv", data(1500, 12))})
	h.start()
	id := h.add(nzb, "R", "tv")
	j := h.waitState(id, job.Failed)
	if j.Reason != job.ReasonEncrypted || j.Finished.IsZero() {
		t.Fatalf("row = %+v", j)
	}
	if f := h.files(); len(f) != 0 {
		t.Fatalf("files left after failure: %q", f)
	}
	rep, err := h.e.Report(t.Context(), id)
	if err != nil || rep.Reason != job.ReasonEncrypted {
		t.Fatalf("report = %+v, %v", rep, err)
	}
}

// postUnrepairable posts a par2 set with 8 lost 4 KiB blocks against 5
// recovery blocks: beyond repair.
func (h *harness) postUnrepairable() []byte {
	h.t.Helper()
	nzb := h.postDir("set2")
	for seg := range 8 {
		h.pool.Missing("show.s01e02.mkv", seg)
	}
	return nzb
}

// postDir posts par2 testdata dir and extra in 4 KiB articles.
func (h *harness) postDir(dir string, extra ...enginetest.File) []byte {
	h.t.Helper()
	dir = filepath.Join("../core/par2/testdata", dir)
	entries, err := os.ReadDir(dir)
	if err != nil {
		h.t.Fatal(err)
	}
	files := extra
	for _, e := range entries {
		b, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			h.t.Fatal(err)
		}
		files = append(files, enginetest.File{Name: e.Name(), Data: b})
	}
	return h.pool.Post(4096, files...)
}

func TestDownloadFailsUnrepairable(t *testing.T) {
	h := newHarness(t)
	nzb := h.postUnrepairable()
	h.start()
	id := h.add(nzb, "Broken", "tv")
	j := h.waitState(id, job.Failed)
	if j.Reason != job.ReasonMissingArticles {
		t.Fatalf("reason = %q, want missing_articles", j.Reason)
	}
	if f := h.files(); len(f) != 0 {
		t.Fatalf("files left after failure: %q", f)
	}
}

func TestDownloadFailsLossNoPar2Covers(t *testing.T) {
	for _, tc := range []struct {
		name string
		post func(h *harness) []byte
	}{
		{"all missing, no par2", func(h *harness) []byte {
			nzb := h.pool.Post(segSize,
				enginetest.File{Name: "a.mkv", Data: data(2500, 16)},
				enginetest.File{Name: "a.nfo", Data: data(700, 17)})
			for seg := range 3 {
				h.pool.Missing("a.mkv", seg)
			}
			h.pool.Missing("a.nfo", 0)
			return nzb
		}},
		{"one missing outside the par2 set", func(h *harness) []byte {
			nzb := h.postDir("set2", enginetest.File{Name: "show.s01e02.srt", Data: data(9000, 18)})
			h.pool.Missing("show.s01e02.srt", 1)
			return nzb
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			nzb := tc.post(h)
			h.start()
			id := h.add(nzb, "Broken", "tv")
			j := h.waitState(id, job.Failed)
			if j.Reason != job.ReasonMissingArticles {
				t.Fatalf("reason = %q, want missing_articles", j.Reason)
			}
			if f := h.files(); len(f) != 0 {
				t.Fatalf("files left after failure: %q", f)
			}
		})
	}
}

func TestDownloadCompletesLossParCouldRepairOrSidecar(t *testing.T) {
	for _, tc := range []struct {
		name string
		post func(h *harness) []byte
	}{
		{"obfuscated volume loses its first article", func(h *harness) []byte {
			nzb := h.postDir("obfuscated")
			h.pool.Missing("77007aeb4fcf8b74", 0)
			return nzb
		}},
		{"obfuscated volume first article and data lost", func(h *harness) []byte {
			nzb := h.postDir("obfuscated")
			h.pool.Missing("77007aeb4fcf8b74", 0)
			h.pool.Missing("7d793037a0760186", 4)
			return nzb
		}},
		{"obfuscated index loses its first article", func(h *harness) []byte {
			nzb := h.postDir("obfuscated")
			h.pool.Missing("5d41402abc4b2a76", 0)
			return nzb
		}},
		{"obfuscated index first article and data lost", func(h *harness) []byte {
			nzb := h.postDir("obfuscated")
			h.pool.Missing("5d41402abc4b2a76", 0)
			h.pool.Missing("7d793037a0760186", 4)
			return nzb
		}},
		{"sidecar outside the par2 set", func(h *harness) []byte {
			nzb := h.postDir("set2", enginetest.File{Name: "cover.jpg", Data: data(9000, 19)})
			h.pool.Missing("cover.jpg", 1)
			return nzb
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			nzb := tc.post(h)
			h.start()
			id := h.add(nzb, "J", "tv")
			h.waitState(id, job.Completed)
		})
	}
}

// Shutdown while a tool runs: Run returns and the job waits in downloaded,
// with the tool run once.
func TestShutdownDuringPostprocessing(t *testing.T) {
	h := newHarness(t)
	h.tools.Slow = true
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- h.e.Run(ctx) }()
	h.eventually("ready", h.ready.Load)
	id := h.add(h.pool.Post(segSize, enginetest.File{Name: "r.rar", Data: enginetest.Archive("m.mkv", data(2500, 4))}), "R", "tv")
	h.waitState(id, job.Extracting)
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("Run did not return 3s after cancel; job is %s", h.row(id).State)
	}
	if j := h.row(id); j.State != job.Downloaded {
		t.Fatalf("after shutdown: %s, want downloaded", j.State)
	}
}

func TestReleaseAdmissionWhenNothingStarts(t *testing.T) {
	h := newHarness(t)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if err := h.e.sched.WaitForWork(ctx); err != nil {
		t.Fatal(err)
	}
	if h.e.admit(ctx) {
		t.Fatal("admit started a job from an empty queue")
	}
	h.e.releaseAdmission()
	if err := h.e.sched.WaitForWork(ctx); err != nil {
		t.Fatalf("reservation not released: %v", err)
	}
	h.e.releaseAdmission()
}

func TestAdmissionFailurePausesUntilProbePasses(t *testing.T) {
	h := newHarness(t)
	if err := os.Chmod(h.f.Incomplete, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(h.f.Incomplete, 0o755) })
	nzb := h.pool.Post(segSize, enginetest.File{Name: "a.bin", Data: data(1500, 13)})
	h.start()
	id := h.add(nzb, "A", "tv")
	h.eventually("storage_error", func() bool { return slices.Contains(h.e.Status().PauseReasons, PauseStorageError) })
	if j := h.row(id); j.State != job.Queued {
		t.Fatalf("state = %s, want queued", j.State)
	}
	if err := os.Chmod(h.f.Incomplete, 0o755); err != nil {
		t.Fatal(err)
	}
	h.eventually("storage probe lifts storage_error", func() bool { return len(h.e.Status().PauseReasons) == 0 })
	h.waitState(id, job.Completed)
}

func TestUpdateSettings(t *testing.T) {
	h := newHarness(t)
	bad := h.e.Settings()
	bad.Categories = nil
	var ve *settings.ValidationError
	if err := h.e.UpdateSettings(t.Context(), bad); !errors.As(err, &ve) {
		t.Fatalf("invalid settings: %v, want *settings.ValidationError", err)
	}
	good := h.e.Settings()
	good.Categories = append(good.Categories, settings.Category{Name: "movies", Folder: "films"})
	if err := h.e.UpdateSettings(t.Context(), good); err != nil {
		t.Fatal(err)
	}
	stored, err := h.st.Settings(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(stored.Categories, good.Categories) || !slices.Equal(h.e.Settings().Categories, good.Categories) {
		t.Fatalf("categories: stored %v, live %v", stored.Categories, h.e.Settings().Categories)
	}

	nzb := h.pool.Post(segSize, enginetest.File{Name: "f.mkv", Data: data(1100, 14)})
	h.start()
	id := h.add(nzb, "Film", "Movies")
	if j := h.waitState(id, job.Completed); !strings.HasPrefix(j.OutputPath, filepath.Join(h.f.Complete, "films")+string(filepath.Separator)) {
		t.Fatalf("output %q not under the new category folder", j.OutputPath)
	}
}

func TestPrecheckFailsUnrepairableWhileQueued(t *testing.T) {
	h := newHarness(t)
	h.pool = enginetest.NewPool(1)
	h.open()
	// A stalled article fills the budget of one, so the next job waits.
	busy := h.pool.Post(segSize, enginetest.File{Name: "busy.bin", Data: data(3000, 15)})
	h.pool.Stall("busy.bin", 0)
	broken := h.postUnrepairable()
	h.start()
	ida := h.add(busy, "Busy", "tv")
	h.waitState(ida, job.Downloading)
	idb := h.add(broken, "Broken", "tv")

	j := h.waitState(idb, job.Failed)
	if j.Reason != job.ReasonMissingArticles {
		t.Fatalf("reason = %q, want missing_articles", j.Reason)
	}
	rep, err := h.e.Report(t.Context(), idb)
	if err != nil || rep.Precheck == nil || rep.Precheck.Missing != 8 {
		t.Fatalf("report precheck = %+v, %v", rep.Precheck, err)
	}
	if h.row(ida).State != job.Downloading {
		t.Fatal("the active download was disturbed")
	}
	h.pool.Release()
	h.waitState(ida, job.Completed)
}
