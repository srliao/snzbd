//go:build e2e

package e2e

import (
	"flag"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

var (
	perf      = flag.Bool("perf", false, "run the 5 GiB download perf box")
	perfLimit = flag.String("gomemlimit", "", "GOMEMLIMIT for snzbd in the perf box; empty leaves it unset")
)

// TestPerf downloads 5 GiB from fakenntp on localhost over 40 connections
// and fails below 310 MB/s or above 300 MiB peak RSS. The disk on a dev box
// may not hold 5 GiB, so the 5 GiB is 20 jobs of one shared 256 MiB file
// plus a per-job tag file that gives each job its own NZB key; each job is
// deleted with its files as soon as it completes.
func TestPerf(t *testing.T) {
	if !*perf {
		t.Skip("run with -perf")
	}
	const (
		jobs    = 20
		bigSize = 256 << 20
		conns   = 40
	)
	work := t.TempDir()
	src := filepath.Join(work, "src")
	if err := os.MkdirAll(src, 0o755); err != nil {
		t.Fatal(err)
	}
	big := random(t, bigSize)
	if err := os.WriteFile(filepath.Join(src, "big.bin"), big, 0o644); err != nil {
		t.Fatal(err)
	}
	for i := range jobs {
		if err := os.WriteFile(filepath.Join(src, fmt.Sprintf("tag%02d.nfo", i)), []byte(fmt.Sprintf("job %d\n", i)), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	pv := startProvider(t, work, src, "-part", "716800")
	var env []string
	if *perfLimit != "" {
		env = append(env, "GOMEMLIMIT="+*perfLimit)
	}
	n := startNode(t, work, pv, conns, env...)

	nzbs := make([][]byte, jobs)
	for i := range nzbs {
		nzbs[i] = release(t, src, []string{"big.bin", fmt.Sprintf("tag%02d.nfo", i)}, nil)
	}
	start := time.Now()
	pending := map[string]bool{}
	for i, nzb := range nzbs {
		pending[n.addFile(fmt.Sprintf("Perf.Job.%02d", i), nzb)] = true
	}
	var (
		peakConns int
		last      string
	)
	for len(pending) > 0 {
		if time.Since(start) > 5*time.Minute {
			t.Fatalf("%d jobs not done after 5 minutes", len(pending))
		}
		for _, s := range n.history() {
			if !pending[s.NzoID] {
				continue
			}
			switch s.Status {
			case "Completed":
				delete(pending, s.NzoID)
				// The last job stays, so its file can be checked after the clock stops.
				if len(pending) == 0 {
					last = s.Storage
				} else {
					n.sab(url.Values{"mode": {"history"}, "name": {"delete"}, "value": {s.NzoID}, "del_files": {"1"}}, nil)
				}
			case "Failed":
				t.Fatalf("job %s failed: %+v", s.NzoID, s)
			}
		}
		peakConns = max(peakConns, len(n.diagnostics().Providers[0].Conns))
		time.Sleep(20 * time.Millisecond)
	}
	elapsed := time.Since(start)

	requireSame(t, filepath.Join(last, "big.bin"), big)
	for _, line := range strings.Split(string(get(t, n.base+"/metrics")), "\n") {
		for _, p := range []string{"snzbd_articles_total{", "snzbd_provider_received_bytes_total{", "snzbd_idle_seconds_total{", "snzbd_provider_dials_total{", "snzbd_provider_backoffs_total{"} {
			if strings.HasPrefix(line, p) {
				t.Log(line)
			}
		}
	}

	n.stop(syscall.SIGTERM)
	pv.proc.stop(t, syscall.SIGTERM)
	rss, cpu := n.proc.usage()
	_, fakeCPU := pv.proc.usage()
	bytes := float64(jobs * bigSize)
	gib := bytes / (1 << 30)
	mbps := bytes / elapsed.Seconds() / 1e6
	t.Logf("perf: %.2f GiB in %v over %d connections (peak %d open): %.0f MB/s; snzbd peak RSS %.0f MiB, CPU %.2f s/GiB; fakenntp CPU %.2f s/GiB; GOMEMLIMIT=%q",
		gib, elapsed.Round(time.Millisecond), conns, peakConns, mbps, float64(rss)/(1<<20), cpu.Seconds()/gib, fakeCPU.Seconds()/gib, *perfLimit)
	if mbps < 310 {
		t.Errorf("%.0f MB/s is below 310 MB/s", mbps)
	}
	if rss > 300<<20 {
		t.Errorf("peak RSS %.0f MiB is above 300 MiB", float64(rss)/(1<<20))
	}
}
