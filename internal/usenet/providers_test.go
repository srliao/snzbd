package usenet

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/srliao/snzbd/internal/core/article"
	"github.com/srliao/snzbd/internal/core/settings"
	"github.com/srliao/snzbd/internal/usenet/nntptest"
)

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestSetProvidersFromNone(t *testing.T) {
	s := server(t)
	s.Add("x", nntptest.EncodeBody(nntptest.Part{Name: "x", FileSize: 3, Data: []byte("abc")}))
	p := start(t, []*nntptest.Server{s}, nil)
	if _, err := p.Fetch(context.Background(), art("x"), &memFile{}); !errors.Is(err, article.ErrNoProvider) {
		t.Fatalf("fetch with no providers: %v", err)
	}
	p.SetProviders([]settings.Provider{prov(s, 2, 0)})
	if c := p.Capacity(); c != 2*2 {
		t.Fatalf("capacity %d, want 4", c)
	}
	if _, err := p.Fetch(context.Background(), art("x"), &memFile{}); err != nil {
		t.Fatalf("fetch: %v", err)
	}
}

func TestSetProvidersEndsAuthBackoff(t *testing.T) {
	s := server(t, nntptest.WithAuth("u", "right"))
	s.Add("x", nntptest.EncodeBody(nntptest.Part{Name: "x", FileSize: 3, Data: []byte("abc")}))
	pv := prov(s, 2, 0)
	pv.User, pv.Password = "u", "wrong"
	p := start(t, []*nntptest.Server{s}, []settings.Provider{pv})
	if _, err := p.Fetch(context.Background(), art("x"), &memFile{}); !errors.Is(err, article.ErrNoProvider) {
		t.Fatalf("fetch with wrong password: %v", err)
	}
	pv.Password = "right"
	p.SetProviders([]settings.Provider{pv})
	if until := p.Snapshot().Providers[0].BackoffUntil; !until.IsZero() {
		t.Fatalf("still in backoff until %v", until)
	}
	if _, err := p.Fetch(context.Background(), art("x"), &memFile{}); err != nil {
		t.Fatalf("fetch with the right password: %v", err)
	}
	if got := p.metric(t, "snzbd_provider_backoff"); got != 0 {
		t.Fatalf("backoff gauge %v", got)
	}
}

// TestRemoveProviderMidDownload cuts off fetches held on a provider that
// is removed; they finish on the provider that stays.
func TestRemoveProviderMidDownload(t *testing.T) {
	a, b := server(t), server(t)
	data := random(4, 12*partSize)
	segs := a.AddFile("f.bin", data, partSize)
	b.AddFile("f.bin", data, partSize)
	// The fake notices a closed socket only once the delay ends.
	for _, sg := range segs {
		a.SetFault(sg.MsgID, nntptest.Fault{Delay: 500 * time.Millisecond})
	}
	p := start(t, []*nntptest.Server{a, b}, []settings.Provider{prov(a, 4, 0), prov(b, 2, 1)})
	var f memFile
	var wg sync.WaitGroup
	for _, sg := range segs {
		wg.Go(func() {
			res, err := p.Fetch(context.Background(), art(sg.MsgID), &f)
			if err != nil {
				t.Errorf("%s: %v", sg.MsgID, err)
				return
			}
			if len(res.Attempts) != 1 || res.Attempts[0].Provider != b.Addr() {
				t.Errorf("%s: attempts %+v", sg.MsgID, res.Attempts)
			}
		})
	}
	eventually(t, "fetches held on a", func() bool { return a.Conns() == 4 })
	p.SetProviders([]settings.Provider{prov(b, 2, 1)})
	wg.Wait()
	if !bytes.Equal(f.data, data) {
		t.Fatal("reassembled file differs")
	}
	eventually(t, "a's sockets closed", func() bool { return a.Conns() == 0 })
	if snap := p.Snapshot(); len(snap.Providers) != 1 || snap.Providers[0].Name != b.Addr() || snap.Providers[0].Missing != 0 {
		t.Fatalf("snapshot %+v", snap.Providers)
	}
	mfs, err := p.reg.Gather()
	if err != nil {
		t.Fatal(err)
	}
	for _, mf := range mfs {
		for _, m := range mf.GetMetric() {
			for _, l := range m.GetLabel() {
				if l.GetName() == "provider" && l.GetValue() == a.Addr() {
					t.Errorf("%s still has a series for the removed provider", mf.GetName())
				}
			}
		}
	}
}

// TestSetProvidersClosesDials retires a generation while its dials run;
// every socket they open is closed.
func TestSetProvidersClosesDials(t *testing.T) {
	ln, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	accepted := make(chan net.Conn, 1)
	go func() {
		if c, err := ln.Accept(); err == nil {
			accepted <- c
		}
	}()
	host, port, _ := net.SplitHostPort(ln.Addr().String())
	n, _ := strconv.Atoi(port)
	p := start(t, nil, []settings.Provider{{Host: host, Port: n, Connections: 1}}, WithTimeout(time.Hour))
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _, _ = p.Fetch(ctx, art("x"), &memFile{}); close(done) }()
	defer func() { cancel(); <-done }()

	// The listener never greets, so the dial is stuck mid-handshake.
	c := <-accepted
	defer func() { _ = c.Close() }()
	swapped := make(chan struct{})
	go func() { p.SetProviders(nil); close(swapped) }()
	select {
	case <-swapped:
	case <-time.After(5 * time.Second):
		t.Fatal("SetProviders waited on a dial it should have cut off")
	}
	_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
	if _, err := io.Copy(io.Discard, c); err != nil {
		t.Fatalf("the dialing socket: %v, want it closed", err)
	}
}

// TestSwap502IsRetried: right after a swap the provider can still count
// the old generation's sockets, so a 502 on dial is a short retry.
func TestSwap502IsRetried(t *testing.T) {
	s := server(t, nntptest.WithMaxConns(1))
	s.Add("x", nntptest.EncodeBody(nntptest.Part{Name: "x", FileSize: 3, Data: []byte("abc")}))
	p := start(t, []*nntptest.Server{s}, []settings.Provider{prov(s, 2, 0)})
	if _, err := p.Fetch(context.Background(), art("x"), &memFile{}); err != nil {
		t.Fatal(err)
	}
	p.SetProviders([]settings.Provider{prov(s, 2, 0)})
	eventually(t, "the old socket closed", func() bool { return s.Conns() == 0 })
	// Stands in for the old socket the provider has not let go of yet.
	lag, err := (&net.Dialer{}).DialContext(context.Background(), "tcp", s.Addr())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = lag.Close() }()
	eventually(t, "the stand-in counted", func() bool { return s.Conns() == 1 })
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	if _, err := p.Fetch(ctx, art("x"), &memFile{}); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("fetch: %v, want a wait for the retry", err)
	}
	if until := p.Snapshot().Providers[0].BackoffUntil; !until.IsZero() {
		t.Fatalf("provider backed off until %v", until)
	}
}

// TestSetProvidersUnderLoad swaps the provider set while fetches and stats
// run in a loop. Nothing reports missing or closed.
func TestSetProvidersUnderLoad(t *testing.T) {
	a, b := server(t), server(t)
	data := random(6, 16*partSize)
	segs := a.AddFile("f.bin", data, partSize)
	b.AddFile("f.bin", data, partSize)
	sets := [][]settings.Provider{
		{prov(a, 3, 0), prov(b, 2, 1)},
		{prov(b, 4, 0)},
		{prov(a, 2, 0)},
	}
	p := start(t, []*nntptest.Server{a, b}, sets[0])
	done := make(chan struct{})
	var wg sync.WaitGroup
	for w := range 8 {
		wg.Go(func() {
			for i := 0; ; i++ {
				select {
				case <-done:
					return
				default:
				}
				sg := segs[(w+i)%len(segs)]
				var err error
				if w%2 == 0 {
					_, err = p.Fetch(context.Background(), art(sg.MsgID), &memFile{})
				} else {
					err = p.Stat(context.Background(), art(sg.MsgID))
				}
				if err != nil {
					t.Errorf("%s: %v", sg.MsgID, err)
				}
			}
		})
	}
	for i := range 30 {
		time.Sleep(5 * time.Millisecond)
		p.SetProviders(sets[i%len(sets)])
	}
	close(done)
	wg.Wait()
}
