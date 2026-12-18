package engine

import (
	"context"
	"fmt"
	"time"

	"github.com/srliao/snzbd/internal/core/job"
	"github.com/srliao/snzbd/internal/store"
)

// transition is the only state change. It checks the move, writes the row
// with a compare-and-set on from, then updates the live view and saves the
// report. edit may change other fields of the row; it runs only when the
// job is still in from. from == to rewrites the row without a move.
func (e *Engine) transition(ctx context.Context, id job.ID, from, to job.State, edit func(*job.Job)) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	ent := e.jobs[id]
	if ent == nil {
		return fmt.Errorf("%w: %s", ErrNotFound, id)
	}
	if ent.job.State != from {
		return fmt.Errorf("%w: job %s is %s, not %s", store.ErrStateChanged, id, ent.job.State, from)
	}
	if from != to {
		if err := job.ValidateMove(from, to); err != nil {
			return err
		}
	}
	now := e.now()
	next := ent.job
	next.State = to
	switch {
	case from == to:
	case to == job.Completed, to == job.Failed:
		next.Finished = now
	case to == job.Deleted:
		next.Deleted = now
	}
	if edit != nil {
		edit(&next)
	}
	if err := e.st.UpdateState(ctx, from, next); err != nil {
		return err
	}
	ent.job = next
	if from != to {
		ent.log.Info("job state", "from", from, "to", to, "reason", next.Reason)
		if ent.report != nil {
			ent.report.Stages[from] += now.Sub(ent.entered)
			ent.report.Reason = next.Reason
		}
		ent.entered = now
	}
	if final(to) {
		ent.size, ent.done = 0, 0
	}
	e.saveReportLocked(ctx, ent)
	if final(to) {
		ent.report = nil
	}
	e.notifyLocked()
	return nil
}

func (e *Engine) saveReportLocked(ctx context.Context, ent *entry) {
	if ent.report == nil {
		return
	}
	if err := e.st.SaveReport(ctx, *ent.report); err != nil {
		ent.log.Warn("save report", "err", err)
	}
}

func newReport(j job.Job) job.Report {
	return job.Report{JobID: j.ID, Added: j.Added, Source: j.Source, Key: j.Key, Stages: map[job.State]time.Duration{}}
}

// drop removes the job's row, with its NZB and report, and its live entry,
// only while the job is in from: the compare-and-set of a janitor action
// that ends the job's record rather than moving it. before runs first under
// the same lock; when it fails, nothing is dropped.
func (e *Engine) drop(ctx context.Context, id job.ID, from job.State, before func(job.Job) error) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	ent := e.jobs[id]
	if ent == nil {
		return fmt.Errorf("%w: %s", ErrNotFound, id)
	}
	if ent.job.State != from || ent.stage != nil {
		return fmt.Errorf("%w: job %s is %s, not %s", store.ErrStateChanged, id, ent.job.State, from)
	}
	if before != nil {
		if err := before(ent.job); err != nil {
			return err
		}
	}
	if err := e.st.RemoveJob(ctx, id, from); err != nil {
		return err
	}
	delete(e.jobs, id)
	ent.log.Info("job removed", "state", from)
	e.notifyLocked()
	return nil
}
