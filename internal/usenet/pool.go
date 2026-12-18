// Package usenet moves article bytes from provider sockets to file offsets
// with flat memory. It dials connections on demand per priority group,
// backfills missing articles from later groups, backs off refusing
// providers, lends a STAT lane to pre-check, and owns the decode buffers.
package usenet

import (
	"cmp"
	"context"
	"crypto/x509"
	"log/slog"
	"net"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/srliao/snzbd/internal/core/settings"
	"github.com/srliao/snzbd/internal/metrics"
	"github.com/srliao/snzbd/internal/usenet/internal/nntp"
)

const (
	defaultStatConns = 3
	defaultTimeout   = time.Minute
	defaultIdle      = 30 * time.Second
	// backoffFor is how long a provider that refused a connection (auth,
	// 502, unreachable) gets no new connections.
	backoffFor = 2 * time.Minute
	// A 502 on a dial while the pool holds a socket to the provider, or
	// closed one within retryMax, is the provider still counting that socket
	// against the limit: the provider is up. Only that dial waits, from
	// retryFirst doubling to retryMax.
	retryFirst = time.Second
	retryMax   = 30 * time.Second
	tickEvery  = time.Second
)

type options struct {
	statConns int
	timeout   time.Duration
	idle      time.Duration
	now       func() time.Time
	roots     *x509.CertPool
}

type Option func(*options)

// WithStatConns sets how many of each provider's connections the STAT lane
// may hold while a pre-check runs. The default is 3.
func WithStatConns(n int) Option { return func(o *options) { o.statConns = max(n, 0) } }

// WithTimeout bounds each dial and each request. A request that times out
// is never reported missing. The default is one minute.
func WithTimeout(d time.Duration) Option { return func(o *options) { o.timeout = d } }

// WithIdleTimeout sets how long a connection may sit idle before it is
// closed. The default is 30 seconds.
func WithIdleTimeout(d time.Duration) Option { return func(o *options) { o.idle = d } }

// WithClock replaces time.Now for backoff and idle times.
func WithClock(now func() time.Time) Option { return func(o *options) { o.now = now } }

// WithRootCAs replaces the system roots, for a self-signed test server.
func WithRootCAs(p *x509.CertPool) Option { return func(o *options) { o.roots = p } }

type provider struct {
	cfg   settings.Provider
	idx   int
	name  string
	addr  string
	depth int

	// Guarded by Pool.mu.
	conns        []*conn
	backoffUntil time.Time
	retryAt      time.Time // no dial before this, after a 502 while connected
	retryDelay   time.Duration
	closedAt     time.Time // when the pool last closed a socket to pr
	stats        int       // Stat calls in progress
	waiting      [2]int    // callers waiting for a slot, per lane
	slots        [2]int    // slots held, first try and backfill
	served       atomic.Int64
	missing      atomic.Int64
	backfilled   atomic.Int64
}

// gen is one provider set with its connections, backoffs, counts and
// decode buffers. Its provider list never changes: SetProviders builds a new
// gen and retires the old one, and every request runs on one gen.
type gen struct {
	provs []*provider // stable-sorted by group
	bufs  *nntp.BufferPool

	// ctx bounds dials; it ends when the gen is retired.
	ctx  context.Context
	stop context.CancelFunc
	wg   sync.WaitGroup // dials
	// ready is closed once the previous gen's sockets are closed; dials wait
	// for it so the provider sees the old sockets go first.
	ready chan struct{}

	retired bool // guarded by Pool.mu
}

// Pool is the hot path from provider sockets to file offsets. It has no job
// knowledge: callers pass an article and where to write it.
type Pool struct {
	o   options
	m   *metrics.Set
	log *slog.Logger

	// swap orders SetProviders and shutdown; taken before mu.
	swap sync.Mutex

	mu      sync.Mutex
	cur     *gen
	changed chan struct{} // closed and replaced on every state change
	closed  bool
}

// New builds a pool with no providers; SetProviders gives it some.
func New(m *metrics.Set, log *slog.Logger, opts ...Option) *Pool {
	o := options{statConns: defaultStatConns, timeout: defaultTimeout, idle: defaultIdle, now: time.Now}
	for _, f := range opts {
		f(&o)
	}
	p := &Pool{o: o, m: m, log: log, changed: make(chan struct{})}
	p.cur = newGen(nil)
	close(p.cur.ready)
	return p
}

func newGen(providers []settings.Provider) *gen {
	ctx, stop := context.WithCancel(context.Background())
	g := &gen{ctx: ctx, stop: stop, ready: make(chan struct{})}
	conns := 0
	for _, cfg := range providers {
		addr := net.JoinHostPort(cfg.Host, strconv.Itoa(cfg.Port))
		g.provs = append(g.provs, &provider{cfg: cfg, name: addr, addr: addr, depth: max(cfg.PipelineDepth, 1)})
		conns += cfg.Connections
	}
	slices.SortStableFunc(g.provs, func(a, b *provider) int { return cmp.Compare(a.cfg.Group, b.cfg.Group) })
	for i, pr := range g.provs {
		pr.idx = i
	}
	g.bufs = nntp.NewBufferPool(conns+bufMargin, bufSize)
	return g
}

// SetProviders replaces the provider set. Every provider starts over, with
// no connections, backoff or counts, changed or not. Requests in flight are
// cut off and retried on the new set. It dials nothing; after Run has
// returned it does nothing.
func (p *Pool) SetProviders(providers []settings.Provider) {
	p.swap.Lock()
	defer p.swap.Unlock()
	g := newGen(providers)
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		g.stop()
		return
	}
	old := p.cur
	p.inheritLocked(g, old)
	open := p.endLocked(old)
	p.cur = g
	p.broadcastLocked()
	p.mu.Unlock()
	shut(old, open)
	p.forget(old, g)
	close(g.ready)
	p.report()
}

// inheritLocked marks g's providers as connected where old held or recently
// closed a socket to the same address, so a 502 from a provider still
// counting the old sockets is retried, not backed off.
func (p *Pool) inheritLocked(g, old *gen) {
	now := p.o.now()
	for _, pr := range g.provs {
		for _, o := range old.provs {
			switch {
			case o.addr != pr.addr:
			case len(o.conns) > 0:
				pr.closedAt = now
			case o.closedAt.After(pr.closedAt):
				pr.closedAt = o.closedAt
			}
		}
	}
}

// forget drops the metric series of old's providers that g lacks and ends
// the backoff gauge of the rest.
func (p *Pool) forget(old, g *gen) {
	for _, o := range old.provs {
		if slices.ContainsFunc(g.provs, func(pr *provider) bool { return pr.name == o.name }) {
			p.m.Backoff(o.name, false)
		} else {
			p.m.ForgetProvider(o.name)
		}
	}
}

// endLocked marks g retired, stops its dials and hands back its open
// sockets for shut to close.
func (p *Pool) endLocked(g *gen) []*nntp.Conn {
	g.retired = true
	g.stop()
	var open []*nntp.Conn
	for _, pr := range g.provs {
		for _, c := range pr.conns {
			if c.nc != nil {
				open = append(open, c.nc)
			}
		}
		pr.conns = nil
	}
	return open
}

// shut closes a retired gen's sockets and waits for its dials, which close
// whatever they still connect.
func shut(g *gen, open []*nntp.Conn) {
	for _, nc := range open {
		_ = nc.Close()
	}
	g.wg.Wait()
}

// Run closes idle connections, ends backoffs and reports metrics until ctx
// ends. Then it closes every connection and returns; from then on Fetch and
// Stat return article.ErrClosed at once.
func (p *Pool) Run(ctx context.Context) error {
	t := time.NewTicker(tickEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			p.close()
			return nil
		case <-t.C:
			p.tidy()
		}
	}
}

func (p *Pool) close() {
	p.swap.Lock()
	defer p.swap.Unlock()
	p.mu.Lock()
	p.closed = true
	g := p.cur
	open := p.endLocked(g)
	p.broadcastLocked()
	p.mu.Unlock()
	shut(g, open)
	p.report()
}

// tidy closes connections idle past the timeout or broken while idle, and
// ends expired backoffs.
func (p *Pool) tidy() {
	p.mu.Lock()
	defer p.mu.Unlock()
	now := p.o.now()
	changed := false
	for _, pr := range p.cur.provs {
		if !pr.backoffUntil.IsZero() && !now.Before(pr.backoffUntil) {
			pr.backoffUntil = time.Time{}
			p.m.Backoff(pr.name, false)
			changed = true
		}
		if !pr.retryAt.IsZero() && !now.Before(pr.retryAt) {
			pr.retryAt = time.Time{}
			changed = true
		}
		for _, c := range slices.Clone(pr.conns) {
			if c.nc != nil && c.inflight == 0 && (c.nc.Err() != nil || now.Sub(c.idleSince) >= p.o.idle) {
				p.dropLocked(pr, c)
				changed = true
			}
		}
	}
	if changed {
		p.broadcastLocked()
	}
	p.reportLocked()
}

func (p *Pool) report() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.reportLocked()
}

func (p *Pool) reportLocked() {
	for _, pr := range p.cur.provs {
		open, busy := 0, 0
		for _, c := range pr.conns {
			if c.nc != nil {
				open++
			}
			if c.inflight > 0 {
				busy++
			}
		}
		p.m.ConnState(pr.name, pr.cfg.Connections, open, busy)
		p.m.ProviderSlots(pr.name, pr.slots[0], pr.slots[1])
	}
	p.m.BufferPool(p.cur.bufs.InUse(), p.cur.bufs.Len())
}

func (p *Pool) broadcastLocked() {
	close(p.changed)
	p.changed = make(chan struct{})
}

func (p *Pool) inBackoff(pr *provider) bool { return p.o.now().Before(pr.backoffUntil) }

// dialHeld reports whether pr may start no dial now, so only its open
// connections count.
func (p *Pool) dialHeld(pr *provider) bool { return p.inBackoff(pr) || p.o.now().Before(pr.retryAt) }

// connectedLocked reports whether the pool holds a socket to pr or closed one
// within retryMax.
func (p *Pool) connectedLocked(pr *provider) bool {
	for _, c := range pr.conns {
		if c.nc != nil {
			return true
		}
	}
	return p.o.now().Sub(pr.closedAt) < retryMax
}

func (p *Pool) retryLocked(pr *provider) {
	if p.o.now().Before(pr.retryAt) {
		return
	}
	pr.retryDelay = min(max(2*pr.retryDelay, retryFirst), retryMax)
	pr.retryAt = p.o.now().Add(pr.retryDelay)
}

func (p *Pool) backoffLocked(pr *provider, cause error) {
	if !p.inBackoff(pr) {
		p.m.Backoff(pr.name, true)
		p.log.Warn("provider backoff", "provider", pr.cfg, "for", backoffFor, "err", cause)
	}
	pr.backoffUntil = p.o.now().Add(backoffFor)
}
