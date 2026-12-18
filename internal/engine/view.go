package engine

import (
	"context"
	"errors"
	"maps"
	"slices"
	"time"

	"github.com/srliao/snzbd/internal/core/job"
	"github.com/srliao/snzbd/internal/store"
)

// Filter picks the queue (Final false) or the history (Final true:
// completed and failed jobs). Deleted jobs are in neither.
type Filter struct {
	Final bool
}

// JobView is the one live view of a job that the UI, the native API and
// the SABnzbd API read. Every derived field is computed here.
type JobView struct {
	ID       job.ID
	Name     string
	Category string
	Source   job.Source
	Priority int
	State    job.State
	Reason   job.Reason
	// Paused is set while the job waits for a download and the queue has a
	// pause reason.
	Paused bool
	// Size and Downloaded are NZB bytes; both are zero once the job is final.
	Size, Downloaded int64
	// Percent is the download progress, 0 to 100.
	Percent float64
	// TimeLeft is when the job will be downloaded at the current speed,
	// counting the jobs ahead of it; zero when unknown or done.
	TimeLeft   time.Duration
	OutputName string
	OutputPath string
	// Stale marks an *arr job that has sat in complete/ past the cleanup
	// rule's N days.
	Stale    bool
	Added    time.Time
	Finished time.Time
}

// Status is the queue's live state, read from memory.
type Status struct {
	PauseReasons []PauseReason
	// Speed is bytes per second over the last checkpoint interval.
	Speed int64
	// Idle says why the link is not full: no_work, paused,
	// provider_backoff, backfill, buffer_wait or conns_saturated.
	Idle string
	// Remaining is the bytes left to download in the queue.
	Remaining int64
	TimeLeft  time.Duration
	// FreeSpace is the free bytes under incomplete/ and staging/ at the last
	// check.
	FreeSpace uint64
	// UnknownComplete is the entries in complete/ that no job owns, from the
	// last sweep, as absolute paths. They are logged and never deleted.
	UnknownComplete []string
}

// Jobs returns the queue in queue order, or the history newest first.
func (e *Engine) Jobs(_ context.Context, f Filter) ([]JobView, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	var ents []*entry
	for _, ent := range e.jobs {
		s := ent.job.State
		if s != job.Deleted && final(s) == f.Final {
			ents = append(ents, ent)
		}
	}
	slices.SortFunc(ents, func(a, b *entry) int { return queueOrder(a.job, b.job) })
	if f.Final {
		slices.Reverse(ents)
	}
	now, rate := e.now(), e.rateLocked()
	stale := time.Duration(e.set.Cleanup.Days) * 24 * time.Hour
	var ahead int64
	views := make([]JobView, len(ents))
	for i, ent := range ents {
		j := ent.job
		v := JobView{
			ID: j.ID, Name: j.Name, Category: j.Category, Source: j.Source, Priority: j.Priority,
			State: j.State, Reason: j.Reason, OutputName: j.OutputName, OutputPath: j.OutputPath,
			Added: j.Added, Finished: j.Finished,
			Size: ent.size, Downloaded: ent.done,
			Paused: len(e.paused) > 0 && (j.State == job.Queued || j.State == job.Downloading),
			Stale:  j.State == job.Completed && j.Source == job.SourceArr && now.After(j.Finished.Add(stale)),
		}
		switch {
		case j.State == job.Completed:
			v.Percent = 100
		case ent.size > 0:
			v.Percent = float64(ent.done) * 100 / float64(ent.size)
		}
		if left := ent.left(); left > 0 {
			ahead += left
			v.TimeLeft = timeLeft(ahead, rate)
		}
		views[i] = v
	}
	return views, nil
}

func (e *Engine) Status() Status {
	idle := e.sched.Idle()
	e.mu.Lock()
	defer e.mu.Unlock()
	s := Status{PauseReasons: e.pauseReasonsLocked(), Speed: e.rateLocked(), Idle: idle.String(), FreeSpace: e.freeSpace, UnknownComplete: slices.Clone(e.unknown)}
	for _, ent := range e.jobs {
		s.Remaining += ent.left()
	}
	s.TimeLeft = timeLeft(s.Remaining, s.Speed)
	return s
}

// Report returns the job's report. While the job runs it is the live one,
// with the time spent so far in the current state.
func (e *Engine) Report(ctx context.Context, id job.ID) (job.Report, error) {
	e.mu.Lock()
	if ent := e.jobs[id]; ent != nil && ent.report != nil {
		r := *ent.report
		r.Stages = maps.Clone(r.Stages)
		r.Stages[ent.job.State] += e.now().Sub(ent.entered)
		r.MissingByProvider = maps.Clone(r.MissingByProvider)
		r.ToolRuns = slices.Clone(r.ToolRuns)
		e.mu.Unlock()
		return r, nil
	}
	e.mu.Unlock()
	r, err := e.st.Report(ctx, id)
	if errors.Is(err, store.ErrNotFound) {
		return job.Report{}, ErrNotFound
	}
	return r, err
}

// left is the bytes still to download; missing articles of a downloaded
// job are not.
func (ent *entry) left() int64 {
	if ent.job.State != job.Queued && ent.job.State != job.Downloading {
		return 0
	}
	return max(ent.size-ent.done, 0)
}

func (e *Engine) rateLocked() int64 {
	if !e.downloadingLocked() {
		return 0
	}
	return e.speed.rate
}

func timeLeft(bytes, rate int64) time.Duration {
	if rate <= 0 || bytes <= 0 {
		return 0
	}
	return time.Duration(float64(bytes) / float64(rate) * float64(time.Second))
}
