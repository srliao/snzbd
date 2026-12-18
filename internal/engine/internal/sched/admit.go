package sched

import "context"

// WaitForWork blocks until the gate is open, the budget has an idle slot and
// no active job has an unsent article. Then the caller may admit one job.
func (s *Sched) WaitForWork(ctx context.Context) error {
	s.mu.Lock()
	for !s.admittableLocked() {
		if s.admit == nil {
			s.admit = make(chan struct{})
		}
		wake := s.admit
		s.mu.Unlock()
		select {
		case <-wake:
		case <-ctx.Done():
			return ctx.Err()
		}
		s.mu.Lock()
	}
	s.mu.Unlock()
	return ctx.Err()
}

// admittableLocked counts a stopping job's unsent articles too, so a job
// interrupted by storage or provider trouble blocks admission while it drains.
func (s *Sched) admittableLocked() bool {
	if !s.gate || s.inflight >= s.budgetLocked() {
		return false
	}
	for _, r := range s.active {
		if len(r.queue) > 0 {
			return false
		}
	}
	return true
}
