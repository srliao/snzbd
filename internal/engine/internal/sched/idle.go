package sched

import (
	"time"

	"github.com/srliao/snzbd/internal/core/article"
	"github.com/srliao/snzbd/internal/metrics"
)

// idleClock measures why the link is not full. It is a measurement only:
// nothing branches on it.
type idleClock struct {
	reason metrics.IdleReason
	since  time.Time
	// capacity is the last Capacity() read and peak the highest seen; a
	// drop with no pre-check running means a provider is backing off.
	capacity, peak int
	// bufferWait and backfill describe the last finished article.
	bufferWait, backfill bool
}

func (c *idleClock) start() { c.since = time.Now() }

func (c *idleClock) note(res article.Result) {
	if len(res.Attempts) == 0 {
		return
	}
	c.bufferWait = res.BufferWait > 0
	c.backfill = len(res.Attempts) > 1
}

// Idle returns why the link is not full right now, and credits the time
// spent in the current reason to metrics.
func (s *Sched) Idle() metrics.IdleReason {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.budgetLocked()
	s.tickLocked()
	s.flushLocked(time.Now())
	return s.idle.reason
}

func (s *Sched) reasonLocked() metrics.IdleReason {
	c := &s.idle
	switch {
	case !s.gate:
		return metrics.IdlePaused
	case s.inflight < max(c.capacity, 1):
		return metrics.IdleNoWork
	case c.capacity < c.peak && s.prechecks == 0:
		return metrics.IdleProviderBackoff
	case c.bufferWait:
		return metrics.IdleBufferWait
	case c.backfill:
		return metrics.IdleBackfill
	}
	return metrics.IdleConnsSaturated
}

// tickLocked credits the old reason when it changes and updates the gauges.
func (s *Sched) tickLocked() {
	if r := s.reasonLocked(); r != s.idle.reason {
		s.flushLocked(time.Now())
		s.idle.reason = r
	}
	s.m.InFlight(s.inflight, s.idle.capacity)
	s.m.ActiveJobs(len(s.active))
}

func (s *Sched) flushLocked(now time.Time) {
	s.m.IdleSeconds(s.idle.reason, now.Sub(s.idle.since))
	s.idle.since = now
}
