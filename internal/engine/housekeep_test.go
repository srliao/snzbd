package engine

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/srliao/snzbd/internal/core/job"
	"github.com/srliao/snzbd/internal/core/settings"
	"github.com/srliao/snzbd/internal/engine/enginetest"
	"github.com/srliao/snzbd/internal/engine/internal/janitor"
)

// seed stores a job as a crash left it: posted to the pool, then written
// straight to state s with edit applied, without an engine.
func (h *harness) seed(id string, s job.State, payload []byte, edit func(*job.Job)) job.Job {
	h.t.Helper()
	nzb := h.pool.Post(segSize, enginetest.File{Name: id + ".bin", Data: payload})
	j := job.Job{ID: job.ID(id), Key: id, Name: id, Folder: "tv", Category: "tv", Source: job.SourceArr,
		State: job.Queued, Added: h.clock.now()}
	stored, _, err := h.st.InsertJobIfNew(h.t.Context(), j, nzb)
	if err != nil {
		h.t.Fatal(err)
	}
	next := stored
	next.State = s
	if edit != nil {
		edit(&next)
	}
	if err := h.st.UpdateState(h.t.Context(), job.Queued, next); err != nil {
		h.t.Fatal(err)
	}
	return next
}

func (h *harness) write(path string, b []byte) {
	h.t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o777); err != nil {
		h.t.Fatal(err)
	}
	if err := os.WriteFile(path, b, 0o666); err != nil {
		h.t.Fatal(err)
	}
}

func (h *harness) out(id string) string { return filepath.Join(h.f.Complete, "tv", id) }

// Each crash state of design section 7 converges after a restart: jobs in
// flight finish, leftovers of final jobs and unknown work folders go, and an
// unknown entry in complete/ stays and is reported.
func TestReconcileCrashStates(t *testing.T) {
	h := newHarness(t)
	payload := func(seed byte) []byte { return data(2500, seed) }
	inc := func(id, name string) string { return filepath.Join(h.f.Incomplete, id, name) }
	stg := func(id, name string) string { return filepath.Join(h.f.Staging, id, name) }

	h.seed("queued", job.Queued, payload(1), nil)

	h.seed("downloading", job.Downloading, payload(2), nil)
	h.write(inc("downloading", "downloading.bin"), payload(2)[:segSize])

	h.seed("downloaded", job.Downloaded, payload(3), nil)
	h.write(inc("downloaded", "downloaded.bin"), payload(3))

	for i, s := range []job.State{job.Verifying, job.Repairing, job.Extracting} {
		id := string(s)
		h.seed(id, s, payload(byte(4+i)), nil)
		h.write(inc(id, id+".bin"), payload(byte(4+i)))
		h.write(stg(id, "half-extracted.mkv"), []byte("partial"))
	}

	h.seed("moved", job.Moving, payload(7), func(j *job.Job) { j.OutputPath, j.OutputName = h.out("moved"), "moved" })
	h.write(filepath.Join(h.out("moved"), "moved.bin"), payload(7))
	h.write(inc("moved", "moved.bin"), payload(7))

	h.seed("unmoved", job.Moving, payload(8), func(j *job.Job) { j.OutputPath, j.OutputName = h.out("unmoved"), "unmoved" })
	h.write(stg("unmoved", "unmoved.bin"), payload(8))
	h.write(inc("unmoved", "unmoved.bin"), payload(8))

	h.seed("lost", job.Moving, payload(9), func(j *job.Job) { j.OutputPath, j.OutputName = h.out("lost"), "lost" })

	h.seed("done", job.Completed, payload(10), func(j *job.Job) {
		j.OutputPath, j.OutputName, j.Finished = h.out("done"), "done", h.clock.now()
	})
	h.write(filepath.Join(h.out("done"), "done.bin"), payload(10))
	h.write(inc("done", "done.bin"), payload(10))

	h.seed("failed", job.Failed, payload(11), func(j *job.Job) { j.Reason, j.Finished = job.ReasonToolFailed, h.clock.now() })
	h.write(inc("failed", "failed.bin"), payload(11))
	h.write(stg("failed", "x"), []byte("x"))

	h.seed("purging", job.Deleted, payload(12), func(j *job.Job) {
		j.PurgePending, j.Deleted, j.OutputPath = true, h.clock.now(), h.out("purging")
	})
	h.write(filepath.Join(h.out("purging"), "purging.bin"), payload(12))
	h.write(inc("purging", "purging.bin"), payload(12))

	h.write(inc("stray", "a.bin"), []byte("stray"))
	h.write(stg("stray2", "b.bin"), []byte("stray"))
	orphan := filepath.Join(h.f.Complete, "tv", "Orphan")
	h.write(filepath.Join(orphan, "keep.mkv"), []byte("not ours"))

	h.open()
	h.start()
	if j := h.row("downloading"); j.State == job.Downloading {
		t.Fatal("ready was set before reconcile requeued the downloading job")
	}

	for _, id := range []job.ID{"queued", "downloading", "downloaded", "verifying", "repairing", "extracting", "moved", "unmoved", "done"} {
		h.waitState(id, job.Completed)
	}
	for _, id := range []job.ID{"verifying", "repairing", "extracting"} {
		j := h.row(id)
		if !j.Damaged {
			t.Errorf("%s restarted without a forced verify", id)
		}
		if _, err := os.Stat(filepath.Join(j.OutputPath, "half-extracted.mkv")); err == nil {
			t.Errorf("%s published a stale staging file", id)
		}
	}
	if j := h.row("moved"); j.OutputPath != h.out("moved") || j.Finished.IsZero() {
		t.Errorf("moved: path %q finished %v", j.OutputPath, j.Finished)
	}
	if got, err := os.ReadFile(filepath.Join(h.out("unmoved"), "unmoved.bin")); err != nil || !bytes.Equal(got, payload(8)) {
		t.Errorf("unmoved not published again: %v", err)
	}
	if j := h.row("lost"); j.State != job.Failed || j.Reason != job.ReasonPublishFailed {
		t.Errorf("lost: %s %s, want failed publish_failed", j.State, j.Reason)
	}
	if j := h.row("purging"); j.State != job.Deleted || j.PurgePending {
		t.Errorf("purging: %s purge=%v", j.State, j.PurgePending)
	}
	if _, err := os.Stat(h.out("purging")); err == nil {
		t.Error("purge did not remove the output folder")
	}

	h.eventually("no work folders left", func() bool { return h.empty(h.f.Incomplete) && h.empty(h.f.Staging) })
	if _, err := os.Stat(filepath.Join(orphan, "keep.mkv")); err != nil {
		t.Fatalf("unknown complete/ entry touched: %v", err)
	}
	if got := h.e.Status().UnknownComplete; !slices.Equal(got, []string{orphan}) {
		t.Fatalf("UnknownComplete = %q, want %q", got, orphan)
	}
}

func (h *harness) empty(dir string) bool {
	h.t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		h.t.Fatal(err)
	}
	return len(entries) == 0
}

// A sweep and a Delete that race on the same completed job act on it
// exactly once: either the sweep drops the row or Delete hides it. The
// stale case is the race's worst order: the sweep planned its action before
// the Delete and applies it after.
func TestSweepRacingDeleteActsOnce(t *testing.T) {
	h := newHarness(t)
	completed := func(id string) {
		h.seed(id, job.Completed, data(1200, 1), func(j *job.Job) {
			j.OutputPath, j.OutputName, j.Finished = h.out(id), id, h.clock.now()
		})
	}

	completed("stale")
	h.open()
	f, jobs, err := h.e.facts(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	planned := janitor.Sweep(f, jobs, h.clock.now(), h.e.Settings().Cleanup)
	if err := h.e.Delete(t.Context(), "stale"); err != nil {
		t.Fatal(err)
	}
	h.e.apply(t.Context(), planned)
	if j := h.row("stale"); j.State != job.Deleted || j.PurgePending {
		t.Fatalf("stale plan acted after Delete: %s purge=%v", j.State, j.PurgePending)
	}

	var swept, deleted int
	for i := range 60 {
		id := fmt.Sprintf("race%d", i)
		completed(id)
		h.open()
		var wg sync.WaitGroup
		var delErr error
		wg.Go(func() {
			time.Sleep(time.Duration(rand.N(1500)) * time.Microsecond)
			delErr = h.e.Delete(t.Context(), job.ID(id))
		})
		wg.Go(func() {
			if err := h.e.sweep(t.Context()); err != nil {
				t.Error(err)
			}
		})
		wg.Wait()
		switch {
		case !h.has(job.ID(id)) && errors.Is(delErr, ErrNotFound):
			swept++
		case delErr == nil && h.row(job.ID(id)).State == job.Deleted && !h.row(job.ID(id)).PurgePending:
			deleted++
		default:
			t.Fatalf("%s: row present=%v, Delete err %v", id, h.has(job.ID(id)), delErr)
		}
	}
	t.Logf("sweep won %d, delete won %d", swept, deleted)
}

// When complete/ cannot be read, neither reconcile nor a sweep acts: a
// dropped mount must not wipe history or leftovers it cannot see.
func TestUnreadableCompleteActsOnNothing(t *testing.T) {
	h := newHarness(t)
	h.seed("done", job.Completed, data(1200, 1), func(j *job.Job) {
		j.OutputPath, j.OutputName, j.Finished = h.out("done"), "done", h.clock.now()
	})
	h.seed("crashed", job.Extracting, data(1200, 2), nil)
	h.write(filepath.Join(h.f.Incomplete, "stray", "a.bin"), []byte("x"))
	if err := os.Chmod(h.f.Complete, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(h.f.Complete, 0o755) })
	h.open()
	h.e.housekeepEvery = 5 * time.Millisecond
	h.start()
	time.Sleep(50 * time.Millisecond)
	if err := h.e.sweep(t.Context()); err != nil {
		t.Fatal(err)
	}
	if j := h.row("done"); j.State != job.Completed {
		t.Fatalf("done: %s", j.State)
	}
	if j := h.row("crashed"); j.State != job.Extracting {
		t.Fatalf("crashed: %s, want left alone", j.State)
	}
	if _, err := os.Stat(filepath.Join(h.f.Incomplete, "stray")); err != nil {
		t.Fatalf("stray removed: %v", err)
	}
}

// The periodic sweep drops a completed job whose output was imported away,
// deletes a stale *arr job when the opt-in is on, and expires a deleted
// job's row and report after 14 days.
func TestSweepRules(t *testing.T) {
	h := newHarness(t)
	set := h.e.Settings()
	set.Cleanup = settings.Cleanup{Days: 14, ArrDelete: true}
	if err := h.st.SaveSettings(t.Context(), set); err != nil {
		t.Fatal(err)
	}
	h.seed("imported", job.Completed, data(1200, 1), func(j *job.Job) {
		j.OutputPath, j.OutputName, j.Finished = h.out("imported"), "imported", h.clock.now()
	})
	if err := os.MkdirAll(h.out("imported"), 0o777); err != nil {
		t.Fatal(err)
	}
	h.seed("stale", job.Completed, data(1200, 2), func(j *job.Job) {
		j.OutputPath, j.OutputName, j.Finished = h.out("stale"), "stale", h.clock.now()
	})
	h.write(filepath.Join(h.out("stale"), "stale.bin"), data(1200, 2))
	h.seed("gone", job.Deleted, data(1200, 3), func(j *job.Job) { j.Deleted = h.clock.now() })
	h.open()
	h.e.housekeepEvery = 5 * time.Millisecond
	h.start()

	h.eventually("imported dropped", func() bool { return !h.has("imported") })
	if _, err := os.Stat(h.out("imported")); err == nil {
		t.Fatal("empty output folder left behind")
	}
	if j := h.row("stale"); j.State != job.Completed {
		t.Fatalf("stale acted on early: %s", j.State)
	}
	h.clock.advance(15 * 24 * time.Hour)
	h.waitState("stale", job.Deleted)
	h.eventually("gone expired", func() bool { return !h.has("gone") })
	if _, err := h.e.Report(t.Context(), "gone"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("report after expiry: %v", err)
	}
	if _, err := os.Stat(h.out("stale")); err == nil {
		t.Fatal("stale delete kept the files")
	}
	h.clock.advance(15 * 24 * time.Hour)
	h.eventually("stale expired", func() bool { return !h.has("stale") })
}

func (h *harness) has(id job.ID) bool {
	jobs, err := h.st.Jobs(context.Background())
	if err != nil {
		h.t.Fatal(err)
	}
	return slices.ContainsFunc(jobs, func(j job.Job) bool { return j.ID == id })
}

// Low free space pauses with disk_full before admission and every check;
// space coming back lifts it and the job completes.
func TestFreeSpaceGuard(t *testing.T) {
	h := newHarness(t)
	h.free.Store(minFreeSpace - 1)
	nzb := h.pool.Post(segSize, enginetest.File{Name: "a.bin", Data: data(1500, 1)})
	h.start()
	if got := h.e.Status().PauseReasons; !slices.Equal(got, []PauseReason{PauseDiskFull}) {
		t.Fatalf("pause reasons at ready = %v, want disk_full", got)
	}
	id := h.add(nzb, "A", "tv")
	time.Sleep(50 * time.Millisecond)
	if j := h.row(id); j.State != job.Queued {
		t.Fatalf("admitted while disk full: %s", j.State)
	}
	if v := h.view(id); !v.Paused {
		t.Fatal("view not paused")
	}
	h.free.Store(minFreeSpace)
	h.waitState(id, job.Completed)
	if got := h.e.Status(); len(got.PauseReasons) != 0 || got.FreeSpace != minFreeSpace {
		t.Fatalf("status after space returned: %+v", got)
	}
}
