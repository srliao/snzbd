package engine

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/srliao/snzbd/internal/core/job"
	"github.com/srliao/snzbd/internal/core/settings"
	"github.com/srliao/snzbd/internal/engine/enginetest"
	"github.com/srliao/snzbd/internal/metrics"
	"github.com/srliao/snzbd/internal/usenet"
	"github.com/srliao/snzbd/internal/usenet/nntptest"
)

func TestProviderChangeAppliesAtOnce(t *testing.T) {
	h := newHarness(t)
	h.e.watchEvery = time.Hour
	if sets := h.pool.ProviderSets(); len(sets) != 1 || len(sets[0]) != 0 {
		t.Fatalf("provider sets at startup: %v", sets)
	}
	h.pool.SetNoProvider(true)
	h.start()
	id := h.add(h.pool.Post(segSize, enginetest.File{Name: "a.bin", Data: data(1500, 21)}), "A", "tv")
	h.eventually("no_provider", func() bool {
		return slices.Contains(h.e.Status().PauseReasons, PauseNoProvider) && h.row(id).State == job.Queued
	})
	h.pool.SetNoProvider(false)

	s := h.e.Settings()
	s.Providers = []settings.Provider{{Host: "news.example", Port: 563, Connections: 4, PipelineDepth: 2}}
	if err := h.e.UpdateSettings(t.Context(), s); err != nil {
		t.Fatal(err)
	}
	if r := h.e.Status().PauseReasons; len(r) != 0 {
		t.Fatalf("pause reasons right after the provider change: %v", r)
	}
	h.waitState(id, job.Completed)
	if sets := h.pool.ProviderSets(); len(sets) != 2 || !slices.Equal(sets[1], s.Providers) {
		t.Fatalf("provider sets: %v", sets)
	}

	s.Categories = append(s.Categories, settings.Category{Name: "movies", Folder: "films"})
	if err := h.e.UpdateSettings(t.Context(), s); err != nil {
		t.Fatal(err)
	}
	if sets := h.pool.ProviderSets(); len(sets) != 2 {
		t.Fatalf("a save with the same providers replaced them: %v", sets)
	}
}

// realPool gives h a usenet.Pool trusting s, run until the test ends.
func realPool(t *testing.T, h *harness, s *nntptest.Server) {
	t.Helper()
	p := usenet.New(metrics.New(prometheus.NewRegistry()), slog.New(slog.DiscardHandler), usenet.WithRootCAs(s.RootCAs()))
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = p.Run(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
	h.real = p
	h.open()
}

func serverProvider(s *nntptest.Server) settings.Provider {
	host, port, _ := net.SplitHostPort(s.Addr())
	n, _ := strconv.Atoi(port)
	return settings.Provider{Host: host, Port: n, Connections: 2, PipelineDepth: 2}
}

// postNZB serves data as name on s and returns its NZB.
func postNZB(s *nntptest.Server, name string, data []byte) []byte {
	var b strings.Builder
	fmt.Fprintf(&b, `<?xml version="1.0"?><nzb xmlns="http://www.newzbin.com/DTD/2003/nzb"><file poster="p" date="1700000000" subject="&quot;%s&quot; yEnc"><groups><group>alt.binaries.test</group></groups><segments>`, name)
	for i, sg := range s.AddFile(name, data, segSize) {
		fmt.Fprintf(&b, `<segment bytes="%d" number="%d">%s</segment>`, sg.Bytes, i+1, sg.MsgID)
	}
	b.WriteString(`</segments></file></nzb>`)
	return []byte(b.String())
}

func TestAddedProviderResumesQueue(t *testing.T) {
	h := newHarness(t)
	s, err := nntptest.New()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	realPool(t, h, s)
	h.e.watchEvery = time.Hour
	h.start()
	id := h.add(postNZB(s, "a.bin", data(5000, 22)), "A", "tv")
	h.eventually("no_provider", func() bool { return slices.Contains(h.e.Status().PauseReasons, PauseNoProvider) })

	set := h.e.Settings()
	set.Providers = []settings.Provider{serverProvider(s)}
	if err := h.e.UpdateSettings(t.Context(), set); err != nil {
		t.Fatal(err)
	}
	h.waitState(id, job.Completed)

	open := s.Conns()
	if open == 0 {
		t.Fatal("no connection open after the download")
	}
	if err := h.e.UpdateSettings(t.Context(), h.e.Settings()); err != nil {
		t.Fatal(err)
	}
	// A swap closes every socket and dials none until asked.
	time.Sleep(200 * time.Millisecond)
	if got := s.Conns(); got != open {
		t.Fatalf("an unchanged save left %d of %d connections", got, open)
	}
}

func TestFixedCredentialsResume(t *testing.T) {
	h := newHarness(t)
	s, err := nntptest.New(nntptest.WithAuth("u", "right"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	pv := serverProvider(s)
	pv.User, pv.Password = "u", "wrong"
	set := h.e.Settings()
	set.Providers = []settings.Provider{pv}
	if err := h.st.SaveSettings(t.Context(), set); err != nil {
		t.Fatal(err)
	}
	realPool(t, h, s)
	h.e.watchEvery = time.Hour
	h.start()
	id := h.add(postNZB(s, "a.bin", data(5000, 23)), "A", "tv")
	h.eventually("no_provider", func() bool { return slices.Contains(h.e.Status().PauseReasons, PauseNoProvider) })

	set.Providers[0].Password = "right"
	if err := h.e.UpdateSettings(t.Context(), set); err != nil {
		t.Fatal(err)
	}
	h.waitState(id, job.Completed)
}
