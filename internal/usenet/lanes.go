package usenet

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/srliao/snzbd/internal/core/article"
	"github.com/srliao/snzbd/internal/metrics"
	"github.com/srliao/snzbd/internal/usenet/internal/nntp"
)

// lane splits a provider's connections: the fetch lane carries BODY, the
// STAT lane carries pre-check STATs so they never queue behind bodies.
type lane uint8

const (
	laneFetch lane = iota
	laneStat
)

var laneNames = [...]string{"fetch", "stat"}

type conn struct {
	lane      lane
	nc        *nntp.Conn // nil while dialing
	inflight  int
	retiring  bool // takes no new requests; moves to the STAT lane when idle
	idleSince time.Time
}

// reserve is how many of pr's connections the STAT lane holds: none unless a
// Stat runs, and never the last one.
func (p *Pool) reserve(pr *provider) int {
	if pr.stats == 0 {
		return 0
	}
	return min(p.o.statConns, pr.cfg.Connections-1)
}

// laneFor is the lane a request of lane l uses on pr. With no room for a
// STAT lane, STAT shares the fetch lane.
func (p *Pool) laneFor(pr *provider, l lane) lane {
	if l == laneStat && p.reserve(pr) == 0 {
		return laneFetch
	}
	return l
}

// count is pr's connections on lane l, dialing included, retiring not.
func (pr *provider) count(l lane) int {
	n := 0
	for _, c := range pr.conns {
		if c.lane == l && !c.retiring {
			n++
		}
	}
	return n
}

// open is pr's dialed connections on lane l that take requests.
func (pr *provider) open(l lane) int {
	n := 0
	for _, c := range pr.conns {
		if c.lane == l && !c.retiring && c.nc != nil {
			n++
		}
	}
	return n
}

func (pr *provider) dialing(l lane) int {
	n := 0
	for _, c := range pr.conns {
		if c.lane == l && c.nc == nil {
			n++
		}
	}
	return n
}

// usable reports whether pr can take a request on lane l now or after a dial.
// A provider in backoff starts no dials but keeps serving on its connections,
// including ones whose dial started before the backoff.
func (p *Pool) usable(pr *provider, l lane) bool {
	return !p.inBackoff(pr) || pr.count(p.laneFor(pr, l)) > 0
}

func (p *Pool) canDial(pr *provider, l lane) bool {
	if p.dialHeld(pr) || len(pr.conns) >= pr.cfg.Connections {
		return false
	}
	if l == laneStat {
		return pr.count(laneStat) < p.reserve(pr)
	}
	return pr.count(laneFetch) < pr.cfg.Connections-p.reserve(pr)
}

// free returns pr's least-loaded open connection on lane l with a free
// pipeline slot.
func (pr *provider) free(l lane) *conn {
	var best *conn
	for _, c := range pr.conns {
		if c.lane != l || c.retiring || c.nc == nil || c.inflight >= pr.depth || c.nc.Err() != nil {
			continue
		}
		if best == nil || c.inflight < best.inflight {
			best = c
		}
	}
	return best
}

// acquire takes a pipeline slot for lane l on a provider that next names
// from tried, dialing on demand, and waits while every slot is taken.
func (p *Pool) acquire(ctx context.Context, g *gen, l lane, tried []outcome) (*provider, *conn, error) {
	kind := slotKind(tried)
	p.mu.Lock()
	defer p.mu.Unlock()
	type wait struct {
		pr *provider
		l  lane
	}
	var waits []wait
	for {
		if g.retired {
			return nil, nil, errRetired
		}
		cands, err := p.next(g, tried, l)
		if err != nil {
			return nil, nil, err
		}
		for _, pr := range cands {
			ln := p.laneFor(pr, l)
			if ln == laneStat {
				p.retireLocked(pr)
			}
			if c := pr.free(ln); c != nil {
				c.inflight++
				pr.slots[kind]++
				return pr, c, nil
			}
		}
		waits = waits[:0]
		for _, pr := range cands {
			ln := p.laneFor(pr, l)
			pr.waiting[ln]++
			waits = append(waits, wait{pr, ln})
			if pr.waiting[ln] > pr.dialing(ln)*pr.depth && p.canDial(pr, ln) {
				p.dialLocked(g, pr, ln)
			}
		}
		ch := p.changed
		p.mu.Unlock()
		select {
		case <-ch:
		case <-ctx.Done():
		}
		p.mu.Lock()
		for _, w := range waits {
			w.pr.waiting[w.l]--
		}
		if err := ctx.Err(); err != nil {
			return nil, nil, err
		}
	}
}

// retireLocked makes room for the STAT lane: fetch connections over the
// fetch share move to the STAT lane, at once if idle, else once idle.
func (p *Pool) retireLocked(pr *provider) {
	for pr.count(laneFetch) > pr.cfg.Connections-p.reserve(pr) {
		var pick *conn
		for _, c := range pr.conns {
			if c.lane == laneFetch && !c.retiring && (pick == nil || c.inflight < pick.inflight) {
				pick = c
			}
		}
		if pick.inflight == 0 {
			pick.lane = laneStat
		} else {
			pick.retiring = true
		}
	}
}

// release returns c's slot, taken for tried, after a request that ended
// with kind and err. It reports whether g is retired, and then changes
// nothing.
func (p *Pool) release(g *gen, pr *provider, c *conn, tried []outcome, kind article.Kind, err error) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if g.retired {
		return true
	}
	c.inflight--
	pr.slots[slotKind(tried)]--
	if kind == article.KindAuth || errors.Is(err, nntp.ErrUnavailable) {
		p.backoffLocked(pr, err)
	}
	switch {
	case kind == article.KindTimeout || c.nc.Err() != nil:
		p.dropLocked(pr, c)
	case c.inflight == 0:
		// Move the socket, don't close it: a provider can still count a
		// closed socket and answer the redial with 502.
		if c.retiring {
			c.retiring = false
			if pr.count(laneStat) < p.reserve(pr) {
				c.lane = laneStat
			}
		}
		c.idleSince = p.o.now()
	}
	p.broadcastLocked()
	return false
}

// dropLocked forgets c and closes it. Requests still on it fail with
// nntp.ErrClosed.
func (p *Pool) dropLocked(pr *provider, c *conn) {
	if i := slices.Index(pr.conns, c); i >= 0 {
		pr.conns = slices.Delete(pr.conns, i, i+1)
	}
	if c.nc != nil {
		_ = c.nc.Close()
		pr.closedAt = p.o.now()
	}
}

// dialLocked adds a dialing connection to pr and dials it in the background
// once g is ready.
func (p *Pool) dialLocked(g *gen, pr *provider, l lane) {
	c := &conn{lane: l}
	pr.conns = append(pr.conns, c)
	opts := []nntp.Option{nntp.WithDepth(pr.depth), nntp.WithGrow(maxOversize)}
	if pr.cfg.User != "" {
		opts = append(opts, nntp.WithAuth(pr.cfg.User, string(pr.cfg.Password)))
	}
	if p.o.roots != nil {
		opts = append(opts, nntp.WithRootCAs(p.o.roots))
	}
	g.wg.Go(func() {
		select {
		case <-g.ready:
		case <-g.ctx.Done():
		}
		ctx, cancel := context.WithTimeout(g.ctx, p.o.timeout)
		nc, err := nntp.Dial(ctx, pr.addr, g.bufs, opts...)
		cancel()
		p.mu.Lock()
		defer p.mu.Unlock()
		defer p.broadcastLocked()
		switch {
		case g.retired:
			if nc != nil {
				_ = nc.Close()
			}
		case err != nil:
			p.dropLocked(pr, c)
			r := metrics.DialError
			if errors.Is(err, nntp.ErrAuth) {
				r = metrics.DialAuthError
			}
			p.m.Dial(pr.name, r)
			if errors.Is(err, nntp.ErrUnavailable) && p.connectedLocked(pr) {
				p.retryLocked(pr)
			} else {
				p.backoffLocked(pr, err)
			}
		default:
			c.nc, c.idleSince = nc, p.o.now()
			pr.retryDelay = 0
			p.m.Dial(pr.name, metrics.DialOK)
		}
	})
}
