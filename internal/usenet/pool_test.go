package usenet

import (
	"bytes"
	"context"
	"crypto/x509"
	"errors"
	"log/slog"
	"math/rand"
	"net"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"go.uber.org/goleak"

	"github.com/srliao/snzbd/internal/core/article"
	"github.com/srliao/snzbd/internal/core/settings"
	"github.com/srliao/snzbd/internal/metrics"
	"github.com/srliao/snzbd/internal/usenet/nntptest"
)

func TestMain(m *testing.M) { goleak.VerifyTestMain(m) }

const partSize = 64 << 10

func server(t testing.TB, opts ...nntptest.Option) *nntptest.Server {
	t.Helper()
	s, err := nntptest.New(opts...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func prov(s *nntptest.Server, conns, group int) settings.Provider {
	host, port, _ := net.SplitHostPort(s.Addr())
	n, _ := strconv.Atoi(port)
	return settings.Provider{Host: host, Port: n, Connections: conns, Group: group, PipelineDepth: 2}
}

type rig struct {
	*Pool
	reg *prometheus.Registry
	now atomic.Pointer[time.Time]
}

// start runs a pool over provs, trusting every server, until the test ends.
func start(t testing.TB, servers []*nntptest.Server, provs []settings.Provider, opts ...Option) *rig {
	t.Helper()
	roots := x509.NewCertPool()
	for _, s := range servers {
		roots.AppendCertsFromPEM(s.CertPEM())
	}
	r := &rig{reg: prometheus.NewRegistry()}
	now := time.Unix(1_800_000_000, 0)
	r.now.Store(&now)
	opts = append([]Option{WithRootCAs(roots), WithClock(func() time.Time { return *r.now.Load() })}, opts...)
	r.Pool = New(provs, metrics.New(r.reg), slog.New(slog.DiscardHandler), opts...)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = r.Run(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
	return r
}

func (r *rig) advance(d time.Duration) {
	now := r.now.Load().Add(d)
	r.now.Store(&now)
}

func (r *rig) metric(t *testing.T, name string) float64 {
	t.Helper()
	mfs, err := r.reg.Gather()
	if err != nil {
		t.Fatal(err)
	}
	for _, mf := range mfs {
		if mf.GetName() == name {
			return mf.GetMetric()[0].GetCounter().GetValue()
		}
	}
	t.Fatalf("no metric %s", name)
	return 0
}

// dialed waits for dials in progress to end and returns the conns.
func (r *rig) dialed(t *testing.T) []ConnSnapshot {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		conns := r.Snapshot().Providers[0].Conns
		if !slices.ContainsFunc(conns, func(c ConnSnapshot) bool { return c.State == "dialing" }) {
			return conns
		}
		if time.Now().After(deadline) {
			t.Fatalf("dials still running: %+v", conns)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

type memFile struct {
	mu   sync.Mutex
	data []byte
}

func (f *memFile) WriteAt(p []byte, off int64) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if off > 1<<30 {
		return 0, errors.New("memFile: offset past 1 GiB")
	}
	if end := int(off) + len(p); end > len(f.data) {
		f.data = append(f.data, make([]byte, end-len(f.data))...)
	}
	return copy(f.data[off:], p), nil
}

func random(seed int64, n int) []byte {
	d := make([]byte, n)
	rand.New(rand.NewSource(seed)).Read(d)
	return d
}

func art(id string) article.Article { return article.Article{MessageID: id} }

func kinds(res article.Result) []article.Kind {
	var ks []article.Kind
	for _, a := range res.Attempts {
		ks = append(ks, a.Kind)
	}
	return ks
}

func sameKinds(got []article.Kind, want ...article.Kind) bool {
	if len(got) != len(want) {
		return false
	}
	for i := range got {
		if got[i] != want[i] {
			return false
		}
	}
	return true
}

func TestBackfillOn430(t *testing.T) {
	a, b := server(t), server(t)
	data := random(1, 20*partSize+123)
	segs := a.AddFile("f.bin", data, partSize)
	b.AddFile("f.bin", data, partSize)
	gone := map[string]bool{segs[3].MsgID: true, segs[11].MsgID: true}
	for id := range gone {
		a.Remove(id)
	}
	p := start(t, []*nntptest.Server{a, b}, []settings.Provider{prov(b, 2, 1), prov(a, 3, 0)})
	var f memFile
	var wg sync.WaitGroup
	for _, sg := range segs {
		wg.Go(func() {
			res, err := p.Fetch(context.Background(), art(sg.MsgID), &f)
			if err != nil {
				t.Errorf("%s: %v", sg.MsgID, err)
				return
			}
			want := []article.Kind{article.KindServed}
			if gone[sg.MsgID] {
				want = []article.Kind{article.KindMissing, article.KindServed}
			}
			if !sameKinds(kinds(res), want...) || res.Attempts[0].Provider != a.Addr() {
				t.Errorf("%s: attempts %+v", sg.MsgID, res.Attempts)
			}
			if !res.CRCOK || res.FileSize != int64(len(data)) || res.Bytes != res.Part.Len() {
				t.Errorf("%s: result %+v", sg.MsgID, res)
			}
		})
	}
	wg.Wait()
	if !bytes.Equal(f.data, data) {
		t.Fatal("reassembled file differs")
	}
	snap := p.Snapshot()
	pa, pb := snap.Providers[0], snap.Providers[1]
	if pa.Group != 0 || pa.Missing != 2 || pa.Served != int64(len(segs)-2) || pb.Backfilled != 2 || pb.Served != 2 {
		t.Fatalf("snapshot %+v", snap.Providers)
	}
}

func TestMissingOnlyAfterEveryProvider(t *testing.T) {
	a, b, c := server(t), server(t), server(t)
	b.Add("only-c", nntptest.EncodeBody(nntptest.Part{Name: "x", FileSize: 3, Data: []byte("abc")}))
	c.Add("only-c", nntptest.EncodeBody(nntptest.Part{Name: "x", FileSize: 3, Data: []byte("abc")}))
	b.Remove("only-c")
	p := start(t, []*nntptest.Server{a, b, c}, []settings.Provider{prov(a, 1, 0), prov(b, 1, 0), prov(c, 1, 5)})

	res, err := p.Fetch(context.Background(), art("nowhere"), &memFile{})
	if !errors.Is(err, article.ErrMissing) || !sameKinds(kinds(res), article.KindMissing, article.KindMissing, article.KindMissing) {
		t.Fatalf("nowhere: %v %+v", err, res.Attempts)
	}
	if err := p.Stat(context.Background(), art("nowhere")); !errors.Is(err, article.ErrMissing) {
		t.Fatalf("stat nowhere: %v", err)
	}
	res, err = p.Fetch(context.Background(), art("only-c"), &memFile{})
	if err != nil || !sameKinds(kinds(res), article.KindMissing, article.KindMissing, article.KindServed) {
		t.Fatalf("only-c: %v %+v", err, res.Attempts)
	}
	if err := p.Stat(context.Background(), art("only-c")); err != nil {
		t.Fatalf("stat only-c: %v", err)
	}
}

func TestTimeoutNeverMissing(t *testing.T) {
	a, b := server(t), server(t)
	body := nntptest.EncodeBody(nntptest.Part{Name: "x", FileSize: 3, Data: []byte("abc")})
	b.Add("slow", body)
	b.SetFault("slow", nntptest.Fault{Delay: 5 * time.Second})
	p := start(t, []*nntptest.Server{a, b}, []settings.Provider{prov(a, 1, 0), prov(b, 1, 1)}, WithTimeout(300*time.Millisecond))

	res, err := p.Fetch(context.Background(), art("slow"), &memFile{})
	if err == nil || errors.Is(err, article.ErrMissing) || errors.Is(err, article.ErrNoProvider) {
		t.Fatalf("got %v", err)
	}
	if !sameKinds(kinds(res), article.KindMissing, article.KindTimeout) {
		t.Fatalf("attempts %+v", res.Attempts)
	}
	b.SetFault("slow", nntptest.Fault{})
	if _, err := p.Fetch(context.Background(), art("slow"), &memFile{}); err != nil {
		t.Fatalf("after the stall: %v", err)
	}
}

func TestNoProviderUnderAuthFailure(t *testing.T) {
	s := server(t, nntptest.WithAuth("u", "right"))
	s.Add("x", nntptest.EncodeBody(nntptest.Part{Name: "x", FileSize: 3, Data: []byte("abc")}))
	pv := prov(s, 2, 0)
	pv.User, pv.Password = "u", "wrong"
	p := start(t, []*nntptest.Server{s}, []settings.Provider{pv})

	if _, err := p.Fetch(context.Background(), art("x"), &memFile{}); !errors.Is(err, article.ErrNoProvider) {
		t.Fatalf("fetch: %v", err)
	}
	if err := p.Stat(context.Background(), art("x")); !errors.Is(err, article.ErrNoProvider) {
		t.Fatalf("stat: %v", err)
	}
	if snap := p.Snapshot(); snap.Providers[0].BackoffUntil.IsZero() {
		t.Fatal("provider not in backoff")
	}
}

func TestCapacityDropsDuringBackoff(t *testing.T) {
	good, bad := server(t), server(t, nntptest.WithAuth("u", "right"))
	good.Add("x", nntptest.EncodeBody(nntptest.Part{Name: "x", FileSize: 3, Data: []byte("abc")}))
	pb := prov(bad, 3, 1)
	pb.User, pb.Password = "u", "wrong"
	p := start(t, []*nntptest.Server{good, bad}, []settings.Provider{prov(good, 2, 0), pb})
	if got := p.Capacity(); got != (2+3)*2 {
		t.Fatalf("capacity %d, want 10", got)
	}
	// good says 430, so the article goes to bad, whose dial fails auth.
	if _, err := p.Fetch(context.Background(), art("nowhere"), &memFile{}); !errors.Is(err, article.ErrNoProvider) {
		t.Fatalf("fetch: %v", err)
	}
	if got := p.Capacity(); got != 2*2 {
		t.Fatalf("capacity during backoff %d, want 4", got)
	}
	p.advance(backoffFor - time.Second)
	if got := p.Capacity(); got != 2*2 {
		t.Fatalf("capacity just before the backoff ends %d, want 4", got)
	}
	p.advance(time.Second)
	if got := p.Capacity(); got != 10 {
		t.Fatalf("capacity after backoff %d, want 10", got)
	}
}

func TestUnavailableKeepsOpenConns(t *testing.T) {
	s := server(t, nntptest.WithMaxConns(1))
	data := random(2, 8*partSize)
	segs := s.AddFile("f.bin", data, partSize)
	p := start(t, []*nntptest.Server{s}, []settings.Provider{prov(s, 4, 0)})
	var f memFile
	var wg sync.WaitGroup
	for _, sg := range segs {
		wg.Go(func() {
			if _, err := p.Fetch(context.Background(), art(sg.MsgID), &f); err != nil {
				t.Errorf("%s: %v", sg.MsgID, err)
			}
		})
	}
	wg.Wait()
	if !bytes.Equal(f.data, data) {
		t.Fatal("reassembled file differs")
	}
	if got := p.Capacity(); got != 1*2 {
		t.Fatalf("capacity after 502 %d, want the one open conn", got)
	}
}

func TestFetchAfterRunReturns(t *testing.T) {
	s := server(t)
	s.Add("x", nntptest.EncodeBody(nntptest.Part{Name: "x", FileSize: 3, Data: []byte("abc")}))
	roots := x509.NewCertPool()
	roots.AppendCertsFromPEM(s.CertPEM())
	p := New([]settings.Provider{prov(s, 2, 0)}, metrics.New(prometheus.NewRegistry()), slog.New(slog.DiscardHandler), WithRootCAs(roots))
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error)
	go func() { done <- p.Run(ctx) }()
	if _, err := p.Fetch(context.Background(), art("x"), &memFile{}); err != nil {
		t.Fatal(err)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("Run: %v", err)
	}
	t0 := time.Now()
	if _, err := p.Fetch(context.Background(), art("x"), &memFile{}); !errors.Is(err, article.ErrClosed) {
		t.Fatalf("fetch: %v", err)
	}
	if err := p.Stat(context.Background(), art("x")); !errors.Is(err, article.ErrClosed) {
		t.Fatalf("stat: %v", err)
	}
	if d := time.Since(t0); d > 100*time.Millisecond || p.Capacity() != 0 {
		t.Fatalf("took %v, capacity %d", d, p.Capacity())
	}
}

// guard fails the test if WriteAt runs after the Fetch that owns it returned.
type guard struct {
	t    *testing.T
	done atomic.Bool
}

func (g *guard) WriteAt(p []byte, off int64) (int, error) {
	time.Sleep(time.Duration(rand.Intn(200)) * time.Microsecond)
	if g.done.Load() {
		g.t.Error("WriteAt after Fetch returned")
	}
	return len(p), nil
}

// TestWriterNeverCalledAfterReturn cancels fetches and stops the pool at
// random points while articles are in flight.
func TestWriterNeverCalledAfterReturn(t *testing.T) {
	s := server(t, nntptest.WithWriteChunk(4096, 7))
	segs := s.AddFile("f.bin", random(3, 16*partSize), partSize)
	for i, sg := range segs {
		if i%3 == 0 {
			s.SetFault(sg.MsgID, nntptest.Fault{Delay: time.Duration(i) * time.Millisecond})
		}
	}
	roots := x509.NewCertPool()
	roots.AppendCertsFromPEM(s.CertPEM())
	for round := range 5 {
		p := New([]settings.Provider{prov(s, 3, 0)}, metrics.New(prometheus.NewRegistry()), slog.New(slog.DiscardHandler), WithRootCAs(roots))
		pctx, stop := context.WithCancel(context.Background())
		ran := make(chan struct{})
		go func() { _ = p.Run(pctx); close(ran) }()
		var wg sync.WaitGroup
		for i, sg := range segs {
			wg.Go(func() {
				ctx, cancel := context.WithTimeout(context.Background(), time.Duration(rand.Intn(20))*time.Millisecond)
				defer cancel()
				g := &guard{t: t}
				_, _ = p.Fetch(ctx, art(sg.MsgID), g)
				g.done.Store(true)
				if round%2 == 1 && i == len(segs)/2 {
					stop()
				}
			})
		}
		wg.Wait()
		stop()
		<-ran
	}
}

func TestBoundsChecked(t *testing.T) {
	s := server(t)
	s.Add("huge", nntptest.EncodeBody(nntptest.Part{Name: "x", FileSize: 100, Part: 1, Total: 2, Begin: 1 << 40, End: 1<<40 + 2, Data: []byte("abc")}))
	s.Add("short", nntptest.EncodeBody(nntptest.Part{Name: "x", FileSize: 100, Part: 1, Total: 2, Begin: 1, End: 50, Data: []byte("abc")}))
	p := start(t, []*nntptest.Server{s}, []settings.Provider{prov(s, 1, 0)})
	for _, id := range []string{"huge", "short"} {
		var f memFile
		res, err := p.Fetch(context.Background(), art(id), &f)
		if !errors.Is(err, errBounds) || errors.Is(err, article.ErrMissing) || len(f.data) != 0 {
			t.Fatalf("%s: err %v, wrote %d bytes", id, err, len(f.data))
		}
		if !sameKinds(kinds(res), article.KindCorrupt) {
			t.Fatalf("%s: attempts %+v", id, res.Attempts)
		}
	}
}

func TestOversizeArticle(t *testing.T) {
	s := server(t)
	data := random(4, bufSize+bufSize/2)
	segs := s.AddFile("big.bin", data, len(data))
	p := start(t, []*nntptest.Server{s}, []settings.Provider{prov(s, 1, 0)})
	var f memFile
	if _, err := p.Fetch(context.Background(), art(segs[0].MsgID), &f); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(f.data, data) {
		t.Fatal("oversize article differs")
	}
	if got := p.metric(t, "snzbd_oversize_articles_total"); got != 1 {
		t.Fatalf("oversize count %v", got)
	}
	if snap := p.Snapshot(); snap.BuffersInUse != 0 || snap.Buffers != 1+bufMargin {
		t.Fatalf("buffers %d in use of %d", snap.BuffersInUse, snap.Buffers)
	}
}

// TestStatLaneAndIdleDisconnect: a pre-check on a full, idle pool moves
// sockets to the STAT lane and back without closing or dialing any.
func TestStatLaneAndIdleDisconnect(t *testing.T) {
	s := server(t)
	segs := s.AddFile("f.bin", random(5, 20*partSize), partSize)
	p := start(t, []*nntptest.Server{s}, []settings.Provider{prov(s, 5, 0)}, WithStatConns(2), WithIdleTimeout(time.Minute))
	var wg sync.WaitGroup
	for _, sg := range segs {
		wg.Go(func() {
			if _, err := p.Fetch(context.Background(), art(sg.MsgID), &memFile{}); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if got := p.Capacity(); got != 5*2 {
		t.Fatalf("capacity before pre-check %d", got)
	}
	if n := len(p.dialed(t)); n != 5 {
		t.Fatalf("%d conns before pre-check, want the full 5", n)
	}
	for _, sg := range segs {
		if err := p.Stat(context.Background(), art(sg.MsgID)); err != nil {
			t.Fatal(err)
		}
	}
	if dials, n := p.metric(t, "snzbd_provider_dials_total"), len(p.dialed(t)); dials != 5 || n != 5 {
		t.Fatalf("after pre-check: %v dials, %d conns, want the same 5 sockets", dials, n)
	}
	p.advance(time.Minute)
	deadline := time.Now().Add(5 * time.Second)
	for len(p.Snapshot().Providers[0].Conns) > 0 {
		if time.Now().After(deadline) {
			t.Fatalf("idle conns still open: %+v", p.Snapshot().Providers[0].Conns)
		}
		time.Sleep(50 * time.Millisecond)
	}
	if got := p.Capacity(); got != 5*2 {
		t.Fatalf("capacity after the lane closed %d", got)
	}
}

// TestLaneReturnsAfterPreCheck: the STAT lane holds connections only while a
// Stat runs. Once the pre-check ends, its sockets serve fetches, so Capacity
// is the provider's whole limit again and no socket closes to make room.
func TestLaneReturnsAfterPreCheck(t *testing.T) {
	s := server(t, nntptest.WithMaxConns(5))
	segs := s.AddFile("f.bin", random(11, 20*partSize), partSize)
	p := start(t, []*nntptest.Server{s}, []settings.Provider{prov(s, 5, 0)}, WithStatConns(2), WithIdleTimeout(time.Hour))
	var wg sync.WaitGroup
	for _, sg := range segs {
		wg.Go(func() {
			if err := p.Stat(context.Background(), art(sg.MsgID)); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if got := p.Capacity(); got != 5*2 {
		t.Fatalf("capacity after the pre-check %d, want %d", got, 5*2)
	}
	for _, sg := range segs {
		wg.Go(func() {
			if _, err := p.Fetch(context.Background(), art(sg.MsgID), &memFile{}); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	conns := p.dialed(t)
	for _, c := range conns {
		if c.Lane != "fetch" {
			t.Fatalf("conn on the %s lane after the pre-check", c.Lane)
		}
	}
	if dials := p.metric(t, "snzbd_provider_dials_total"); dials != float64(len(conns)) {
		t.Fatalf("%v dials for %d open conns: a socket closed", dials, len(conns))
	}
}

// TestNoProviderNeverBlocks covers sched's probe when Capacity is 0: Fetch
// answers ErrNoProvider at once instead of waiting for a provider.
func TestNoProviderNeverBlocks(t *testing.T) {
	none := start(t, nil, nil)
	s := server(t, nntptest.WithAuth("u", "right"))
	pv := prov(s, 2, 0)
	pv.User, pv.Password = "u", "wrong"
	refused := start(t, []*nntptest.Server{s}, []settings.Provider{pv})
	if _, err := refused.Fetch(context.Background(), art("x"), &memFile{}); !errors.Is(err, article.ErrNoProvider) {
		t.Fatalf("first fetch: %v", err)
	}
	for name, p := range map[string]*rig{"none configured": none, "all in backoff": refused} {
		if c := p.Capacity(); c != 0 {
			t.Fatalf("%s: capacity %d", name, c)
		}
		t0 := time.Now()
		_, err := p.Fetch(context.Background(), art("x"), &memFile{})
		serr := p.Stat(context.Background(), art("x"))
		if !errors.Is(err, article.ErrNoProvider) || !errors.Is(serr, article.ErrNoProvider) {
			t.Fatalf("%s: fetch %v, stat %v", name, err, serr)
		}
		if d := time.Since(t0); d > 50*time.Millisecond {
			t.Fatalf("%s: took %v", name, d)
		}
	}
	if got := refused.metric(t, "snzbd_provider_dials_total"); got != 1 {
		t.Fatalf("dials during backoff: %v, want only the first", got)
	}
}

// TestPreCheckSurvivesCloseLag starts the STAT lane while fetches hold every
// connection the provider allows. Opening the lane closes fetch connections
// and dials new ones at once; a provider that still counts the old sockets
// answers 502. That says nothing about the provider being down, so no call
// may get ErrNoProvider and the provider must not back off.
func TestPreCheckSurvivesCloseLag(t *testing.T) {
	s := server(t, nntptest.WithMaxConns(6))
	segs := s.AddFile("f.bin", random(9, 60*partSize), partSize)
	p := start(t, []*nntptest.Server{s}, []settings.Provider{prov(s, 6, 0)}, WithStatConns(2), WithIdleTimeout(time.Hour))

	done := make(chan struct{})
	ticked := make(chan struct{})
	go func() {
		defer close(ticked)
		// Lets short dial retries come due; stays well inside backoffFor so
		// a backoff would still show at the end.
		for range 60 {
			select {
			case <-done:
				return
			case <-time.After(100 * time.Millisecond):
				p.advance(time.Second)
			}
		}
	}()
	var wg sync.WaitGroup
	for i := range 2 * len(segs) {
		sg := segs[i%len(segs)]
		wg.Go(func() {
			if _, err := p.Fetch(context.Background(), art(sg.MsgID), &memFile{}); err != nil {
				t.Errorf("fetch %s: %v", sg.MsgID, err)
			}
		})
	}
	for i := range 2 * len(segs) {
		sg := segs[i%len(segs)]
		wg.Go(func() {
			if err := p.Stat(context.Background(), art(sg.MsgID)); err != nil {
				t.Errorf("stat %s: %v", sg.MsgID, err)
			}
		})
	}
	wg.Wait()
	close(done)
	<-ticked
	if until := p.Snapshot().Providers[0].BackoffUntil; !until.IsZero() {
		t.Fatalf("provider backed off until %v", until)
	}
}

// TestUnavailableWhileUnconnectedBacksOff: a 502 when the pool holds and
// recently closed no socket means the provider is full of someone else's
// connections, so it backs off for minutes.
func TestUnavailableWhileUnconnectedBacksOff(t *testing.T) {
	s := server(t, nntptest.WithMaxConns(1))
	s.Add("x", nntptest.EncodeBody(nntptest.Part{Name: "x", FileSize: 3, Data: []byte("abc")}))
	other, err := (&net.Dialer{}).DialContext(context.Background(), "tcp", s.Addr())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = other.Close() }()
	p := start(t, []*nntptest.Server{s}, []settings.Provider{prov(s, 2, 0)})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := p.Fetch(ctx, art("x"), &memFile{}); !errors.Is(err, article.ErrNoProvider) {
		t.Fatalf("fetch: %v", err)
	}
	until := p.Snapshot().Providers[0].BackoffUntil
	if want := p.o.now().Add(backoffFor); !until.Equal(want) {
		t.Fatalf("backoff until %v, want %v", until, want)
	}
}
