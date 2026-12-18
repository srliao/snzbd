package usenet

// Capacity is the in-flight budget: usable connections times pipeline depth,
// summed over providers. A provider that may not dial counts only the
// connections it still has open, and the STAT lane's share is taken out
// while it runs.
func (p *Pool) Capacity() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return 0
	}
	n := 0
	for _, pr := range p.cur.provs {
		conns := pr.cfg.Connections - p.reserve(pr)
		if p.dialHeld(pr) {
			conns = pr.open(laneFetch)
		}
		n += conns * pr.depth
	}
	return n
}
