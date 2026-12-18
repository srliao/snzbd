package metrics

import (
	"errors"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"github.com/prometheus/client_golang/prometheus/testutil/promlint"
	dto "github.com/prometheus/client_model/go"
)

var providers = []string{"news.example", "block.example"}

// allowed is every label value design section 9 and risks.md permit, plus
// "unknown" for an enum value outside its table.
var allowed = map[string][]string{
	"provider":  providers,
	"result":    {"ok", "error", "auth_error", "bad_request"},
	"outcome":   {"served", "missing", "timeout", "auth", "crc", "network", "other", "unknown"},
	"kind":      {"first_try", "backfill"},
	"reason":    {"no_work", "paused", "provider_backoff", "backfill", "buffer_wait", "conns_saturated", "user", "disk_full", "storage_error", "no_provider", "unknown"},
	"stage":     {"idle", "verifying", "repairing", "extracting"},
	"op":        {"write", "sync", "close", "rename", "statfs", "unknown"},
	"errno":     {"EIO", "ENOSPC", "EDQUOT", "ESTALE", "EXDEV", "EACCES", "EPERM", "EROFS", "ENOENT", "EEXIST", "ETIMEDOUT", "EINTR", "none", "other"},
	"tool":      {"par2", "unrar", "7zz", "unknown"},
	"exit_code": {"0", "1", "2", "255", "signal", "other"},
	"mode":      {"addfile", "queue", "queue_delete", "history", "history_delete", "version", "get_config", "fullstatus", "other", "unknown"},
}

func exercise(m *Set) {
	for _, p := range providers {
		m.ConnState(p, 20, 18, 12)
		m.Dial(p, DialOK)
		m.Dial(p, DialAuthError)
		m.Backoff(p, true)
		m.Backoff(p, false)
		m.ArticleOutcome(p, OutcomeServed)
		m.ArticleOutcome(p, OutcomeCRC)
		m.ArticleOutcome(p, Outcome(200))
		m.ObserveArticle(Article{Provider: p, Bytes: 716800, FirstByte: 40 * time.Millisecond, Total: 120 * time.Millisecond, Decode: 300 * time.Microsecond, Write: 2 * time.Millisecond, BufferWait: time.Millisecond})
		m.ProviderSlots(p, 30, 5)
	}
	m.OversizeArticle()
	m.BufferPool(30, 72)
	m.IdleSeconds(IdleBufferWait, 1500*time.Millisecond)
	m.IdleSeconds(IdleReason(99), time.Second)
	m.InFlight(35, 40)
	m.ActiveJobs(2)
	m.Paused(PauseDiskFull, true)
	m.PostprocSlot(StageRepairing)
	m.CheckpointSync(8 * time.Millisecond)
	m.StorageError(OpWrite, &fs.PathError{Op: "write", Path: "/x", Err: syscall.ESTALE})
	m.StorageError(OpRename, &os.LinkError{Op: "rename", Old: "a", New: "b", Err: syscall.EXDEV})
	m.StorageError(OpSync, syscall.Errno(0x7e))
	m.StorageError(OpClose, errors.New("not an errno"))
	m.StorageError(StorageOp(9), syscall.EIO)
	m.PublishFixes(3)
	m.ToolRun(ToolPar2, 0, 40*time.Second)
	m.ToolRun(ToolUnrar, 255, time.Second)
	m.ToolRun(Tool7zz, -1, time.Second)
	m.ToolRun(Tool(7), 300, time.Second)
	m.SABCall(SABAddFile, SABOK)
	m.SABCall(SABQueueDelete, SABAuthError)
	m.SABCall(SABMode(50), SABBadRequest)
}

func setup(t *testing.T) (*prometheus.Registry, string) {
	t.Helper()
	reg := prometheus.NewRegistry()
	exercise(New(reg))
	srv := httptest.NewServer(promhttp.HandlerFor(reg, promhttp.HandlerOpts{}))
	t.Cleanup(srv.Close)
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(resp.Body)
	if cerr := resp.Body.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		t.Fatal(err)
	}
	return reg, string(body)
}

func ours(t *testing.T, reg *prometheus.Registry) []*dto.MetricFamily {
	t.Helper()
	mfs, err := reg.Gather()
	if err != nil {
		t.Fatal(err)
	}
	return slices.DeleteFunc(mfs, func(mf *dto.MetricFamily) bool {
		return strings.HasPrefix(mf.GetName(), "go_") || strings.HasPrefix(mf.GetName(), "process_")
	})
}

func TestScrapeLintsClean(t *testing.T) {
	_, body := setup(t)
	problems, err := promlint.New(strings.NewReader(body)).Lint()
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range problems {
		t.Errorf("%s: %s", p.Metric, p.Text)
	}
	for _, want := range []string{"snzbd_articles_total", "go_goroutines", "process_cpu_seconds_total"} {
		if !strings.Contains(body, "\n"+want) {
			t.Errorf("scrape lacks %s", want)
		}
	}
}

func TestNamesAndSuffixes(t *testing.T) {
	reg, _ := setup(t)
	for _, mf := range ours(t, reg) {
		n := mf.GetName()
		if !strings.HasPrefix(n, "snzbd_") {
			t.Errorf("%s: no snzbd_ prefix", n)
		}
		switch mf.GetType() {
		case dto.MetricType_COUNTER:
			if !strings.HasSuffix(n, "_total") {
				t.Errorf("counter %s: no _total suffix", n)
			}
		case dto.MetricType_HISTOGRAM:
			if !strings.HasSuffix(n, "_seconds") {
				t.Errorf("histogram %s: no _seconds suffix", n)
			}
		}
		if strings.Contains(n, "bytes") && !strings.HasSuffix(strings.TrimSuffix(n, "_total"), "_bytes") {
			t.Errorf("%s: bytes not the unit suffix", n)
		}
	}
}

func TestLabelValuesFromFixedSets(t *testing.T) {
	reg, _ := setup(t)
	for _, mf := range ours(t, reg) {
		for _, m := range mf.GetMetric() {
			for _, lp := range m.GetLabel() {
				set, ok := allowed[lp.GetName()]
				if !ok {
					t.Errorf("%s: label %q has no fixed set", mf.GetName(), lp.GetName())
					continue
				}
				if !slices.Contains(set, lp.GetValue()) {
					t.Errorf("%s: %s=%q outside its set", mf.GetName(), lp.GetName(), lp.GetValue())
				}
			}
		}
	}
}

func TestValues(t *testing.T) {
	reg, _ := setup(t)
	got := map[string]float64{}
	for _, mf := range ours(t, reg) {
		for _, m := range mf.GetMetric() {
			var labels []string
			for _, lp := range m.GetLabel() {
				labels = append(labels, lp.GetName()+"="+lp.GetValue())
			}
			key := mf.GetName() + "{" + strings.Join(labels, ",") + "}"
			switch mf.GetType() {
			case dto.MetricType_COUNTER:
				got[key] = m.GetCounter().GetValue()
			case dto.MetricType_GAUGE:
				got[key] = m.GetGauge().GetValue()
			case dto.MetricType_HISTOGRAM:
				got[key] = float64(m.GetHistogram().GetSampleCount())
			}
		}
	}
	tests := []struct {
		series string
		want   float64
	}{
		{"snzbd_provider_connections_busy{provider=news.example}", 12},
		{"snzbd_provider_dials_total{provider=news.example,result=auth_error}", 1},
		{"snzbd_provider_backoffs_total{provider=news.example}", 1},
		{"snzbd_provider_backoff{provider=news.example}", 0},
		{"snzbd_articles_total{outcome=crc,provider=block.example}", 1},
		{"snzbd_articles_total{outcome=unknown,provider=block.example}", 1},
		{"snzbd_provider_received_bytes_total{provider=news.example}", 716800},
		{"snzbd_article_write_seconds{}", 2},
		{"snzbd_article_fetch_seconds{provider=news.example}", 1},
		{"snzbd_oversize_articles_total{}", 1},
		{"snzbd_buffers_in_use{}", 30},
		{"snzbd_idle_seconds_total{reason=buffer_wait}", 1.5},
		{"snzbd_idle_seconds_total{reason=no_work}", 0},
		{"snzbd_idle_seconds_total{reason=unknown}", 1},
		{"snzbd_inflight_capacity{}", 40},
		{"snzbd_inflight_slots{kind=backfill,provider=news.example}", 5},
		{"snzbd_active_jobs{}", 2},
		{"snzbd_queue_paused{reason=disk_full}", 1},
		{"snzbd_queue_paused{reason=user}", 0},
		{"snzbd_postproc_slot{stage=repairing}", 1},
		{"snzbd_postproc_slot{stage=idle}", 0},
		{"snzbd_checkpoint_sync_seconds{}", 1},
		{"snzbd_storage_errors_total{errno=ESTALE,op=write}", 1},
		{"snzbd_storage_errors_total{errno=EXDEV,op=rename}", 1},
		{"snzbd_storage_errors_total{errno=other,op=sync}", 1},
		{"snzbd_storage_errors_total{errno=none,op=close}", 1},
		{"snzbd_storage_errors_total{errno=EIO,op=unknown}", 1},
		{"snzbd_publish_fixes_total{}", 3},
		{"snzbd_tool_runs_total{exit_code=255,tool=unrar}", 1},
		{"snzbd_tool_runs_total{exit_code=signal,tool=7zz}", 1},
		{"snzbd_tool_runs_total{exit_code=other,tool=unknown}", 1},
		{"snzbd_tool_run_seconds{tool=par2}", 1},
		{"snzbd_sabnzbd_requests_total{mode=queue_delete,result=auth_error}", 1},
		{"snzbd_sabnzbd_requests_total{mode=unknown,result=bad_request}", 1},
	}
	for _, tt := range tests {
		v, ok := got[tt.series]
		if !ok {
			t.Errorf("%s: missing", tt.series)
			continue
		}
		if v != tt.want {
			t.Errorf("%s = %v, want %v", tt.series, v, tt.want)
		}
	}
	if v := got["snzbd_last_write_timestamp_seconds{}"]; time.Since(time.Unix(int64(v), 0)) > time.Minute {
		t.Errorf("last write timestamp %v is not recent", v)
	}
}

func TestForgetProvider(t *testing.T) {
	reg := prometheus.NewRegistry()
	m := New(reg)
	exercise(m)
	gone := providers[0]
	m.ForgetProvider(gone)
	if seriesFor(t, reg, gone) != 0 {
		t.Errorf("%s still has series", gone)
	}
	if seriesFor(t, reg, providers[1]) == 0 {
		t.Error("the other provider's series went too")
	}

	// A request served before the change can finish after it.
	m.Dial(gone, DialOK)
	m.Backoff(gone, true)
	m.ArticleOutcome(gone, OutcomeServed)
	m.ObserveArticle(Article{Provider: gone, Bytes: 1})
	m.ProviderSlots(gone, 1, 1)
	if n := seriesFor(t, reg, gone); n != 0 {
		t.Errorf("late recordings brought back %d series for %s", n, gone)
	}

	m.ConnState(gone, 1, 0, 0)
	m.ArticleOutcome(gone, OutcomeServed)
	if seriesFor(t, reg, gone) == 0 {
		t.Errorf("%s configured again records nothing", gone)
	}
}

func seriesFor(t *testing.T, reg *prometheus.Registry, provider string) int {
	t.Helper()
	n := 0
	for _, mf := range ours(t, reg) {
		for _, s := range mf.GetMetric() {
			for _, l := range s.GetLabel() {
				if l.GetName() == "provider" && l.GetValue() == provider {
					n++
				}
			}
		}
	}
	return n
}
