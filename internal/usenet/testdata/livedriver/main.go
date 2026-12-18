// Live driver for the pool PR, run by hand: downloads every segment of an
// NZB through usenet.Pool from fakenntp providers, holding in flight what
// Capacity allows, and reports throughput, peak heap and the pool snapshot.
package main

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"encoding/xml"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"runtime"
	rtmetrics "runtime/metrics"
	"runtime/pprof"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/srliao/snzbd/internal/core/article"
	"github.com/srliao/snzbd/internal/core/settings"
	"github.com/srliao/snzbd/internal/metrics"
	"github.com/srliao/snzbd/internal/usenet"
)

type provs []settings.Provider

func (p *provs) String() string { return fmt.Sprint(*p) }

// Set parses host:port,conns,group.
func (p *provs) Set(v string) error {
	parts := strings.Split(v, ",")
	if len(parts) != 3 {
		return fmt.Errorf("want host:port,conns,group, got %q", v)
	}
	host, port, err := net.SplitHostPort(parts[0])
	if err != nil {
		return err
	}
	pr := settings.DefaultProvider()
	pr.Host = host
	if pr.Port, err = strconv.Atoi(port); err != nil {
		return err
	}
	if pr.Connections, err = strconv.Atoi(parts[1]); err != nil {
		return err
	}
	if pr.Group, err = strconv.Atoi(parts[2]); err != nil {
		return err
	}
	*p = append(*p, pr)
	return nil
}

type discard struct{}

func (discard) WriteAt(p []byte, _ int64) (int, error) { return len(p), nil }

func main() {
	var ps provs
	flag.Var(&ps, "p", "provider host:port,conns,group (repeat)")
	nzbPath := flag.String("nzb", "", "NZB written by fakenntp")
	cas := flag.String("ca", "", "comma-separated server certificate PEM files")
	out := flag.String("out", "", "output directory; empty writes nowhere")
	depth := flag.Int("depth", 4, "pipeline depth per connection")
	repeat := flag.Int("repeat", 1, "fetch the NZB this many times")
	cpuprofile := flag.String("cpuprofile", "", "write a CPU profile here")
	memprofile := flag.String("memprofile", "", "write an allocation profile here")
	gcSample := flag.Bool("gcsample", false, "run a GC before each heap sample, so the peak is live memory")
	flag.Parse()
	if *cpuprofile != "" {
		f, err := os.Create(*cpuprofile)
		must(err)
		must(pprof.StartCPUProfile(f))
		defer pprof.StopCPUProfile()
	}

	var doc struct {
		Files []struct {
			Segments []struct {
				ID string `xml:",chardata"`
			} `xml:"segments>segment"`
		} `xml:"file"`
	}
	raw, err := os.ReadFile(*nzbPath)
	must(err)
	must(xml.Unmarshal(raw, &doc))
	roots := x509.NewCertPool()
	for _, f := range strings.Split(*cas, ",") {
		pem, err := os.ReadFile(f)
		must(err)
		roots.AppendCertsFromPEM(pem)
	}
	conns := 0
	for i := range ps {
		ps[i].PipelineDepth = *depth
		conns += ps[i].Connections
	}

	pool := usenet.New(metrics.New(prometheus.NewRegistry()), slog.New(slog.NewTextHandler(os.Stderr, nil)), usenet.WithRootCAs(roots))
	pool.SetProviders(ps)
	ctx, stop := context.WithCancel(context.Background())
	ran := make(chan struct{})
	go func() { _ = pool.Run(ctx); close(ran) }()

	// HeapInuse includes garbage not yet collected, so its peak follows GC
	// pacing; /gc/heap/live is what the last GC found reachable.
	var peak, peakLive atomic.Uint64
	sampled := make(chan struct{})
	go func() {
		defer close(sampled)
		var ms runtime.MemStats
		live := []rtmetrics.Sample{{Name: "/gc/heap/live:bytes"}}
		for {
			if *gcSample {
				runtime.GC()
			}
			runtime.ReadMemStats(&ms)
			if ms.HeapInuse > peak.Load() {
				peak.Store(ms.HeapInuse)
			}
			rtmetrics.Read(live)
			if v := live[0].Value.Uint64(); v > peakLive.Load() {
				peakLive.Store(v)
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(50 * time.Millisecond):
			}
		}
	}()

	var (
		mu       sync.Mutex
		cond     = sync.NewCond(&mu)
		inflight int
		wg       sync.WaitGroup
		bytes    atomic.Int64
		missing  atomic.Int64
		failed   atomic.Int64
	)
	base := strings.TrimSuffix(filepath.Base(*nzbPath), ".nzb")
	start := time.Now()
	for r := range *repeat {
		for fi, f := range doc.Files {
			var w io.WriterAt = discard{}
			var file *os.File
			if *out != "" {
				file, err = os.Create(filepath.Join(*out, fmt.Sprintf("%s.%d.%d", base, r, fi)))
				must(err)
				w = file
			}
			var fwg sync.WaitGroup
			for _, s := range f.Segments {
				mu.Lock()
				for inflight >= max(pool.Capacity(), 1) {
					cond.Wait()
				}
				inflight++
				mu.Unlock()
				wg.Add(1)
				fwg.Add(1)
				go func() {
					defer wg.Done()
					defer fwg.Done()
					res, err := pool.Fetch(context.Background(), article.Article{MessageID: s.ID}, w)
					switch {
					case errors.Is(err, article.ErrMissing):
						missing.Add(1)
					case err != nil:
						failed.Add(1)
						log.Printf("%s: %v", s.ID, err)
					case !res.CRCOK:
						failed.Add(1)
						log.Printf("%s: CRC mismatch", s.ID)
					default:
						bytes.Add(res.Bytes)
					}
					mu.Lock()
					inflight--
					cond.Signal()
					mu.Unlock()
				}()
			}
			if file != nil {
				go func() { fwg.Wait(); must(file.Close()) }()
			}
		}
	}
	wg.Wait()
	elapsed := time.Since(start)
	snap := pool.Snapshot()
	stop()
	<-ran
	<-sampled
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	after := ms.HeapInuse
	runtime.GC()
	runtime.ReadMemStats(&ms)
	if *memprofile != "" {
		f, err := os.Create(*memprofile)
		must(err)
		must(pprof.Lookup("allocs").WriteTo(f, 0))
		must(f.Close())
	}
	js, _ := json.MarshalIndent(snap, "", "  ")
	fmt.Printf("snapshot %s\n", js)
	mib := func(b uint64) float64 { return float64(b) / (1 << 20) }
	fmt.Printf("segments=%d bytes=%d missing=%d failed=%d elapsed=%.2fs MB/s=%.0f\n",
		len(doc.Files[0].Segments)*len(doc.Files)**repeat, bytes.Load(), missing.Load(), failed.Load(), elapsed.Seconds(), float64(bytes.Load())/1e6/elapsed.Seconds())
	fmt.Printf("heap_inuse_peak_mib=%.1f heap_live_peak_mib=%.1f heap_inuse_after_mib=%.1f heap_inuse_after_gc_mib=%.1f gc_cycles=%d bound_mib=%d conns=%d\n",
		mib(peak.Load()), mib(peakLive.Load()), mib(after), mib(ms.HeapInuse), ms.NumGC, conns+32+32, conns)
	if failed.Load() > 0 || missing.Load() > 0 {
		log.Fatal("download incomplete")
	}
}

func must(err error) {
	if err != nil {
		log.Fatal(err)
	}
}
