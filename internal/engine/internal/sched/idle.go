package sched

import (
	"time"

	"github.com/srliao/snzbd/internal/core/article"
	"github.com/srliao/snzbd/internal/metrics"
)

type idleClock struct {
	reason                       metrics.IdleReason
	since                        time.Time
	capacity, peak               int
	lastBufferWait, lastBackfill bool
}

func (c *idleClock) start() { c.since = time.Now() }

func (c *idleClock) note(res article.Result) {
	if len(res.Attempts) == 0 {
		return
	}
	c.lastBufferWait = res.BufferWait > 0
	c.lastBackfill = len(res.Attempts) > 1
}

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
	case c.lastBufferWait:
		return metrics.IdleBufferWait
	case c.lastBackfill:
		return metrics.IdleBackfill
	}
	return metrics.IdleConnsSaturated
}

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

// ProvidersChanged forgets the highest capacity seen, so a provider set
// with less capacity is not taken for one in backoff.
func (s *Sched) ProvidersChanged() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.idle.peak = 0
	s.changedLocked()
}
