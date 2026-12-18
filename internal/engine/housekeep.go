package engine

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"time"

	"github.com/srliao/snzbd/internal/core/job"
	"github.com/srliao/snzbd/internal/engine/internal/janitor"
	"github.com/srliao/snzbd/internal/store"
)

// minFreeSpace is the free space under incomplete/ and staging/ below which
// the queue pauses with disk_full.
const minFreeSpace = 1 << 30

// reconcile settles the states a crash or a SIGTERM left behind, then runs
// the first sweep. It runs before admission starts and before ready is set.
func (e *Engine) reconcile(ctx context.Context) error {
	f, jobs, err := e.facts(ctx)
	if err != nil {
		return err
	}
	if !f.CompleteReadable {
		e.log.Error("complete/ is not readable; startup reconcile skipped, so crashed jobs stay as they are until the next restart")
	}
	e.apply(ctx, janitor.Reconcile(f, jobs))
	return e.sweep(ctx)
}

// sweep applies the housekeeping rules and refreshes the list of unknown
// entries in complete/ that Status shows.
func (e *Engine) sweep(ctx context.Context) error {
	f, jobs, err := e.facts(ctx)
	if err != nil {
		return err
	}
	if !f.CompleteReadable {
		e.log.Warn("complete/ is not readable; sweep skipped")
		return nil
	}
	e.mu.Lock()
	cfg := e.set.Cleanup
	e.mu.Unlock()
	unknown := e.apply(ctx, janitor.Sweep(f, jobs, e.now(), cfg))
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, p := range unknown {
		if !slices.Contains(e.unknown, p) {
			e.log.Warn("unknown item in complete/; left in place", "path", p)
		}
	}
	e.unknown = unknown
	return nil
}

func (e *Engine) housekeepLoop(ctx context.Context) {
	t := time.NewTicker(e.housekeepEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		if err := e.sweep(ctx); err != nil {
			e.log.Warn("sweep", "err", err)
		}
	}
}

// facts scans the three roots, then snapshots the jobs, then probes each
// recorded output. Scanning first means a job that publishes meanwhile is
// in the snapshot with its output, never an unknown entry.
func (e *Engine) facts(ctx context.Context) (janitor.Facts, []job.Job, error) {
	e.mu.Lock()
	var folders []string
	for _, c := range e.set.Categories {
		folders = append(folders, c.Folder)
	}
	for _, ent := range e.jobs {
		folders = append(folders, ent.job.Folder)
	}
	e.mu.Unlock()
	slices.Sort(folders)
	ls, err := e.layout.Scan(slices.Compact(folders)...)
	if err != nil {
		return janitor.Facts{}, nil, err
	}
	jobs, err := e.st.Jobs(ctx)
	if err != nil {
		return janitor.Facts{}, nil, err
	}
	f := janitor.Facts{
		Incomplete:       ls.Incomplete,
		Staging:          ls.Staging,
		CompleteReadable: ls.CompleteReadable,
		Outputs:          map[job.ID]janitor.Output{},
	}
	if !ls.CompleteReadable {
		return f, jobs, nil
	}
	for _, rel := range ls.Complete {
		f.Complete = append(f.Complete, filepath.Join(e.complete, rel))
	}
	for _, j := range jobs {
		if j.OutputPath == "" || (j.State != job.Completed && j.State != job.Moving) {
			continue
		}
		exists, empty, err := e.layout.Output(j.OutputPath)
		switch {
		case err != nil:
			e.log.Warn("probe output", "job_id", j.ID, "err", err)
		case !exists:
			f.Outputs[j.ID] = janitor.OutputMissing
		case empty:
			f.Outputs[j.ID] = janitor.OutputEmpty
		default:
			f.Outputs[j.ID] = janitor.OutputPresent
		}
	}
	return f, jobs, nil
}

// apply runs each action and returns the unknown complete/ entries the
// actions report. An action whose job left its expected state is skipped.
func (e *Engine) apply(ctx context.Context, actions []janitor.Action) (unknown []string) {
	for _, a := range actions {
		switch a.Kind {
		case janitor.ReportUnknownComplete:
			unknown = append(unknown, a.Entry)
			continue
		case janitor.FlagStale:
			// JobView derives Stale from the clock, so there is nothing to store.
			continue
		}
		log := e.log.With("action", a.Kind.String())
		if a.Job != "" {
			log = log.With("job_id", a.Job, "expected", a.ExpectedState)
		} else {
			log = log.With("entry", a.Entry)
		}
		switch err := e.act(ctx, a); {
		case err == nil:
			log.Info("housekeeping")
		case errors.Is(err, store.ErrStateChanged), errors.Is(err, ErrNotFound), errors.Is(err, store.ErrNotFound):
			log.Debug("housekeeping skipped; job changed", "err", err)
		default:
			log.Warn("housekeeping failed", "err", err)
		}
	}
	return unknown
}

// act applies one action. Every job action goes through transition, drop
// or deleteFrom, each a compare-and-set on the action's expected state, so
// a racing Delete and a sweep never both act on the job. Files are touched
// only after a check that the job is still in that state, and in an order
// that a crash can repeat.
func (e *Engine) act(ctx context.Context, a janitor.Action) error {
	id, from := a.Job, a.ExpectedState
	switch a.Kind {
	case janitor.Requeue:
		return e.transition(ctx, id, from, job.Queued, nil)
	case janitor.RestartPostProc:
		if _, err := e.still(id, from); err != nil {
			return err
		}
		if err := e.layout.ClearStage(id); err != nil {
			return err
		}
		return e.transition(ctx, id, from, job.Downloaded, func(j *job.Job) { j.Damaged = true })
	case janitor.FinishMove:
		ent, err := e.still(id, from)
		if err != nil {
			return err
		}
		e.removeWork(ent)
		return e.transition(ctx, id, from, job.Completed, nil)
	case janitor.RedoPublish:
		return e.redoPublish(ctx, id)
	case janitor.FailPublish:
		ent, err := e.still(id, from)
		if err != nil {
			return err
		}
		e.removeWork(ent)
		return e.transition(ctx, id, from, job.Failed, func(j *job.Job) { j.Reason = job.ReasonPublishFailed })
	case janitor.FinishPurge:
		ent, err := e.still(id, from)
		if err != nil {
			return err
		}
		if !ent.job.PurgePending {
			return nil
		}
		if err := e.layout.Remove(id, ent.job.OutputPath); err != nil {
			return err
		}
		return e.transition(ctx, id, from, from, func(j *job.Job) { j.PurgePending = false })
	case janitor.RemoveWork:
		ent, err := e.still(id, from)
		if err != nil {
			return err
		}
		if err := e.transition(ctx, id, from, from, nil); err != nil {
			return err
		}
		e.removeWork(ent)
		return nil
	case janitor.DropHistory:
		return e.drop(ctx, id, from, func(j job.Job) error { return e.layout.RemoveEmpty(j.OutputPath) })
	case janitor.ExpireReport:
		return e.drop(ctx, id, from, nil)
	case janitor.DeleteStale:
		return e.deleteFrom(ctx, id, from, true)
	case janitor.RemoveUnknownIncomplete, janitor.RemoveUnknownStaging:
		return e.layout.Remove(job.ID(a.Entry), "")
	}
	return nil
}

// still returns the job's entry while it is in state s and runs no stage.
func (e *Engine) still(id job.ID, s job.State) (*entry, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	ent := e.jobs[id]
	switch {
	case ent == nil:
		return nil, ErrNotFound
	case ent.job.State != s || ent.stage != nil:
		return nil, store.ErrStateChanged
	}
	return ent, nil
}

// redoPublish publishes staging/<job> of a moving job again, inside a stage
// so a Delete waits for the rename to return.
func (e *Engine) redoPublish(ctx context.Context, id job.ID) error {
	e.mu.Lock()
	ent := e.jobs[id]
	if ent == nil || ent.job.State != job.Moving || ent.stage != nil {
		e.mu.Unlock()
		return store.ErrStateChanged
	}
	jctx := e.startStageLocked(ctx, ent)
	e.mu.Unlock()
	defer e.endStage(ent)
	state := job.Moving
	err := e.publish(context.WithoutCancel(jctx), ent, nil, &state)
	if err != nil {
		e.postFailed(jctx, ent, state, err)
	}
	return err
}
