package engine

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/srliao/snzbd/internal/core/article"
	"github.com/srliao/snzbd/internal/engine/internal/jobdir"
	"github.com/srliao/snzbd/internal/metrics"
)

// PauseReason is why the queue is paused. Pause is not a job state: any
// reason closes the admission and grant gate for every job.
type PauseReason string

const (
	PauseUser         PauseReason = "user"
	PauseDiskFull     PauseReason = "disk_full"
	PauseStorageError PauseReason = "storage_error"
	PauseNoProvider   PauseReason = "no_provider"
)

var pauseLabels = map[PauseReason]metrics.PauseReason{
	PauseUser:         metrics.PauseUser,
	PauseDiskFull:     metrics.PauseDiskFull,
	PauseStorageError: metrics.PauseStorageError,
	PauseNoProvider:   metrics.PauseNoProvider,
}

// SetPaused sets or clears the user's global pause. Articles in flight
// finish and count; nothing is cancelled.
func (e *Engine) SetPaused(_ context.Context, paused bool) error {
	e.setPause(PauseUser, paused)
	return nil
}

func (e *Engine) setPause(r PauseReason, on bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.paused[r] == on {
		return
	}
	if on {
		e.paused[r] = true
	} else {
		delete(e.paused, r)
	}
	e.m.Paused(pauseLabels[r], on)
	e.sched.SetGate(e.gateOpenLocked())
	e.notifyLocked()
}

func (e *Engine) gateOpenLocked() bool { return len(e.paused) == 0 && !e.closing.Load() }

// releaseAdmission gives back the admission WaitForWork reserved when no
// job could start. Only a closed gate releases it.
func (e *Engine) releaseAdmission() {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.sched.SetGate(false)
	e.sched.SetGate(e.gateOpenLocked())
}

func (e *Engine) pauseReasonsLocked() []PauseReason {
	var out []PauseReason
	for r := range e.paused {
		out = append(out, r)
	}
	slices.Sort(out)
	return out
}

// pauseFor maps why a download stopped to the pause reason it sets. A
// cancelled job or a closing pool sets none; any other storage failure is
// storage_error, which the storage probe clears.
func pauseFor(err error) (PauseReason, bool) {
	switch {
	case errors.Is(err, article.ErrNoProvider):
		return PauseNoProvider, true
	case errors.Is(err, jobdir.ErrNoSpace):
		return PauseDiskFull, true
	case errors.Is(err, article.ErrClosed), errors.Is(err, errDeleted),
		errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return "", false
	}
	return PauseStorageError, true
}

// watchLoop credits idle seconds while nothing changes, runs the
// free-space guard, lifts storage_error once the storage probe passes, and
// lifts no_provider once the pool has capacity again. If no provider works
// yet, the next fetch fails at once and sets it again.
func (e *Engine) watchLoop(ctx context.Context) {
	t := time.NewTicker(e.watchEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		e.sched.Idle()
		e.checkSpace()
		e.mu.Lock()
		noProvider, storage := e.paused[PauseNoProvider], e.paused[PauseStorageError]
		e.mu.Unlock()
		if storage {
			if err := e.layout.Probe(); err == nil {
				e.log.Info("storage probe passed; resuming")
				e.setPause(PauseStorageError, false)
			}
		}
		if noProvider && e.pool.Capacity() > 0 {
			e.setPause(PauseNoProvider, false)
		}
	}
}

// checkSpace reads the free space under incomplete/ and staging/, sets
// disk_full below minFreeSpace and lifts it above. It reports whether there
// is room. A failed lookup changes nothing.
func (e *Engine) checkSpace() bool {
	free, err := e.layout.FreeSpace()
	if err != nil {
		e.log.Warn("free space", "err", err)
		return true
	}
	e.mu.Lock()
	e.freeSpace = free
	low := free < minFreeSpace
	was := e.paused[PauseDiskFull]
	e.mu.Unlock()
	if low != was {
		e.log.Warn("free-space guard", "free", free, "min", uint64(minFreeSpace), "paused", low)
	}
	e.setPause(PauseDiskFull, low)
	return !low
}
