// Package sched decides which article goes next, for which job, within one
// in-flight budget shared by every active download.
package sched

import (
	"context"
	"io"
	"log/slog"
	"slices"
	"sync"

	"github.com/srliao/snzbd/internal/core/article"
	"github.com/srliao/snzbd/internal/core/job"
	"github.com/srliao/snzbd/internal/core/nzb"
	"github.com/srliao/snzbd/internal/metrics"
)

// Fetcher is the pool seam. *usenet.Pool satisfies it.
type Fetcher interface {
	// Fetch downloads a and writes it through w, and never calls w after it
	// returns. A write error is wrapped with %w.
	Fetch(ctx context.Context, a article.Article, w io.WriterAt) (article.Result, error)
	// Stat returns nil when a provider has a, or article.ErrMissing.
	Stat(ctx context.Context, a article.Article) error
	// Capacity is the in-flight budget: usable connections times pipeline depth.
	Capacity() int
}

// Files are one job's files by NZB file index. *jobdir.Dir satisfies it.
type Files interface {
	// Open returns file i, opening it on first use.
	Open(i int) (interface {
		io.ReaderAt
		io.WriterAt
	}, error)
	// Done fsyncs and closes file i and returns both errors.
	Done(i int) error
}

// Work is what one download needs.
type Work struct {
	ID    job.ID
	NZB   nzb.NZB
	Files Files
	// Progress is the saved state to resume from; zero for a new job.
	Progress Progress
	Log      *slog.Logger
}

// Progress is a job's durable download state.
type Progress struct {
	// Done holds a bitmap per NZB file index: bit k (byte k/8, bit k%8) is set
	// once segment k is written. Files with nothing written are absent.
	Done map[int][]byte
	// Damaged means par2 must verify: an article was missing, failed its CRC
	// or came without one.
	Damaged bool
}

func (p Progress) clone() Progress {
	done := make(map[int][]byte, len(p.Done))
	for i, b := range p.Done {
		done[i] = slices.Clone(b)
	}
	return Progress{Done: done, Damaged: p.Damaged}
}

// Outcome is how a download ended. Reason set: the job failed. Interrupted
// set: the job goes back to queued with its bitmap. Neither: downloaded.
type Outcome struct {
	Progress Progress
	Reason   job.Reason
	// Interrupted is the storage error, article.ErrNoProvider,
	// article.ErrClosed or context cause that stopped the download.
	Interrupted       error
	MissingByProvider map[string]int
	// Par2 sums the blocks needed and available over the damaged par2 sets.
	Par2 *job.Par2Blocks
}

// Sched holds the in-flight budget for every active download.
type Sched struct {
	f Fetcher
	m *metrics.Set

	mu        sync.Mutex
	gate      bool
	reserved  bool // WaitForWork returned and no Download has started since
	inflight  int
	active    []*run // admission order: oldest first
	admit     chan struct{}
	prechecks int
	idle      idleClock
}

// New returns a Sched with its gate open.
func New(f Fetcher, m *metrics.Set) *Sched {
	s := &Sched{f: f, m: m, gate: true}
	s.idle.start()
	return s
}

// SetGate opens or closes admissions and grants. Articles in flight finish
// and count either way.
func (s *Sched) SetGate(open bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.gate = open
	if !open {
		s.reserved = false
	}
	s.changedLocked()
}

// Progress returns a copy of an active job's progress.
func (s *Sched) Progress(id job.ID) (Progress, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, r := range s.active {
		if r.w.ID == id {
			return r.progress.clone(), true
		}
	}
	return Progress{}, false
}

// changedLocked grants what the budget allows, wakes WaitForWork and
// updates the idle reason and gauges.
func (s *Sched) changedLocked() {
	s.dispatchLocked()
	if s.admit != nil && s.admittableLocked() {
		close(s.admit)
		s.admit = nil
	}
	s.tickLocked()
}
