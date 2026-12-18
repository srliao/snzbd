package sched

import "context"

// WaitForWork blocks until the gate is open, the budget has an idle slot and
// no active job has an unsent article. Then the caller may admit one job.
//
// A nil return reserves that admission: WaitForWork does not return again
// until a Download starts or the gate closes. So a job whose Download
// goroutine is slow to start is never overtaken by the next one. A caller
// that admits nothing after a nil return must close the gate.
func (s *Sched) WaitForWork(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for !s.admittableLocked() {
		if s.admit == nil {
			s.admit = make(chan struct{})
		}
		wake := s.admit
		s.mu.Unlock()
		select {
		case <-wake:
		case <-ctx.Done():
			s.mu.Lock()
			return ctx.Err()
		}
		s.mu.Lock()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	s.reserved = true
	return nil
}

// admittableLocked counts a stopping job's unsent articles too, so a job
// interrupted by storage or provider trouble blocks admission while it drains.
func (s *Sched) admittableLocked() bool {
	if !s.gate || s.reserved || s.inflight >= s.budgetLocked() {
		return false
	}
	for _, r := range s.active {
		if len(r.queue) > 0 {
			return false
		}
	}
	return true
}
