package usenet

import "time"

// Snapshot is the current provider set's live state for diagnostics.
type Snapshot struct {
	Capacity     int
	Buffers      int
	BuffersInUse int
	Providers    []ProviderSnapshot
}

type ProviderSnapshot struct {
	Name        string
	Group       int
	Connections int // configured limit
	// BackoffUntil is zero when the provider is not in backoff.
	BackoffUntil time.Time
	Conns        []ConnSnapshot
	// Served counts articles this provider delivered; Backfilled is the
	// part of Served that an earlier provider had answered 430 for.
	Served, Missing, Backfilled int64
}

type ConnSnapshot struct {
	Lane     string // "fetch" or "stat"
	State    string // "dialing", "idle", "busy" or "retiring"
	InFlight int
}

func (p *Pool) Snapshot() Snapshot {
	capacity := p.Capacity()
	p.mu.Lock()
	defer p.mu.Unlock()
	s := Snapshot{Capacity: capacity, Buffers: p.cur.bufs.Len(), BuffersInUse: p.cur.bufs.InUse()}
	for _, pr := range p.cur.provs {
		ps := ProviderSnapshot{
			Name: pr.name, Group: pr.cfg.Group, Connections: pr.cfg.Connections,
			Served: pr.served.Load(), Missing: pr.missing.Load(), Backfilled: pr.backfilled.Load(),
		}
		if p.inBackoff(pr) {
			ps.BackoffUntil = pr.backoffUntil
		}
		for _, c := range pr.conns {
			st := "idle"
			switch {
			case c.nc == nil:
				st = "dialing"
			case c.retiring:
				st = "retiring"
			case c.inflight > 0:
				st = "busy"
			}
			ps.Conns = append(ps.Conns, ConnSnapshot{Lane: laneNames[c.lane], State: st, InFlight: c.inflight})
		}
		s.Providers = append(s.Providers, ps)
	}
	return s
}
