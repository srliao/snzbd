package nntp

import (
	"context"
	"fmt"
	"strings"
	"sync/atomic"
	"time"

	"github.com/srliao/snzbd/internal/usenet/internal/yenc"
)

// Body is a decoded 222 reply. Data aliases a pooled buffer that stays valid
// until Release.
type Body struct {
	yenc.Article
	Data []byte

	// FirstByte runs from when the reader turns to this reply (its command
	// is flushed and every earlier reply consumed) until the status line is
	// in. Total runs from the same start until the terminator. Decode is the
	// time inside Article.Feed; BufferWait is the time blocked in Buffers.Get.
	FirstByte, Total, Decode, BufferWait time.Duration
	// Oversize means Data outgrew the pool buffer and lives in a one-off
	// allocation; see WithGrow.
	Oversize bool

	buf  []byte
	bufs Buffers
	err  error
}

// Release returns the buffer. Data is invalid afterwards.
func (b *Body) Release() {
	if b.buf != nil {
		b.bufs.Put(b.buf)
		b.buf, b.Data = nil, nil
	}
}

// One atomic state per request decides, exactly once, whether the caller or
// the reader releases the buffer.
const (
	stPending int32 = iota
	stAbandoned
	stDelivered
)

type request struct {
	cmd   string
	stat  bool
	state atomic.Int32
	done  chan result // cap 1
}

type result struct {
	b   *Body
	err error
}

// Body sends BODY and waits for the decoded reply. For a 222 reply b is
// non-nil even when err reports a decode error or ErrTooLarge, and the
// caller must Release it. If ctx ends first Body returns ctx.Err(); the
// reader drains the reply and frees its buffer, so nothing from this call is
// touched after Body returns.
func (c *Conn) Body(ctx context.Context, msgID string) (*Body, error) {
	res := c.do(ctx, "BODY", msgID, false)
	return res.b, res.err
}

// Stat sends STAT and reports nil if the provider has the article. It
// pipelines with Body on the same connection.
func (c *Conn) Stat(ctx context.Context, msgID string) error {
	return c.do(ctx, "STAT", msgID, true).err
}

func (c *Conn) do(ctx context.Context, verb, msgID string, stat bool) result {
	msgID = strings.Trim(msgID, "<>")
	if msgID == "" || strings.ContainsAny(msgID, "\r\n <>") {
		return result{err: fmt.Errorf("nntp: bad message-id %q", msgID)}
	}
	select {
	case c.slots <- struct{}{}:
	case <-ctx.Done():
		return result{err: ctx.Err()}
	case <-c.dead:
		return result{err: c.Err()}
	}
	req := &request{cmd: verb + " <" + msgID + ">\r\n", stat: stat, done: make(chan result, 1)}
	if err := c.send(req); err != nil {
		<-c.slots
		return result{err: err}
	}
	select {
	case res := <-req.done:
		return res
	case <-ctx.Done():
		if !req.state.CompareAndSwap(stPending, stAbandoned) {
			if res := <-req.done; res.b != nil {
				res.b.Release()
			}
		}
		return result{err: ctx.Err()}
	}
}

func (c *Conn) send(req *request) error {
	c.wmu.Lock()
	defer c.wmu.Unlock()
	if c.err != nil {
		return c.err
	}
	_, _ = c.bw.WriteString(req.cmd) // bufio errors are sticky; Flush reports them
	if err := c.bw.Flush(); err != nil {
		c.failLocked(err)
		return c.err
	}
	c.queue <- req // never blocks: the caller holds a slot
	return nil
}

// deliver hands res to the waiting call, or frees it if the caller has gone.
func deliver(req *request, res result) {
	if req.state.CompareAndSwap(stPending, stDelivered) {
		req.done <- res
	} else if res.b != nil {
		res.b.Release()
	}
}

func (c *Conn) readLoop() {
	defer close(c.rdone)
	for c.readNext() {
	}
	// c.err is set, so send queues nothing more; fail what is queued.
	err := c.Err()
	for {
		select {
		case req := <-c.queue:
			deliver(req, result{err: err})
		default:
			return
		}
	}
}

// readNext consumes the next reply and reports whether the stream is still
// usable.
func (c *Conn) readNext() bool {
	select {
	case <-c.dead:
		return false
	case req := <-c.queue:
		res, broken := c.readReply(req)
		<-c.slots
		if broken != nil {
			c.fail(broken)
			res.err = c.Err()
		}
		deliver(req, res)
		return broken == nil
	}
}

// readReply consumes one reply. A non-nil broken means the stream is
// unusable; the result is then replaced by the connection's error.
func (c *Conn) readReply(req *request) (res result, broken error) {
	start := time.Now()
	line, err := c.readLine()
	if err != nil {
		return result{}, err
	}
	firstByte := time.Since(start)
	code, fatal, err := parseReply(line)
	switch {
	case err != nil && fatal:
		return result{}, err
	case err != nil:
		return result{err: err}, nil
	case req.stat && code == 223:
		return result{}, nil
	case req.stat || code != 222:
		return result{}, fmt.Errorf("nntp: unexpected reply %q to %s", line, strings.TrimSpace(req.cmd))
	}
	b := &Body{FirstByte: firstByte}
	if req.state.Load() != stAbandoned {
		t := time.Now()
		b.buf, err = c.bufs.Get(c.ctx)
		if err != nil {
			return result{}, err
		}
		b.bufs = c.bufs
		b.BufferWait = time.Since(t)
	}
	if err := c.readBody(b); err != nil {
		b.Release()
		return result{}, err
	}
	b.Total = time.Since(start)
	return result{b, b.err}, nil
}

// readBody decodes the body after a 222 status line into b.buf, or into
// scratch to discard it when b.buf is nil. Raw bytes are read into buf[dec:]
// and decoded in place from there, so decoded output never passes unread
// input. Once the buffer is full the rest drains through scratch and
// ErrTooLarge is recorded if it held more data: the stream stays in sync and
// the other replies in flight survive. A non-nil return is a read error.
func (c *Conn) readBody(b *Body) error {
	buf, dec := b.buf, 0
	for {
		if dec == len(buf) && dec > 0 && c.grow > 0 {
			buf = c.outgrow(b, buf)
		}
		if c.r == c.w {
			c.r, c.w = 0, 0
			if dec < len(buf) {
				raw := buf[dec:min(len(buf), dec+len(c.sb))]
				n, err := c.nc.Read(raw)
				if n == 0 && err != nil {
					return err
				}
				nd, ns, done := c.feed(b, raw[:n], raw[:n])
				dec += nd
				if done {
					c.w = copy(c.sb[:], raw[ns:n])
					break
				}
				continue
			}
			n, err := c.nc.Read(c.sb[:])
			if n == 0 && err != nil {
				return err
			}
			c.w = n
		}
		src, out := c.sb[c.r:c.w], c.sb[:] // out may start before src: allowed
		if dec < len(buf) {
			out = buf[dec:]
			src = src[:min(len(src), len(out))]
		}
		nd, ns, done := c.feed(b, out, src)
		c.r += ns
		if dec < len(buf) {
			dec += nd
		} else if buf != nil && nd > 0 {
			b.err = ErrTooLarge // over a decode error: Data is cut short
		}
		if done {
			break
		}
	}
	b.Data = buf[:dec]
	return nil
}

// outgrow moves a full pool buffer's data to a one-off buffer of the
// article's declared size and returns the pool buffer, or keeps buf when the
// declared size does not fit the grow limit.
func (c *Conn) outgrow(b *Body, buf []byte) []byte {
	n := b.Begin.Size
	if b.HasPart {
		n = b.Part.End - b.Part.Begin + 1
	}
	if n <= int64(len(buf)) || n > int64(c.grow) {
		return buf
	}
	nb := make([]byte, n)
	copy(nb, buf)
	b.Release()
	b.Oversize = true
	return nb
}

func (c *Conn) feed(b *Body, dst, src []byte) (nd, ns int, done bool) {
	t := time.Now()
	nd, ns, done, err := b.Feed(dst, src)
	b.Decode += time.Since(t)
	if err != nil && b.err == nil {
		b.err = err
	}
	return nd, ns, done
}
