package sched

import (
	"context"
	"fmt"
	"io"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/srliao/snzbd/internal/core/article"
	"github.com/srliao/snzbd/internal/core/job"
	"github.com/srliao/snzbd/internal/core/nzb"
	"github.com/srliao/snzbd/internal/metrics"
)

// instant answers every Fetch at once, so a run measures only scheduling.
type instant struct{ fetches *atomic.Int64 }

func (i instant) Fetch(context.Context, article.Article, io.WriterAt) (article.Result, error) {
	i.fetches.Add(1)
	return article.Result{CRCOK: true, Attempts: []article.Attempt{{Provider: "p1", Kind: article.KindServed}}}, nil
}
func (instant) Stat(context.Context, article.Article) error { return nil }
func (instant) Capacity() int                                { return 80 }

type nopFiles struct{}

type nopFile struct{}

func (nopFile) ReadAt(p []byte, _ int64) (int, error)  { return len(p), nil }
func (nopFile) WriteAt(p []byte, _ int64) (int, error) { return len(p), nil }

func (nopFiles) Open(int) (interface {
	io.ReaderAt
	io.WriterAt
}, error) {
	return nopFile{}, nil
}
func (nopFiles) Done(int) error { return nil }

const (
	benchJobs     = 50
	benchArticles = 10_000
)

// BenchmarkSchedule admits 50 jobs of 200 articles the way the engine's queue
// loop does and reports the wall time per article. The plan's bar is 20 µs.
func BenchmarkSchedule(b *testing.B) {
	works := make([]Work, benchJobs)
	for j := range works {
		f := nzb.File{Name: fmt.Sprintf("j%d.bin", j)}
		for k := range benchArticles / benchJobs {
			f.Segments = append(f.Segments, nzb.Segment{Number: k + 1, Bytes: 700_000, MessageID: fmt.Sprintf("%d.%d@b", j, k)})
		}
		works[j] = Work{ID: job.ID(fmt.Sprint("j", j)), NZB: nzb.NZB{Files: []nzb.File{f}}, Files: nopFiles{}}
	}
	ctx := context.Background()
	var total time.Duration
	for b.Loop() {
		var fetches atomic.Int64
		s := New(instant{&fetches}, metrics.New(prometheus.NewRegistry()))
		start := time.Now()
		var wg sync.WaitGroup
		for _, w := range works {
			if err := s.WaitForWork(ctx); err != nil {
				b.Fatal(err)
			}
			wg.Go(func() {
				if o := s.Download(ctx, w); o.Reason != "" || o.Interrupted != nil {
					b.Errorf("outcome %+v", o)
				}
			})
		}
		wg.Wait()
		total += time.Since(start)
		if n := fetches.Load(); n != benchArticles {
			b.Fatalf("%d fetches, want %d", n, benchArticles)
		}
	}
	perArticle := total / time.Duration(b.N*benchArticles)
	b.ReportMetric(float64(perArticle.Nanoseconds())/1000, "µs/article")
	if perArticle > 20*time.Microsecond {
		b.Errorf("scheduling overhead %v per article, over the 20 µs bar", perArticle)
	}
}
