// Package metrics owns every Prometheus series snzbd exports. Callers use
// typed methods; label values come only from the enums in labels.go and the
// configured provider names.
package metrics

import (
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
)

const ns = "snzbd"

// Article is what one served article cost. Every duration is observed, zero
// included: a zero BufferWait means no wait. Write is zero only when nothing
// was written, and then it is skipped.
type Article struct {
	Provider   string
	Bytes      int
	FirstByte  time.Duration
	Total      time.Duration
	Decode     time.Duration
	Write      time.Duration
	BufferWait time.Duration
}

// Set is the one handle to snzbd's metrics.
type Set struct {
	connsConfigured *prometheus.GaugeVec
	connsOpen       *prometheus.GaugeVec
	connsBusy       *prometheus.GaugeVec
	backoff         *prometheus.GaugeVec
	backoffs        *prometheus.CounterVec
	dials           *prometheus.CounterVec

	articles   *prometheus.CounterVec
	bytes      *prometheus.CounterVec
	firstByte  *prometheus.HistogramVec
	fetch      *prometheus.HistogramVec
	decode     prometheus.Histogram
	write      prometheus.Histogram
	bufferWait prometheus.Histogram
	lastWrite  prometheus.Gauge
	oversize   prometheus.Counter

	buffersInUse prometheus.Gauge
	buffers      prometheus.Gauge

	idle        *prometheus.CounterVec
	inFlight    prometheus.Gauge
	capacity    prometheus.Gauge
	slots       *prometheus.GaugeVec
	activeJobs  prometheus.Gauge
	paused      *prometheus.GaugeVec
	postproc    *prometheus.GaugeVec
	checkpoint  prometheus.Histogram
	storageErrs *prometheus.CounterVec
	publishFix  prometheus.Counter

	toolRuns *prometheus.CounterVec
	toolTime *prometheus.HistogramVec

	sabCalls *prometheus.CounterVec

	// gone holds providers forgotten and not configured since; their late
	// recordings are dropped so the deleted series stay deleted.
	gone sync.Map
}

// New registers every series, plus the Go runtime and process collectors, on
// reg. It panics if reg already holds any of them.
func New(reg prometheus.Registerer) *Set {
	gauge := func(n, help string) prometheus.Gauge {
		return prometheus.NewGauge(prometheus.GaugeOpts{Namespace: ns, Name: n, Help: help})
	}
	gaugeVec := func(n, help string, labels ...string) *prometheus.GaugeVec {
		return prometheus.NewGaugeVec(prometheus.GaugeOpts{Namespace: ns, Name: n, Help: help}, labels)
	}
	counter := func(n, help string) prometheus.Counter {
		return prometheus.NewCounter(prometheus.CounterOpts{Namespace: ns, Name: n, Help: help})
	}
	counterVec := func(n, help string, labels ...string) *prometheus.CounterVec {
		return prometheus.NewCounterVec(prometheus.CounterOpts{Namespace: ns, Name: n, Help: help}, labels)
	}
	hist := func(n, help string, b []float64) prometheus.Histogram {
		return prometheus.NewHistogram(prometheus.HistogramOpts{Namespace: ns, Name: n, Help: help, Buckets: b})
	}
	histVec := func(n, help string, b []float64, labels ...string) *prometheus.HistogramVec {
		return prometheus.NewHistogramVec(prometheus.HistogramOpts{Namespace: ns, Name: n, Help: help, Buckets: b}, labels)
	}
	// 100µs to ~13s covers a local write and an NFS hard-mount stall.
	fast := prometheus.ExponentialBuckets(0.0001, 4, 9)

	s := &Set{
		connsConfigured: gaugeVec("provider_connections_configured", "Connections configured per provider.", "provider"),
		connsOpen:       gaugeVec("provider_connections_open", "Connections open per provider.", "provider"),
		connsBusy:       gaugeVec("provider_connections_busy", "Connections with a request in flight per provider.", "provider"),
		backoff:         gaugeVec("provider_backoff", "1 while the provider is in backoff.", "provider"),
		backoffs:        counterVec("provider_backoffs_total", "Times the provider entered backoff.", "provider"),
		dials:           counterVec("provider_dials_total", "Connection attempts by result, auth included.", "provider", "result"),

		articles:   counterVec("articles_total", "Article attempts by provider and outcome.", "provider", "outcome"),
		bytes:      counterVec("provider_received_bytes_total", "Decoded article bytes per provider.", "provider"),
		firstByte:  histVec("article_first_byte_seconds", "Time from request to the first reply byte.", prometheus.ExponentialBuckets(0.001, 3, 10), "provider"),
		fetch:      histVec("article_fetch_seconds", "Time from request to the last reply byte.", prometheus.ExponentialBuckets(0.005, 3, 10), "provider"),
		decode:     hist("article_decode_seconds", "yEnc decode time per article.", prometheus.ExponentialBuckets(0.00005, 3, 9)),
		write:      hist("article_write_seconds", "Write-at-offset time per article.", fast),
		bufferWait: hist("buffer_wait_seconds", "Time a connection waited for a free buffer.", fast),
		lastWrite:  gauge("last_write_timestamp_seconds", "Unix time of the last successful article write."),
		oversize:   counter("oversize_articles_total", "Articles larger than a pool buffer, given a one-off allocation."),

		buffersInUse: gauge("buffers_in_use", "Pool buffers held by a connection."),
		buffers:      gauge("buffers", "Pool buffers in total."),

		idle:        counterVec("idle_seconds_total", "Seconds the link was not full, by reason.", "reason"),
		inFlight:    gauge("inflight_articles", "Articles in flight across all jobs."),
		capacity:    gauge("inflight_capacity", "The in-flight budget from the pool's capacity."),
		slots:       gaugeVec("inflight_slots", "In-flight slots held per provider, first try vs backfill.", "provider", "kind"),
		activeJobs:  gauge("active_jobs", "Jobs downloading."),
		paused:      gaugeVec("queue_paused", "1 while the pause reason is set.", "reason"),
		postproc:    gaugeVec("postproc_slot", "1 for the post-processing slot's current stage.", "stage"),
		checkpoint:  hist("checkpoint_sync_seconds", "Checkpoint fsync time.", prometheus.ExponentialBuckets(0.001, 4, 9)),
		storageErrs: counterVec("storage_errors_total", "Filesystem errors by operation and errno.", "op", "errno"),
		publishFix:  counter("publish_fixes_total", "Entries Publish had to fix for group or mode."),

		toolRuns: counterVec("tool_runs_total", "Tool runs by tool and exit code.", "tool", "exit_code"),
		toolTime: histVec("tool_run_seconds", "Tool run time.", prometheus.ExponentialBuckets(0.5, 4, 9), "tool"),

		sabCalls: counterVec("sabnzbd_requests_total", "SABnzbd API calls by mode and result.", "mode", "result"),
	}
	reg.MustRegister(
		collectors.NewGoCollector(),
		collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}),
		s.connsConfigured, s.connsOpen, s.connsBusy, s.backoff, s.backoffs, s.dials,
		s.articles, s.bytes, s.firstByte, s.fetch, s.decode, s.write, s.bufferWait, s.lastWrite, s.oversize,
		s.buffersInUse, s.buffers,
		s.idle, s.inFlight, s.capacity, s.slots, s.activeJobs, s.paused, s.postproc, s.checkpoint, s.storageErrs, s.publishFix,
		s.toolRuns, s.toolTime,
		s.sabCalls,
	)
	for _, r := range idleNames {
		s.idle.WithLabelValues(r)
	}
	for _, r := range pauseNames {
		s.paused.WithLabelValues(r)
	}
	s.PostprocSlot(StageIdle)
	return s
}

// ConnState reports a provider's connection counts. A provider reported here
// is configured, so its recordings count again.
func (s *Set) ConnState(provider string, configured, open, busy int) {
	s.gone.Delete(provider)
	s.connsConfigured.WithLabelValues(provider).Set(float64(configured))
	s.connsOpen.WithLabelValues(provider).Set(float64(open))
	s.connsBusy.WithLabelValues(provider).Set(float64(busy))
}

// ForgetProvider deletes every series of a provider no longer configured and
// drops its recordings until ConnState reports it again.
func (s *Set) ForgetProvider(provider string) {
	s.gone.Store(provider, struct{}{})
	l := prometheus.Labels{"provider": provider}
	s.connsConfigured.DeletePartialMatch(l)
	s.connsOpen.DeletePartialMatch(l)
	s.connsBusy.DeletePartialMatch(l)
	s.backoff.DeletePartialMatch(l)
	s.backoffs.DeletePartialMatch(l)
	s.dials.DeletePartialMatch(l)
	s.articles.DeletePartialMatch(l)
	s.bytes.DeletePartialMatch(l)
	s.firstByte.DeletePartialMatch(l)
	s.fetch.DeletePartialMatch(l)
	s.slots.DeletePartialMatch(l)
}

func (s *Set) forgotten(provider string) bool {
	_, ok := s.gone.Load(provider)
	return ok
}

// Dial counts one connection attempt.
func (s *Set) Dial(provider string, r DialResult) {
	if s.forgotten(provider) {
		return
	}
	s.dials.WithLabelValues(provider, r.String()).Inc()
}

// Backoff marks a provider entering (true) or leaving (false) backoff.
func (s *Set) Backoff(provider string, on bool) {
	if s.forgotten(provider) {
		return
	}
	if on {
		s.backoffs.WithLabelValues(provider).Inc()
		s.backoff.WithLabelValues(provider).Set(1)
		return
	}
	s.backoff.WithLabelValues(provider).Set(0)
}

// ArticleOutcome counts one provider's outcome for one article. An article
// tried on two providers counts twice.
func (s *Set) ArticleOutcome(provider string, o Outcome) {
	if s.forgotten(provider) {
		return
	}
	s.articles.WithLabelValues(provider, o.String()).Inc()
}

// ObserveArticle records the bytes and timings of one served article.
func (s *Set) ObserveArticle(a Article) {
	if !s.forgotten(a.Provider) {
		s.bytes.WithLabelValues(a.Provider).Add(float64(a.Bytes))
		s.firstByte.WithLabelValues(a.Provider).Observe(a.FirstByte.Seconds())
		s.fetch.WithLabelValues(a.Provider).Observe(a.Total.Seconds())
	}
	s.decode.Observe(a.Decode.Seconds())
	s.bufferWait.Observe(a.BufferWait.Seconds())
	if a.Write > 0 {
		s.write.Observe(a.Write.Seconds())
		s.lastWrite.SetToCurrentTime()
	}
}

// OversizeArticle counts an article that did not fit a pool buffer.
func (s *Set) OversizeArticle() { s.oversize.Inc() }

// BufferPool reports the buffer pool's use.
func (s *Set) BufferPool(inUse, total int) {
	s.buffersInUse.Set(float64(inUse))
	s.buffers.Set(float64(total))
}

// IdleSeconds adds time the link was not full for reason r.
func (s *Set) IdleSeconds(r IdleReason, d time.Duration) {
	s.idle.WithLabelValues(r.String()).Add(d.Seconds())
}

// InFlight reports in-flight articles against the budget.
func (s *Set) InFlight(articles, capacity int) {
	s.inFlight.Set(float64(articles))
	s.capacity.Set(float64(capacity))
}

// ProviderSlots reports the in-flight slots a provider holds.
func (s *Set) ProviderSlots(provider string, firstTry, backfill int) {
	if s.forgotten(provider) {
		return
	}
	s.slots.WithLabelValues(provider, "first_try").Set(float64(firstTry))
	s.slots.WithLabelValues(provider, "backfill").Set(float64(backfill))
}

// ActiveJobs reports the number of jobs downloading.
func (s *Set) ActiveJobs(n int) { s.activeJobs.Set(float64(n)) }

// Paused sets or clears one pause reason.
func (s *Set) Paused(r PauseReason, on bool) {
	v := 0.0
	if on {
		v = 1
	}
	s.paused.WithLabelValues(r.String()).Set(v)
}

// PostprocSlot sets the post-processing slot's current stage.
func (s *Set) PostprocSlot(st Stage) {
	cur := st.String()
	for _, n := range stageNames {
		v := 0.0
		if n == cur {
			v = 1
		}
		s.postproc.WithLabelValues(n).Set(v)
	}
}

// CheckpointSync records one checkpoint's fsync time.
func (s *Set) CheckpointSync(d time.Duration) { s.checkpoint.Observe(d.Seconds()) }

// StorageError counts a failed filesystem call by its errno.
func (s *Set) StorageError(op StorageOp, err error) {
	s.storageErrs.WithLabelValues(op.String(), errnoLabel(err)).Inc()
}

// PublishFixes adds the entries Publish fixed for group or mode.
func (s *Set) PublishFixes(n int) { s.publishFix.Add(float64(n)) }

// ToolRun counts one tool run and its time.
func (s *Set) ToolRun(t Tool, exitCode int, d time.Duration) {
	s.toolRuns.WithLabelValues(t.String(), exitCodeLabel(exitCode)).Inc()
	s.toolTime.WithLabelValues(t.String()).Observe(d.Seconds())
}

// SABCall counts one SABnzbd API call.
func (s *Set) SABCall(m SABMode, r SABResult) {
	s.sabCalls.WithLabelValues(m.String(), r.String()).Inc()
}
