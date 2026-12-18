package usenet

import (
	"context"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/srliao/snzbd/internal/core/article"
	"github.com/srliao/snzbd/internal/usenet/internal/nntp"
	"github.com/srliao/snzbd/internal/usenet/internal/yenc"
)

var (
	errTimeout = errors.New("usenet: request timed out")
	errBounds  = errors.New("usenet: yEnc part out of bounds")
	// errRetired means SetProviders retired the gen a request ran on; the
	// request starts over on the current one.
	errRetired = errors.New("usenet: provider set replaced")
)

// Fetch downloads a from the first provider, in group order, that has it,
// and writes it at its part offset through w on the calling goroutine. w is
// never called after Fetch returns, and the decode buffer is back in the
// pool by then. A write error is wrapped with %w.
//
// Errors callers branch on: article.ErrMissing once every provider said 430,
// article.ErrNoProvider when a provider that was not asked is in backoff,
// article.ErrClosed after Run has returned. Timeouts and broken connections
// return other errors and are worth a retry.
func (p *Pool) Fetch(ctx context.Context, a article.Article, w io.WriterAt) (article.Result, error) {
	start := time.Now()
	var (
		res  article.Result
		b    *nntp.Body
		part article.Part
	)
	err := p.onCurrent(func(g *gen) error {
		res = article.Result{}
		return p.ask(ctx, g, laneFetch, &res, func(ctx context.Context, nc *nntp.Conn) error {
			var err error
			b, err = nc.Body(ctx, a.MessageID)
			if err == nil {
				part, err = bounds(b)
			}
			if err != nil && b != nil {
				b.Release()
				b = nil
			}
			return err
		})
	})
	if err != nil {
		res.Total = time.Since(start)
		return res, err
	}
	defer b.Release()
	if b.Oversize {
		p.m.OversizeArticle()
	}
	res.Name, res.FileSize, res.Part, res.Bytes = b.Begin.Name, b.Begin.Size, part, int64(len(b.Data))
	res.CRC, res.CRCOK = b.CRC, b.Check() == yenc.CRCMatch
	if crc, ok := b.ExpectedCRC(); ok {
		res.ExpectedCRC = crc
	}
	res.FirstByte, res.Decode, res.BufferWait = b.FirstByte, b.Decode, b.BufferWait
	if err := ctx.Err(); err != nil {
		res.Total = time.Since(start)
		return res, err
	}
	t := time.Now()
	_, err = w.WriteAt(b.Data, part.Offset())
	res.Write = time.Since(t)
	res.Total = time.Since(start)
	if err != nil {
		return res, fmt.Errorf("usenet: write %s: %w", a.MessageID, err)
	}
	return res, nil
}

// Stat reports nil when a provider has a, on the STAT lane. Its errors are
// Fetch's, without the write.
func (p *Pool) Stat(ctx context.Context, a article.Article) error {
	return p.onCurrent(func(g *gen) error { return p.stat(ctx, g, a) })
}

func (p *Pool) stat(ctx context.Context, g *gen, a article.Article) error {
	p.mu.Lock()
	for _, pr := range g.provs {
		pr.stats++
	}
	p.mu.Unlock()
	defer func() {
		p.mu.Lock()
		for _, pr := range g.provs {
			if pr.stats--; pr.stats == 0 {
				for _, c := range pr.conns {
					c.lane = laneFetch
				}
			}
		}
		p.broadcastLocked()
		p.mu.Unlock()
	}()
	var res article.Result
	return p.ask(ctx, g, laneStat, &res, func(ctx context.Context, nc *nntp.Conn) error {
		return nc.Stat(ctx, a.MessageID)
	})
}

// onCurrent runs f on the current gen, and again on the next one each time
// f returns errRetired.
func (p *Pool) onCurrent(f func(*gen) error) error {
	for {
		p.mu.Lock()
		g, closed := p.cur, p.closed
		p.mu.Unlock()
		if closed {
			return article.ErrClosed
		}
		if err := f(g); !errors.Is(err, errRetired) {
			return err
		}
	}
}

// ask runs do on providers in group order until one serves, recording each
// answer in res.Attempts. A 430 or a corrupt article moves on to the next
// provider; a refusing provider is put in backoff and skipped; a timeout or
// a broken connection ends the call. Any failure once g is retired is
// errRetired.
func (p *Pool) ask(ctx context.Context, g *gen, l lane, res *article.Result, do func(context.Context, *nntp.Conn) error) error {
	tried := make([]outcome, len(g.provs))
	var bad error
	for {
		pr, c, err := p.acquire(ctx, g, l, tried)
		switch {
		case errors.Is(err, errExhausted) && bad != nil:
			return bad
		case errors.Is(err, errExhausted):
			return article.ErrMissing
		case err != nil:
			return err
		}
		rctx, cancel := context.WithTimeout(ctx, p.o.timeout)
		err = do(rctx, c.nc)
		timedOut := ctx.Err() == nil && rctx.Err() != nil
		cancel()
		kind := classify(ctx, err, timedOut)
		retired := p.release(g, pr, c, tried, kind, err)
		switch {
		case kind == "":
			return err
		case retired && err != nil:
			return errRetired
		}
		res.Attempts = append(res.Attempts, article.Attempt{Provider: pr.name, Kind: kind})
		switch kind {
		case article.KindServed:
			if l == laneFetch {
				pr.served.Add(1)
				if slotKind(tried) == 1 {
					pr.backfilled.Add(1)
				}
			}
			return nil
		case article.KindMissing:
			pr.missing.Add(1)
			tried[pr.idx] = said430
		case article.KindCorrupt:
			tried[pr.idx] = corrupt
			bad = fmt.Errorf("usenet: %s: %w", pr.name, err)
		case article.KindTimeout:
			return fmt.Errorf("usenet: %s: %w", pr.name, errTimeout)
		case article.KindConn:
			if !errors.Is(err, nntp.ErrUnavailable) {
				return fmt.Errorf("usenet: %s: %w", pr.name, err)
			}
		}
	}
}

// classify maps one request's error to what it says about the provider.
// The empty kind means the caller's ctx ended.
func classify(ctx context.Context, err error, timedOut bool) article.Kind {
	switch {
	case err == nil:
		return article.KindServed
	case timedOut:
		return article.KindTimeout
	case ctx.Err() != nil:
		return ""
	case errors.Is(err, nntp.ErrNoSuchArticle):
		return article.KindMissing
	case errors.Is(err, nntp.ErrAuth):
		return article.KindAuth
	case errors.Is(err, nntp.ErrClosed), errors.Is(err, nntp.ErrUnavailable):
		return article.KindConn
	}
	return article.KindCorrupt
}

// bounds checks the yEnc part range against the file size and the decoded
// length before anything is written, so a lying =ypart cannot place data
// outside the file.
func bounds(b *nntp.Body) (article.Part, error) {
	part := article.Part{Begin: 1, End: b.Begin.Size}
	if b.HasPart {
		part = article.Part{Begin: b.Part.Begin, End: b.Part.End}
	}
	if part.Begin < 1 || part.End < part.Begin || part.End > b.Begin.Size || int64(len(b.Data)) != part.Len() {
		return part, fmt.Errorf("%w: part %d-%d of %d, %d bytes", errBounds, part.Begin, part.End, b.Begin.Size, len(b.Data))
	}
	return part, nil
}
