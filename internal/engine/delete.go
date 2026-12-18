package engine

import (
	"context"
	"errors"
	"slices"

	"github.com/srliao/snzbd/internal/core/job"
	"github.com/srliao/snzbd/internal/store"
)

type DeleteOption int

// WithFiles also removes a completed job's folder in complete/.
const WithFiles DeleteOption = iota + 1

// Delete deletes a job in any state. It records the intent first, then
// cancels the job's download or post-processing, waits until it has
// returned so no file is open and no tool runs, and only then removes the
// job's folders. The report stays readable for 14 days.
func (e *Engine) Delete(ctx context.Context, id job.ID, opts ...DeleteOption) error {
	withFiles := slices.Contains(opts, WithFiles)
	for {
		e.mu.Lock()
		ent := e.jobs[id]
		if ent == nil || ent.job.State == job.Deleted {
			e.mu.Unlock()
			return ErrNotFound
		}
		from := ent.job.State
		e.mu.Unlock()
		err := e.deleteFrom(ctx, id, from, withFiles)
		if !errors.Is(err, store.ErrStateChanged) {
			return err
		}
	}
}

// deleteFrom deletes the job only while it is in from, which is the
// compare-and-set of both Delete and the janitor's DeleteStale.
func (e *Engine) deleteFrom(ctx context.Context, id job.ID, from job.State, withFiles bool) error {
	var published string
	// A moving job's folder is in complete/ but the job never completed, so
	// it goes too.
	keep := withFiles || from == job.Moving
	err := e.transition(ctx, id, from, job.Deleted, func(j *job.Job) {
		j.PurgePending = true
		if !keep {
			j.OutputPath = ""
		}
		published = j.OutputPath
	})
	if err != nil {
		return err
	}
	ctx = context.WithoutCancel(ctx)
	e.mu.Lock()
	var st *stage
	if ent := e.jobs[id]; ent != nil {
		st = ent.stage
	}
	e.mu.Unlock()
	if st != nil {
		st.cancel(errDeleted)
		<-st.done
	}
	if err := e.layout.Remove(id, published); err != nil {
		return err
	}
	return e.transition(ctx, id, job.Deleted, job.Deleted, func(j *job.Job) { j.PurgePending = false })
}
