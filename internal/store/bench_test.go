package store

import (
	"fmt"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/srliao/snzbd/internal/core/job"
)

// BenchmarkSaveProgress is one checkpoint of 50 downloading jobs, each with
// a 1,000-article bitmap over 20 files. It reports p50 and p99 per
// checkpoint; the budget is p99 <= 50 ms.
func BenchmarkSaveProgress(b *testing.B) {
	s, err := Open(b.Context(), filepath.Join(b.TempDir(), "state.db"))
	if err != nil {
		b.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	for i := range crashJobs {
		j := newJob(fmt.Sprintf("job-%02d", i), fmt.Sprintf("k%d", i))
		if _, _, err := s.InsertJobIfNew(b.Context(), j, nil); err != nil {
			b.Fatal(err)
		}
		from := j.State
		j.State = job.Downloading
		if err := s.UpdateState(b.Context(), from, j); err != nil {
			b.Fatal(err)
		}
	}
	var took []time.Duration
	round := uint64(0)
	for b.Loop() {
		round++
		batch := crashBatch(round)
		start := time.Now()
		rejected, err := s.SaveProgress(b.Context(), batch)
		took = append(took, time.Since(start))
		if err != nil || len(rejected) != 0 {
			b.Fatal(rejected, err)
		}
	}
	slices.Sort(took)
	at := func(q float64) float64 { return float64(took[int(q*float64(len(took)-1))]) / 1e6 }
	b.ReportMetric(at(0.50), "p50-ms")
	b.ReportMetric(at(0.99), "p99-ms")
}
