package sched

func (s *Sched) budgetLocked() int {
	c := s.f.Capacity()
	s.idle.capacity = c
	s.idle.peak = max(s.idle.peak, c)
	return max(c, 1)
}

func (s *Sched) dispatchLocked() {
	if !s.gate {
		return
	}
	for s.inflight < s.budgetLocked() {
		r := s.nextLocked()
		if r == nil {
			return
		}
		a := r.queue[0]
		r.queue = r.queue[1:]
		r.state[a.file][a.seg] = segInFlight
		r.open[a.file] = true
		s.inflight++
		r.inflight++
		r.wg.Add(1)
		go s.fetch(r, a)
	}
}

func (s *Sched) nextLocked() *run {
	for _, r := range s.active {
		if len(r.queue) > 0 && r.stop == nil {
			return r
		}
	}
	return nil
}
