// Package nntp is one pipelined NNTP connection over strict TLS. A single
// reader goroutine decodes BODY replies in place into pooled buffers as the
// bytes arrive.
package nntp

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"sync"
	"time"
)

// Buffers supplies decode buffers. The reader takes one only after a 222
// status line and waits in Get; the wait is Body.BufferWait. Get must return
// when ctx ends.
type Buffers interface {
	Get(ctx context.Context) ([]byte, error)
	Put([]byte)
}

type options struct {
	user, pass string
	depth      int
	grow       int
	roots      *x509.CertPool
}

type Option func(*options)

// WithAuth sends AUTHINFO USER and PASS after the greeting.
func WithAuth(user, pass string) Option {
	return func(o *options) { o.user, o.pass = user, pass }
}

// WithDepth sets how many commands may be in flight at once. The default is 1.
func WithDepth(n int) Option { return func(o *options) { o.depth = max(n, 1) } }

// WithGrow lets an article whose decoded data outgrows its pool buffer move
// to a one-off buffer of its declared yEnc size, up to max bytes, instead of
// failing with ErrTooLarge. Body.Oversize reports the move.
func WithGrow(max int) Option { return func(o *options) { o.grow = max } }

// WithRootCAs replaces the system roots, for tests against a self-signed
// server. Verification itself stays on.
func WithRootCAs(p *x509.CertPool) Option { return func(o *options) { o.roots = p } }

// Conn pipelines BODY and STAT on one connection: commands go out in call
// order and one reader goroutine consumes the replies in that order.
type Conn struct {
	nc    net.Conn
	bufs  Buffers
	slots chan struct{} // in-flight limit; freed when a reply is consumed
	queue chan *request // sent, awaiting reply; cap = depth
	dead  chan struct{} // closed when the connection breaks
	rdone chan struct{} // closed when the reader exits
	ctx   context.Context
	stop  context.CancelFunc
	grow  int

	wmu sync.Mutex
	bw  *bufio.Writer
	err error // guarded by wmu

	// Reader-owned scratch: status lines and bytes read past a reply's end
	// live in sb[r:w]. Reads into a decode buffer are capped at len(sb), so
	// the leftover after a terminator always fits here.
	sb   [64 << 10]byte
	r, w int
}

// Dial opens a TLS 1.2+ connection with full certificate checks, reads the
// greeting and authenticates. ctx bounds only the setup.
func Dial(ctx context.Context, addr string, bufs Buffers, opts ...Option) (*Conn, error) {
	o := options{depth: 1}
	for _, f := range opts {
		f(&o)
	}
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	d := tls.Dialer{Config: &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: o.roots, ServerName: host}}
	nc, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		return nil, err
	}
	return newConn(ctx, nc, bufs, o)
}

func newConn(ctx context.Context, nc net.Conn, bufs Buffers, o options) (*Conn, error) {
	cctx, stop := context.WithCancel(context.Background())
	c := &Conn{
		nc: nc, bufs: bufs, bw: bufio.NewWriter(nc), ctx: cctx, stop: stop, grow: o.grow,
		slots: make(chan struct{}, o.depth), queue: make(chan *request, o.depth),
		dead: make(chan struct{}), rdone: make(chan struct{}),
	}
	unwatch := context.AfterFunc(ctx, func() { _ = nc.SetDeadline(time.Now()) })
	err := c.handshake(o)
	if !unwatch() {
		err = ctx.Err()
	}
	if err == nil {
		err = nc.SetDeadline(time.Time{})
	}
	if err != nil {
		stop()
		_ = nc.Close()
		return nil, err
	}
	go c.readLoop()
	return c, nil
}

func (c *Conn) handshake(o options) error {
	line, err := c.readLine()
	if err != nil {
		return err
	}
	if code, _, err := parseReply(line); err != nil || code != 200 && code != 201 {
		return errors.Join(fmt.Errorf("nntp: greeting %q", line), err)
	}
	if o.user == "" {
		return nil
	}
	code, err := c.command("AUTHINFO USER " + o.user)
	if err == nil && code == 381 {
		code, err = c.command("AUTHINFO PASS " + o.pass)
	}
	if err == nil && code != 281 {
		err = fmt.Errorf("nntp: unexpected auth reply %d", code)
	}
	return err
}

// command sends one line and reads its status, before the reader starts.
func (c *Conn) command(cmd string) (int, error) {
	_, _ = c.bw.WriteString(cmd + "\r\n") // bufio errors are sticky; Flush reports them
	if err := c.bw.Flush(); err != nil {
		return 0, err
	}
	line, err := c.readLine()
	if err != nil {
		return 0, err
	}
	code, _, err := parseReply(line)
	return code, err
}

// Close breaks the connection and waits for the reader to exit. Calls in
// flight and later calls fail with ErrClosed. It is safe to call twice.
func (c *Conn) Close() error {
	c.fail(ErrClosed)
	<-c.rdone
	return nil
}

// Err returns the error that broke the connection, or nil while it is usable.
func (c *Conn) Err() error {
	c.wmu.Lock()
	defer c.wmu.Unlock()
	return c.err
}

func (c *Conn) fail(cause error) {
	c.wmu.Lock()
	c.failLocked(cause)
	c.wmu.Unlock()
}

func (c *Conn) failLocked(cause error) {
	if c.err != nil {
		return
	}
	c.err = ErrClosed
	if !errors.Is(cause, ErrClosed) {
		c.err = fmt.Errorf("%w: %w", ErrClosed, cause)
	}
	close(c.dead)
	c.stop()
	_ = c.nc.Close()
}

func (c *Conn) readLine() (string, error) {
	for {
		if i := bytes.IndexByte(c.sb[c.r:c.w], '\n'); i >= 0 {
			line := string(bytes.TrimRight(c.sb[c.r:c.r+i], "\r"))
			c.r += i + 1
			return line, nil
		}
		c.w = copy(c.sb[:], c.sb[c.r:c.w])
		c.r = 0
		if c.w == len(c.sb) {
			return "", errors.New("nntp: status line too long")
		}
		n, err := c.nc.Read(c.sb[c.w:])
		c.w += n
		if n == 0 && err != nil {
			return "", err
		}
	}
}
