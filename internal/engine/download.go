package engine

import (
	"context"
	"errors"
	"maps"
	"time"

	"github.com/srliao/snzbd/internal/core/job"
	"github.com/srliao/snzbd/internal/engine/internal/sched"
	"github.com/srliao/snzbd/internal/store"
)

// admitLoop admits the oldest queued job each time sched has room for one.
func (e *Engine) admitLoop(ctx context.Context) {
	queued := func() bool { return e.nextQueuedLocked() != nil }
	for e.wait(ctx, queued) {
		if err := e.sched.WaitForWork(ctx); err != nil {
			return
		}
		if !e.admit(ctx) {
			e.releaseAdmission()
		}
	}
}

func (e *Engine) nextQueuedLocked() *entry {
	return e.oldestLocked(func(ent *entry) bool { return ent.job.State == job.Queued && ent.stage == nil })
}

// admit starts the oldest queued job's download. It reports false when no
// job started.
func (e *Engine) admit(ctx context.Context) bool {
	if !e.checkSpace() {
		return false
	}
	e.mu.Lock()
	ent := e.nextQueuedLocked()
	if ent == nil {
		e.mu.Unlock()
		return false
	}
	jctx := e.startStageLocked(ctx, ent)
	if e.checking != nil && e.checking.id == ent.id {
		e.checking.cancel()
	}
	damaged := ent.job.Damaged
	e.mu.Unlock()

	dl, progress, err := e.prepare(ctx, ent)
	if err == nil {
		err = e.transition(ctx, ent.id, job.Queued, job.Downloading, nil)
	}
	if err != nil {
		if !errors.Is(err, store.ErrStateChanged) && ctx.Err() == nil {
			ent.log.Error("admission failed", "err", err)
			e.setPause(PauseStorageError, true)
		}
		e.endStage(ent)
		return false
	}
	e.mu.Lock()
	if !e.downloadingLocked() {
		e.speed.restart(time.Now())
	}
	ent.dl = dl
	e.notifyLocked()
	e.mu.Unlock()
	progress.Damaged = progress.Damaged || damaged
	go e.download(jctx, ent, sched.Work{ID: ent.id, NZB: dl.nzb, Files: dl.dir, Progress: progress, Log: ent.log})
	return true
}

// prepare loads what a download needs: the NZB, the saved bitmap and the
// job's folder in incomplete/.
func (e *Engine) prepare(ctx context.Context, ent *entry) (*download, sched.Progress, error) {
	n, err := e.nzb(ctx, ent.id)
	if err != nil {
		return nil, sched.Progress{}, err
	}
	p, err := e.st.Progress(ctx, ent.id)
	if err != nil {
		return nil, sched.Progress{}, err
	}
	names := make([]string, len(n.Files))
	for i, f := range n.Files {
		names[i] = f.Name
	}
	dir, err := e.layout.Create(ent.id, names)
	if err != nil {
		return nil, sched.Progress{}, err
	}
	return &download{nzb: n, dir: dir}, sched.Progress{Done: p.Done, Damaged: p.Damaged}, nil
}

func (e *Engine) downloadingLocked() bool {
	for _, ent := range e.jobs {
		if ent.dl != nil {
			return true
		}
	}
	return false
}

// download runs one job's download stage and moves the job on by its
// outcome: failed, back to queued with its bitmap saved, or downloaded.
func (e *Engine) download(ctx context.Context, ent *entry, work sched.Work) {
	defer e.endStage(ent)
	out := e.sched.Download(ctx, work)
	bg := context.WithoutCancel(ctx)

	e.mu.Lock()
	e.speed.add(e.creditLocked(ent, out.Progress))
	ent.dl = nil
	if ent.report != nil {
		if len(out.MissingByProvider) > 0 {
			if ent.report.MissingByProvider == nil {
				ent.report.MissingByProvider = map[string]int{}
			}
			maps.Copy(ent.report.MissingByProvider, out.MissingByProvider)
		}
		if out.Par2 != nil {
			ent.report.Par2 = out.Par2
		}
	}
	e.mu.Unlock()

	damaged := func(j *job.Job) { j.Damaged = out.Progress.Damaged }
	switch {
	case out.Reason != "":
		e.removeWork(ent)
		err := e.transition(bg, ent.id, job.Downloading, job.Failed, func(j *job.Job) {
			damaged(j)
			j.Reason = out.Reason
		})
		if err != nil && !errors.Is(err, store.ErrStateChanged) {
			ent.log.Error("fail job", "err", err)
		}
	case out.Interrupted != nil:
		e.ckMu.Lock()
		_, err := e.st.SaveProgress(bg, []store.Progress{{JobID: ent.id, Damaged: out.Progress.Damaged, Done: out.Progress.Done}})
		e.ckMu.Unlock()
		if err != nil {
			ent.log.Error("save progress", "err", err)
		}
		if err := e.transition(bg, ent.id, job.Downloading, job.Queued, damaged); err != nil && !errors.Is(err, store.ErrStateChanged) {
			ent.log.Error("requeue", "err", err)
		}
		if r, ok := pauseFor(out.Interrupted); ok {
			ent.log.Warn("download interrupted; queue paused", "reason", r, "err", out.Interrupted)
			e.setPause(r, true)
		}
	default:
		if err := e.transition(bg, ent.id, job.Downloading, job.Downloaded, damaged); err != nil && !errors.Is(err, store.ErrStateChanged) {
			ent.log.Error("finish download", "err", err)
		}
	}
}

// creditLocked moves ent's written bytes to p and returns how many are new.
func (e *Engine) creditLocked(ent *entry, p sched.Progress) int64 {
	if ent.dl == nil {
		return 0
	}
	done := doneBytes(ent.dl.nzb, p.Done)
	delta := max(done-ent.done, 0)
	ent.done = max(done, ent.done)
	return delta
}
