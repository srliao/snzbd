package engine

import (
	"context"
	"time"

	"github.com/srliao/snzbd/internal/store"
)

// checkpointLoop saves every active download's bitmap every
// checkpointEvery, and only while a download is active, so an idle engine
// does no work.
func (e *Engine) checkpointLoop(ctx context.Context) {
	for e.wait(ctx, e.downloadingLocked) {
		t := time.NewTimer(e.checkpointEvery)
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-t.C:
		}
		e.checkpoint(ctx)
	}
}

// checkpoint copies each bitmap, fsyncs the files written since the last
// checkpoint, then saves the copies. So every article in a saved bitmap is
// on disk. A job no longer downloading is skipped by SaveProgress.
func (e *Engine) checkpoint(ctx context.Context) {
	e.ckMu.Lock()
	defer e.ckMu.Unlock()
	e.mu.Lock()
	var active []*entry
	for _, ent := range e.jobs {
		if ent.dl != nil {
			active = append(active, ent)
		}
	}
	e.mu.Unlock()

	var saves []store.Progress
	start := time.Now()
	for _, ent := range active {
		p, ok := e.sched.Progress(ent.id)
		if !ok {
			continue
		}
		e.mu.Lock()
		dl := ent.dl
		e.mu.Unlock()
		if dl == nil {
			continue
		}
		if err := dl.dir.Sync(); err != nil {
			ent.log.Warn("checkpoint sync", "err", err)
			continue
		}
		saves = append(saves, store.Progress{JobID: ent.id, Damaged: p.Damaged, Done: p.Done})
		e.mu.Lock()
		e.speed.add(e.creditLocked(ent, p))
		e.mu.Unlock()
	}
	e.m.CheckpointSync(time.Since(start))
	if len(saves) > 0 {
		if _, err := e.st.SaveProgress(ctx, saves); err != nil {
			e.log.Error("checkpoint save", "err", err)
		}
	}
	e.mu.Lock()
	e.speed.sample(time.Now())
	e.mu.Unlock()
}

// speed is the download rate over the last checkpoint interval.
type speed struct {
	since time.Time
	bytes int64
	rate  int64
}

func (s *speed) restart(now time.Time) { *s = speed{since: now} }

func (s *speed) add(n int64) { s.bytes += n }

func (s *speed) sample(now time.Time) {
	if d := now.Sub(s.since); d > 0 {
		s.rate = int64(float64(s.bytes) / d.Seconds())
	}
	s.since, s.bytes = now, 0
}
