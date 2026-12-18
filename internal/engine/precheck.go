package engine

import (
	"context"
	"errors"

	"github.com/srliao/snzbd/internal/core/job"
	"github.com/srliao/snzbd/internal/engine/internal/sched"
	"github.com/srliao/snzbd/internal/store"
)

// precheck is the one pre-check running on the STAT lane.
type precheck struct {
	id     job.ID
	cancel context.CancelFunc
}

// precheckLoop checks, one at a time, the queued jobs that wait behind an
// active download, and fails a job whose missing articles par2 cannot
// repair. Admission cancels the check of the job it starts.
func (e *Engine) precheckLoop(ctx context.Context) {
	for e.wait(ctx, func() bool { return e.nextPrecheckLocked() != nil }) {
		e.precheck(ctx)
	}
}

func (e *Engine) nextPrecheckLocked() *entry {
	if !e.downloadingLocked() {
		return nil
	}
	return e.oldestLocked(func(ent *entry) bool {
		return ent.job.State == job.Queued && ent.stage == nil && !ent.checked
	})
}

func (e *Engine) precheck(ctx context.Context) {
	e.mu.Lock()
	ent := e.nextPrecheckLocked()
	if ent == nil {
		e.mu.Unlock()
		return
	}
	ent.checked = true
	pctx, cancel := context.WithCancel(ctx)
	e.checking = &precheck{id: ent.id, cancel: cancel}
	e.mu.Unlock()
	defer func() {
		e.mu.Lock()
		e.checking = nil
		e.mu.Unlock()
		cancel()
	}()

	n, err := e.nzb(ctx, ent.id)
	if err != nil {
		ent.log.Error("pre-check", "err", err)
		return
	}
	v := e.sched.Precheck(pctx, sched.Work{ID: ent.id, NZB: n, Log: ent.log})
	if v.Err != nil {
		ent.log.Info("pre-check stopped", "err", v.Err)
		return
	}
	ent.log.Info("pre-check", "checked", v.Checked, "missing", v.Missing, "reason", v.Reason)
	e.mu.Lock()
	if ent.report != nil {
		ent.report.Precheck = &v.Precheck
	}
	e.saveReportLocked(ctx, ent)
	// Failing takes the job's stage, so admission cannot create its folder
	// while the failure removes it.
	fail := v.Reason != "" && ent.job.State == job.Queued && ent.stage == nil
	if fail {
		e.startStageLocked(ctx, ent)
	}
	e.mu.Unlock()
	if !fail {
		return
	}
	defer e.endStage(ent)
	e.removeWork(ent)
	if err := e.transition(ctx, ent.id, job.Queued, job.Failed, func(j *job.Job) { j.Reason = v.Reason }); err != nil && !errors.Is(err, store.ErrStateChanged) {
		ent.log.Error("fail job", "err", err)
	}
}
