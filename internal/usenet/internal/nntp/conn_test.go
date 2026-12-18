package nntp

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"hash/crc32"
	"math/big"
	mrand "math/rand"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"go.uber.org/goleak"

	"github.com/srliao/snzbd/internal/usenet/internal/yenc"
	"github.com/srliao/snzbd/internal/usenet/nntptest"
)

func TestMain(m *testing.M) { goleak.VerifyTestMain(m) }

// testBufs is a bounded buffer pool that counts buffers out.
type testBufs struct {
	ch chan []byte
}

func newBufs(n, size int) *testBufs {
	b := &testBufs{ch: make(chan []byte, n)}
	for range n {
		b.ch <- make([]byte, size)
	}
	return b
}

func (b *testBufs) Get(ctx context.Context) ([]byte, error) {
	select {
	case buf := <-b.ch:
		return buf, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (b *testBufs) Put(buf []byte) { b.ch <- buf[:cap(buf)] }

func (b *testBufs) idle(t testing.TB) {
	t.Helper()
	if len(b.ch) != cap(b.ch) {
		t.Fatalf("%d of %d buffers still out", cap(b.ch)-len(b.ch), cap(b.ch))
	}
}

// randomReader returns reads of 1..max bytes to shake read boundaries.
type randomReader struct {
	net.Conn
	max int
	rng *mrand.Rand
}

func (r *randomReader) Read(p []byte) (int, error) {
	if n := 1 + r.rng.Intn(r.max); n < len(p) {
		p = p[:n]
	}
	return r.Conn.Read(p)
}

// countingConn reports the running count of bytes read.
type countingConn struct {
	net.Conn
	n      atomic.Int64
	onRead func(total int64)
}

func (c *countingConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	c.onRead(c.n.Add(int64(n)))
	return n, err
}

func server(t testing.TB, cs []nntptest.Case, opts ...nntptest.Option) *nntptest.Server {
	t.Helper()
	s, err := nntptest.New(opts...)
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range cs {
		s.Add(k.MsgID, k.Body)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func dial(t testing.TB, s *nntptest.Server, bufs Buffers, opts ...Option) *Conn {
	t.Helper()
	c, err := Dial(context.Background(), s.Addr(), bufs, append([]Option{WithRootCAs(s.RootCAs())}, opts...)...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c
}

// dialWrapped dials TLS itself so the client side can be wrapped.
func dialWrapped(t testing.TB, s *nntptest.Server, bufs Buffers, depth int, wrap func(net.Conn) net.Conn) *Conn {
	t.Helper()
	tc, err := (&tls.Dialer{Config: &tls.Config{RootCAs: s.RootCAs(), MinVersion: tls.VersionTLS12}}).DialContext(context.Background(), "tcp", s.Addr())
	if err != nil {
		t.Fatal(err)
	}
	c, err := newConn(context.Background(), wrap(tc), bufs, options{depth: depth})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c
}

func readMax(n int) func(net.Conn) net.Conn {
	return func(c net.Conn) net.Conn {
		if n <= 0 {
			return c
		}
		return &randomReader{Conn: c, max: n, rng: mrand.New(mrand.NewSource(int64(n)))}
	}
}

func checkBody(t *testing.T, k nntptest.Case, b *Body, err error) {
	t.Helper()
	if b == nil {
		t.Errorf("%s: %v", k.Name, err)
		return
	}
	defer b.Release()
	if k.Truncated != (err != nil) {
		t.Errorf("%s: err %v", k.Name, err)
	}
	if !bytes.Equal(b.Data, k.Data) || b.CRC != k.CRC {
		t.Errorf("%s: data mismatch (%d vs %d bytes)", k.Name, len(b.Data), len(k.Data))
	}
	want := yenc.CRCMatch
	if k.BadCRC {
		want = yenc.CRCMismatch
	}
	if !k.Truncated && b.Check() != want {
		t.Errorf("%s: CRC check %v, want %v", k.Name, b.Check(), want)
	}
}

// TestPipelinedBodies is the boundary-shaking test: server write chunks
// crossed with client read sizes, every fixture in flight at depth 4.
func TestPipelinedBodies(t *testing.T) {
	all := nntptest.All()
	small := all[:5] // tiny write chunks are too slow for the 5 MiB file
	for _, tc := range []struct {
		chunk, readMax int
		cs             []nntptest.Case
	}{{0, 0, all}, {7, 0, small}, {7, 5, small}, {1500, 13, all}, {0, 3000, all}} {
		s := server(t, tc.cs, nntptest.WithWriteChunk(tc.chunk, 7))
		bufs := newBufs(4, 1<<20)
		c := dialWrapped(t, s, bufs, 4, readMax(tc.readMax))
		var wg sync.WaitGroup
		wg.Go(func() {
			if b, err := c.Body(context.Background(), "missing@x"); b != nil || !errors.Is(err, ErrNoSuchArticle) {
				t.Errorf("missing: %v %v", b, err)
			}
		})
		for _, k := range tc.cs {
			wg.Go(func() {
				b, err := c.Body(context.Background(), k.MsgID)
				checkBody(t, k, b, err)
			})
		}
		wg.Wait()
		bufs.idle(t)
	}
}

func TestFileReassembles(t *testing.T) {
	file := nntptest.MultiPart(6, 5<<20, 716800)
	s := server(t, file.Articles)
	c := dial(t, s, newBufs(3, 1<<20), WithDepth(4))
	out := make([]byte, len(file.Data))
	var wg sync.WaitGroup
	for _, k := range file.Articles {
		wg.Go(func() {
			b, err := c.Body(context.Background(), "<"+k.MsgID+">")
			if err != nil {
				t.Error(err)
				return
			}
			defer b.Release()
			if b.Check() != yenc.CRCMatch || !b.HasPart {
				t.Errorf("%s: check %v part %v", k.Name, b.Check(), b.HasPart)
			}
			copy(out[b.Part.Begin-1:], b.Data)
		})
	}
	wg.Wait()
	if crc32.ChecksumIEEE(out) != file.CRC {
		t.Fatal("reassembled file mismatch")
	}
}

func TestTooLargeStaysInSync(t *testing.T) {
	cs := nntptest.All()
	s := server(t, cs)
	bufs := newBufs(2, 8<<10)
	c := dialWrapped(t, s, bufs, 2, readMax(100))
	small := nntptest.BadCRC(3, 5000)
	for range 3 {
		b, err := c.Body(context.Background(), cs[0].MsgID) // 20 KB
		if !errors.Is(err, ErrTooLarge) {
			t.Fatalf("got %v", err)
		}
		if len(b.Data) != 8<<10 || b.Size != int64(len(cs[0].Data)) {
			t.Fatalf("data %d size %d", len(b.Data), b.Size)
		}
		b.Release()
		b, err = c.Body(context.Background(), small.MsgID)
		if err != nil || !bytes.Equal(b.Data, small.Data) {
			t.Fatalf("after overflow: %v", err)
		}
		b.Release()
	}
	bufs.idle(t)
}

func TestGrowOversize(t *testing.T) {
	cs := nntptest.All()
	s := server(t, cs)
	bufs := newBufs(1, 8<<10)
	c := dialWrapped(t, s, bufs, 2, readMax(100))
	c.grow = 1 << 20
	for _, k := range cs[:3] { // 20 KB, 20 KB, 5 KB: two outgrow 8 KiB
		b, err := c.Body(context.Background(), k.MsgID)
		if err != nil || !bytes.Equal(b.Data, k.Data) {
			t.Fatalf("%s: %v", k.Name, err)
		}
		if b.Oversize != (len(k.Data) > 8<<10) {
			t.Fatalf("%s: oversize %v for %d bytes", k.Name, b.Oversize, len(k.Data))
		}
		b.Release()
	}
	bufs.idle(t)
	c.grow = 16 << 10
	b, err := c.Body(context.Background(), cs[0].MsgID)
	if !errors.Is(err, ErrTooLarge) {
		t.Fatalf("over the grow limit: got %v", err)
	}
	b.Release()
	bufs.idle(t)
}

func TestExactFit(t *testing.T) {
	k := nntptest.BadCRC(3, 5000)
	s := server(t, []nntptest.Case{k})
	c := dial(t, s, newBufs(1, len(k.Data)))
	b, err := c.Body(context.Background(), k.MsgID)
	if err != nil || !bytes.Equal(b.Data, k.Data) {
		t.Fatalf("exact fit: %v", err)
	}
	defer b.Release()
	if b.Check() != yenc.CRCMismatch {
		t.Fatalf("bad-CRC fixture: check %v", b.Check())
	}
}

func TestStat(t *testing.T) {
	cs := nntptest.All()[:5]
	s := server(t, cs)
	bufs := newBufs(2, 1<<20)
	c := dial(t, s, bufs, WithDepth(4))
	var wg sync.WaitGroup
	for i, k := range cs {
		wg.Go(func() {
			if err := c.Stat(context.Background(), k.MsgID); err != nil {
				t.Errorf("stat %s: %v", k.Name, err)
			}
			if err := c.Stat(context.Background(), "gone@x"); !errors.Is(err, ErrNoSuchArticle) {
				t.Errorf("stat missing: %v", err)
			}
			if i%2 == 0 {
				b, err := c.Body(context.Background(), k.MsgID)
				checkBody(t, k, b, err)
			}
		})
	}
	wg.Wait()
	bufs.idle(t)
}

func TestAuth(t *testing.T) {
	k := nntptest.BadCRC(3, 5000)
	s := server(t, []nntptest.Case{k}, nntptest.WithAuth("user", "secret"))
	c := dial(t, s, newBufs(1, 1<<20), WithAuth("user", "secret"))
	if err := c.Stat(context.Background(), k.MsgID); err != nil {
		t.Fatalf("authenticated stat: %v", err)
	}
	_, err := Dial(context.Background(), s.Addr(), newBufs(1, 1<<20), WithRootCAs(s.RootCAs()), WithAuth("user", "wrong"))
	var re *ReplyError
	if !errors.Is(err, ErrAuth) || !errors.As(err, &re) || re.Code != 481 {
		t.Fatalf("wrong password: %v", err)
	}
	anon := dial(t, s, newBufs(1, 1<<20))
	if err := anon.Stat(context.Background(), k.MsgID); !errors.Is(err, ErrAuth) || !errors.Is(err, ErrClosed) {
		t.Fatalf("no credentials: %v", err)
	}
	if err := anon.Stat(context.Background(), k.MsgID); !errors.Is(err, ErrClosed) {
		t.Fatalf("after 480: %v", err)
	}
}

func TestConnLimit(t *testing.T) {
	s := server(t, nil, nntptest.WithMaxConns(1))
	dial(t, s, newBufs(1, 1<<10))
	_, err := Dial(context.Background(), s.Addr(), newBufs(1, 1<<10), WithRootCAs(s.RootCAs()))
	if !errors.Is(err, ErrUnavailable) {
		t.Fatalf("over the limit: %v", err)
	}
}

func TestStrictTLS(t *testing.T) {
	s := server(t, nil)
	_, err := Dial(context.Background(), s.Addr(), newBufs(1, 1<<10))
	if !errors.As(err, new(*tls.CertificateVerificationError)) {
		t.Fatalf("self-signed without RootCAs: %v", err)
	}
	_, port, _ := net.SplitHostPort(s.Addr())
	_, err = Dial(context.Background(), net.JoinHostPort("localhost", port), newBufs(1, 1<<10), WithRootCAs(x509.NewCertPool()))
	if !errors.As(err, new(*tls.CertificateVerificationError)) {
		t.Fatalf("empty RootCAs: %v", err)
	}

	addr, roots := tls11Server(t)
	_, err = Dial(context.Background(), addr, newBufs(1, 1<<10), WithRootCAs(roots))
	if err == nil || !strings.Contains(err.Error(), "protocol version") {
		t.Fatalf("TLS 1.1 server: %v", err)
	}
}

// tls11Server serves a trusted certificate but offers at most TLS 1.1, so
// only the version can fail the handshake.
func tls11Server(t *testing.T) (string, *x509.CertPool) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1), NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true, IsCA: true, IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1)},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, _ := x509.ParseCertificate(der)
	roots := x509.NewCertPool()
	roots.AddCert(cert)
	ln, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{
		Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}},
		MinVersion:   tls.VersionTLS10, MaxVersion: tls.VersionTLS11,
	})
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	t.Cleanup(func() { _ = ln.Close(); wg.Wait() })
	wg.Go(func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			_ = c.(*tls.Conn).HandshakeContext(context.Background()) // fails by design: the client wants TLS 1.2+
			_ = c.Close()
		}
	})
	return ln.Addr().String(), roots
}

func TestDropFailsConn(t *testing.T) {
	cs := nntptest.All()[:5]
	s := server(t, cs)
	s.SetFault(cs[0].MsgID, nntptest.Fault{Drop: true})
	bufs := newBufs(2, 1<<20)
	c := dial(t, s, bufs, WithDepth(3))
	var wg sync.WaitGroup
	for _, k := range cs[:3] {
		wg.Go(func() {
			b, err := c.Body(context.Background(), k.MsgID)
			if b != nil {
				b.Release()
			}
			if k.MsgID == cs[0].MsgID && !errors.Is(err, ErrClosed) {
				t.Errorf("dropped: %v", err)
			}
		})
	}
	wg.Wait()
	if _, err := c.Body(context.Background(), cs[1].MsgID); !errors.Is(err, ErrClosed) {
		t.Fatalf("after drop: %v", err)
	}
	bufs.idle(t)
}

// TestStallCancel abandons a stalled reply; the reader drains it later and
// the connection serves the next request.
func TestStallCancel(t *testing.T) {
	cs := nntptest.All()[:2]
	s := server(t, cs)
	s.SetFault(cs[0].MsgID, nntptest.Fault{Delay: 200 * time.Millisecond})
	bufs := newBufs(1, 1<<20)
	c := dial(t, s, bufs, WithDepth(2))
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if _, err := c.Body(ctx, cs[0].MsgID); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("stalled: %v", err)
	}
	b, err := c.Body(context.Background(), cs[1].MsgID)
	checkBody(t, cs[1], b, err)
	bufs.idle(t)
}

// TestCloseWithEmptyPool: the reader waits in Get with no buffer free; Close
// must still return, and the waiting call must see ErrClosed.
func TestCloseWithEmptyPool(t *testing.T) {
	k := nntptest.BadCRC(3, 5000)
	s := server(t, []nntptest.Case{k})
	bufs := newBufs(1, 1<<20)
	held, _ := bufs.Get(context.Background())
	c := dial(t, s, bufs)
	errc := make(chan error, 1)
	go func() {
		_, err := c.Body(context.Background(), k.MsgID)
		errc <- err
	}()
	time.Sleep(50 * time.Millisecond) // let the reader block in Get
	done := make(chan struct{})
	go func() { _ = c.Close(); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Close hung on an empty pool")
	}
	if err := <-errc; !errors.Is(err, ErrClosed) {
		t.Fatalf("pending Body: %v", err)
	}
	if _, err := c.Body(context.Background(), k.MsgID); !errors.Is(err, ErrClosed) {
		t.Fatalf("Body after Close: %v", err)
	}
	if err := c.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}
	bufs.Put(held)
	bufs.idle(t)
}

func TestCloseFailsInFlight(t *testing.T) {
	cs := nntptest.All()
	s := server(t, cs, nntptest.WithWriteChunk(1500, 1))
	c := dial(t, s, newBufs(2, 1<<20), WithDepth(4))
	var wg sync.WaitGroup
	for _, k := range cs[5:] {
		wg.Go(func() {
			b, err := c.Body(context.Background(), k.MsgID)
			if b != nil {
				b.Release()
			}
			if err != nil && !errors.Is(err, ErrClosed) {
				t.Errorf("%s: %v, want ErrClosed", k.Name, err)
			}
		})
	}
	time.Sleep(5 * time.Millisecond)
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	wg.Wait()
}

func TestBadMsgID(t *testing.T) {
	s := server(t, nil)
	c := dial(t, s, newBufs(1, 1<<10))
	if _, err := c.Body(context.Background(), "a\r\nQUIT"); err == nil {
		t.Fatal("accepted CRLF in message-id")
	}
}

func TestReplyCodes(t *testing.T) {
	for _, tc := range []struct {
		line  string
		kind  error
		fatal bool
	}{
		{"430 no such article", ErrNoSuchArticle, false},
		{"423 no article with that number", ErrNoSuchArticle, false},
		{"502 too many connections", ErrUnavailable, true},
		{"400 bye", ErrUnavailable, true},
		{"481 no", ErrAuth, true},
		{"480 auth required", ErrAuth, true},
		{"451 temporary", nil, false},
		{"garbage", nil, true},
	} {
		_, fatal, err := parseReply(tc.line)
		if err == nil || fatal != tc.fatal || tc.kind != nil && !errors.Is(err, tc.kind) {
			t.Errorf("%q: fatal %v err %v", tc.line, fatal, err)
		}
		for _, other := range []error{ErrNoSuchArticle, ErrUnavailable, ErrAuth} {
			if !errors.Is(tc.kind, other) && errors.Is(err, other) {
				t.Errorf("%q matches %v", tc.line, other)
			}
		}
	}
	if code, _, err := parseReply("222 0 <a@b>"); err != nil || code != 222 {
		t.Fatalf("222: %d %v", code, err)
	}
}

// TestCancelMidArticle cancels after 100 KB of a 700 KB part, then keeps
// using the connection; all buffers come back.
func TestCancelMidArticle(t *testing.T) {
	file := nntptest.MultiPart(6, 5<<20, 716800)
	big, small := file.Articles[0], nntptest.DotHeavy(1, 20000)
	s := server(t, []nntptest.Case{big, small}, nntptest.WithWriteChunk(512, 11))
	bufs := newBufs(2, 1<<20)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var cut, seen atomic.Int64
	c := dialWrapped(t, s, bufs, 2, func(nc net.Conn) net.Conn {
		return &countingConn{Conn: nc, onRead: func(n int64) {
			seen.Store(n)
			if c := cut.Load(); c > 0 && n >= c {
				cancel()
			}
		}}
	})
	b, err := c.Body(context.Background(), small.MsgID)
	checkBody(t, small, b, err)
	cut.Store(seen.Load() + 100<<10)
	if _, err := c.Body(ctx, big.MsgID); !errors.Is(err, context.Canceled) {
		t.Fatalf("big: %v", err)
	}
	for range 2 {
		for _, k := range []nntptest.Case{small, big} {
			b, err := c.Body(context.Background(), k.MsgID)
			checkBody(t, k, b, err)
		}
	}
	bufs.idle(t)
}

func TestCancelStress(t *testing.T) {
	cs := nntptest.All()[:5]
	cs = append(cs, nntptest.MultiPart(6, 5<<20, 716800).Articles[:2]...)
	s := server(t, cs, nntptest.WithWriteChunk(1500, 5))
	bufs := newBufs(3, 1<<20)
	c := dialWrapped(t, s, bufs, 4, readMax(3000))
	rng := mrand.New(mrand.NewSource(time.Now().UnixNano()))
	var wg sync.WaitGroup
	var cancelled atomic.Int32
	for i := range 48 {
		k := cs[rng.Intn(len(cs))]
		d := time.Duration(rng.Intn(20000)) * time.Microsecond
		wg.Go(func() {
			ctx := context.Background()
			if i%2 == 0 {
				var cancel context.CancelFunc
				ctx, cancel = context.WithTimeout(ctx, d)
				defer cancel()
			}
			b, err := c.Body(ctx, k.MsgID)
			if b != nil {
				b.Release()
			}
			switch {
			case errors.Is(err, context.DeadlineExceeded):
				cancelled.Add(1)
			case (err != nil) != k.Truncated:
				t.Errorf("%s: %v", k.Name, err)
			}
		})
	}
	wg.Wait()
	b, err := c.Body(context.Background(), cs[0].MsgID)
	checkBody(t, cs[0], b, err)
	bufs.idle(t)
	t.Logf("%d cancelled", cancelled.Load())
}
