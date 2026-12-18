package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"github.com/getkin/kin-openapi/openapi3"
	"github.com/getkin/kin-openapi/openapi3filter"
	"github.com/getkin/kin-openapi/routers"
	"github.com/getkin/kin-openapi/routers/legacy"
	"github.com/prometheus/client_golang/prometheus"
	"go.uber.org/goleak"

	"github.com/srliao/snzbd/internal/core/settings"
	"github.com/srliao/snzbd/internal/engine"
	"github.com/srliao/snzbd/internal/engine/enginetest"
	"github.com/srliao/snzbd/internal/metrics"
	"github.com/srliao/snzbd/internal/store"
)

func TestMain(m *testing.M) { goleak.VerifyTestMain(m) }

type harness struct {
	t     *testing.T
	root  string
	pool  *enginetest.Pool
	eng   *engine.Engine
	ready atomic.Bool
	diag  atomic.Pointer[Diagnostics]
	srv   *httptest.Server
	// api checks every response against openapi.yaml.
	api  *http.Client
	stop func()
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	root := t.TempDir()
	h := &harness{t: t, root: root, pool: enginetest.NewPool(8)}
	folders := engine.Folders{
		Incomplete: filepath.Join(root, "incomplete"),
		Staging:    filepath.Join(root, "staging"),
		Complete:   filepath.Join(root, "complete"),
	}
	if err := os.Mkdir(folders.Complete, 0o777); err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(t.Context(), filepath.Join(root, "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	set := settings.Default()
	set.APIKey = "key"
	set.Categories = append(set.Categories, settings.Category{Name: "tv", Folder: "tv"})
	if err := st.SaveSettings(t.Context(), set); err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	h.eng, err = engine.New(st, h.pool, &enginetest.Tools{}, folders, metrics.New(prometheus.NewRegistry()), log, engine.WithReady(&h.ready))
	if err != nil {
		t.Fatal(err)
	}
	h.diag.Store(&Diagnostics{IdleReason: IdleReasonNoWork})
	ui := fstest.MapFS{
		"index.html":    {Data: []byte("<!doctype html><div id=root></div>")},
		"assets/app.js": {Data: []byte("console.log(1)")},
	}
	metricsH := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "snzbd_up 1\n") })
	h.srv = httptest.NewServer(New(h.eng, ui, metricsH, func() Diagnostics { return *h.diag.Load() }, &h.ready, WithLogger(log)))
	t.Cleanup(h.srv.Close)
	h.api = &http.Client{Transport: &validating{t: t, router: specRouter(t), next: http.DefaultTransport}}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- h.eng.Run(ctx) }()
	stopped := false
	h.stop = func() {
		if !stopped {
			stopped = true
			cancel()
			if err := <-done; err != nil {
				t.Errorf("Run: %v", err)
			}
		}
	}
	t.Cleanup(h.stop)
	h.eventually("ready", h.ready.Load)
	return h
}

func specRouter(t *testing.T) routers.Router {
	t.Helper()
	doc, err := openapi3.NewLoader().LoadFromData(specJSON)
	if err != nil {
		t.Fatal(err)
	}
	if err := doc.Validate(t.Context()); err != nil {
		t.Fatalf("openapi.yaml: %v", err)
	}
	r, err := legacy.NewRouter(doc)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// validating fails the test when a response does not match openapi.yaml,
// including a status the spec does not list.
type validating struct {
	t      *testing.T
	router routers.Router
	next   http.RoundTripper
}

func (v *validating) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := v.next.RoundTrip(req)
	if err != nil {
		return nil, err
	}
	body, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if err != nil {
		return nil, err
	}
	resp.Body = io.NopCloser(bytes.NewReader(body))
	route, params, err := v.router.FindRoute(req)
	if err != nil {
		v.t.Errorf("%s %s: not in openapi.yaml: %v", req.Method, req.URL.Path, err)
		return resp, nil
	}
	in := &openapi3filter.ResponseValidationInput{
		RequestValidationInput: &openapi3filter.RequestValidationInput{Request: req, PathParams: params, Route: route},
		Status:                 resp.StatusCode,
		Header:                 resp.Header,
		Body:                   io.NopCloser(bytes.NewReader(body)),
		Options:                &openapi3filter.Options{IncludeResponseStatus: true},
	}
	if err := openapi3filter.ValidateResponse(req.Context(), in); err != nil {
		v.t.Errorf("%s %s: %d response does not match openapi.yaml: %v\n%s", req.Method, req.URL.Path, resp.StatusCode, err, body)
	}
	return resp, nil
}

func (h *harness) eventually(what string, cond func() bool) {
	h.t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			h.t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// do sends a request through the validating client and decodes a JSON body
// into out when out is not nil.
func (h *harness) do(method, path string, body io.Reader, contentType string, out any) int {
	h.t.Helper()
	req, err := http.NewRequestWithContext(h.t.Context(), method, h.srv.URL+path, body)
	if err != nil {
		h.t.Fatal(err)
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	resp, err := h.api.Do(req)
	if err != nil {
		h.t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		h.t.Fatal(err)
	}
	if out != nil {
		if err := json.Unmarshal(b, out); err != nil {
			h.t.Fatalf("%s %s: %v\n%s", method, path, err, b)
		}
	}
	return resp.StatusCode
}

func (h *harness) json(method, path string, in, out any) int {
	h.t.Helper()
	b, err := json.Marshal(in)
	if err != nil {
		h.t.Fatal(err)
	}
	return h.do(method, path, bytes.NewReader(b), "application/json", out)
}

// add uploads data as the nzb file with the extra form fields.
func (h *harness) add(filename string, data []byte, fields map[string]string, out any) int {
	h.t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	for k, v := range fields {
		_ = mw.WriteField(k, v)
	}
	if data != nil {
		fw, err := mw.CreateFormFile("nzb", filename)
		if err != nil {
			h.t.Fatal(err)
		}
		_, _ = fw.Write(data)
	}
	_ = mw.Close()
	return h.do(http.MethodPost, "/api/v1/jobs", &buf, mw.FormDataContentType(), out)
}

func (h *harness) post(name string, size int) []byte {
	return h.pool.Post(1000, enginetest.File{Name: name, Data: bytes.Repeat([]byte{'x'}, size)})
}

func (h *harness) job(id string) (Job, int) {
	h.t.Helper()
	var j Job
	code := h.do(http.MethodGet, "/api/v1/jobs/"+id, nil, "", &j)
	return j, code
}

func TestJobLifecycle(t *testing.T) {
	h := newHarness(t)
	nzb := h.post("show.mkv", 3500)

	var added AddResult
	if code := h.add("Show.S01E01.nzb", nzb, map[string]string{"category": "tv", "priority": "1"}, &added); code != http.StatusCreated || added.Existed {
		t.Fatalf("add: %d %+v", code, added)
	}
	var j Job
	h.eventually("completed", func() bool {
		var code int
		j, code = h.job(added.Id)
		return code == http.StatusOK && j.State == JobStateCompleted
	})
	if j.Name != "Show.S01E01" || j.Category != "tv" || j.Source != SourceUi || j.Priority != 1 || j.Percent != 100 || j.Finished == nil {
		t.Fatalf("completed job: %+v", j)
	}
	if _, err := os.Stat(filepath.Join(j.OutputPath, "show.mkv")); err != nil {
		t.Fatalf("output: %v", err)
	}

	var hist JobList
	if code := h.do(http.MethodGet, "/api/v1/history", nil, "", &hist); code != http.StatusOK || hist.Total != 1 || hist.Jobs[0].Id != added.Id {
		t.Fatalf("history: %d %+v", code, hist)
	}

	var again AddResult
	if code := h.add("other.nzb", nzb, nil, &again); code != http.StatusOK || !again.Existed || again.Id != added.Id {
		t.Fatalf("re-add: %d %+v", code, again)
	}

	var rep Report
	if code := h.do(http.MethodGet, "/api/v1/jobs/"+added.Id+"/report", nil, "", &rep); code != http.StatusOK || rep.JobId != added.Id || rep.Source != SourceUi || rep.Stages["downloading"] <= 0 {
		t.Fatalf("report: %d %+v", code, rep)
	}

	if code := h.do(http.MethodDelete, "/api/v1/jobs/"+added.Id+"?files=true", nil, "", nil); code != http.StatusNoContent {
		t.Fatalf("delete: %d", code)
	}
	if _, err := os.Stat(j.OutputPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("output after delete with files: %v", err)
	}
	if _, code := h.job(added.Id); code != http.StatusNotFound {
		t.Fatalf("get after delete: %d", code)
	}
	if code := h.do(http.MethodDelete, "/api/v1/jobs/"+added.Id, nil, "", nil); code != http.StatusNotFound {
		t.Fatalf("second delete: %d", code)
	}
	if code := h.do(http.MethodGet, "/api/v1/jobs/"+added.Id+"/report", nil, "", &rep); code != http.StatusOK {
		t.Fatalf("report after delete: %d", code)
	}
}

func TestDeleteKeepsCompletedFilesByDefault(t *testing.T) {
	h := newHarness(t)
	var added AddResult
	h.add("a.nzb", h.post("a.bin", 1500), nil, &added)
	var j Job
	h.eventually("completed", func() bool { j, _ = h.job(added.Id); return j.State == JobStateCompleted })
	if code := h.do(http.MethodDelete, "/api/v1/jobs/"+added.Id, nil, "", nil); code != http.StatusNoContent {
		t.Fatalf("delete: %d", code)
	}
	if _, err := os.Stat(filepath.Join(j.OutputPath, "a.bin")); err != nil {
		t.Fatalf("output after delete without files: %v", err)
	}
}

func TestAddErrors(t *testing.T) {
	h := newHarness(t)
	var e Error
	if code := h.add("bad.nzb", []byte("<nzb>not really"), nil, &e); code != http.StatusBadRequest || !strings.Contains(e.Error, "invalid nzb") {
		t.Fatalf("invalid nzb: %d %+v", code, e)
	}
	if code := h.add("", nil, map[string]string{"name": "x"}, &e); code != http.StatusBadRequest {
		t.Fatalf("no file: %d %+v", code, e)
	}
	if code := h.add("a.nzb", h.post("a.bin", 10), map[string]string{"priority": "high"}, &e); code != http.StatusBadRequest {
		t.Fatalf("bad priority: %d %+v", code, e)
	}
	if code := h.do(http.MethodPost, "/api/v1/jobs", strings.NewReader("{}"), "application/json", &e); code != http.StatusBadRequest {
		t.Fatalf("not multipart: %d %+v", code, e)
	}
	if code := h.add("big.nzb", make([]byte, maxNZB+1), nil, &e); code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversize: %d %+v", code, e)
	}

	h.stop()
	if code := h.add("a.nzb", h.post("b.bin", 10), nil, &e); code != http.StatusServiceUnavailable {
		t.Fatalf("add while shutting down: %d %+v", code, e)
	}
}

func TestListFilterAndPages(t *testing.T) {
	h := newHarness(t)
	if code := h.do(http.MethodPost, "/api/v1/pause", nil, "", nil); code != http.StatusNoContent {
		t.Fatalf("pause: %d", code)
	}
	var ids []string
	for i := range 3 {
		var a AddResult
		h.add(fmt.Sprintf("j%d.nzb", i), h.post(fmt.Sprintf("f%d.bin", i), 100), nil, &a)
		ids = append(ids, a.Id)
	}

	var page JobList
	if code := h.do(http.MethodGet, "/api/v1/jobs?per_page=2&page=2", nil, "", &page); code != http.StatusOK ||
		page.Total != 3 || len(page.Jobs) != 1 || page.Jobs[0].Id != ids[2] || !page.Jobs[0].Paused {
		t.Fatalf("page 2: %d %+v", code, page)
	}
	if h.do(http.MethodGet, "/api/v1/jobs?page=9", nil, "", &page); page.Total != 3 || len(page.Jobs) != 0 {
		t.Fatalf("page past the end: %+v", page)
	}
	if h.do(http.MethodGet, "/api/v1/jobs?state=queued", nil, "", &page); page.Total != 3 {
		t.Fatalf("state=queued: %+v", page)
	}
	if h.do(http.MethodGet, "/api/v1/jobs?state=failed", nil, "", &page); page.Total != 0 {
		t.Fatalf("state=failed: %+v", page)
	}
	if h.do(http.MethodGet, "/api/v1/jobs?final=true", nil, "", &page); page.Total != 0 {
		t.Fatalf("final=true: %+v", page)
	}
	for _, q := range []string{"state=nope", "page=0", "per_page=501", "final=maybe"} {
		var e Error
		if code := h.do(http.MethodGet, "/api/v1/jobs?"+q, nil, "", &e); code != http.StatusBadRequest {
			t.Errorf("%s: %d %+v", q, code, e)
		}
	}
}

func TestPauseAndStatus(t *testing.T) {
	h := newHarness(t)
	var s Status
	if code := h.do(http.MethodGet, "/api/v1/status", nil, "", &s); code != http.StatusOK || len(s.PauseReasons) != 0 {
		t.Fatalf("status: %d %+v", code, s)
	}
	h.do(http.MethodPost, "/api/v1/pause", nil, "", nil)
	var a AddResult
	h.add("a.nzb", h.post("a.bin", 2500), nil, &a)
	if h.do(http.MethodGet, "/api/v1/status", nil, "", &s); len(s.PauseReasons) != 1 || s.PauseReasons[0] != PauseReasonUser || s.IdleReason != IdleReasonPaused || s.Remaining != 2500 {
		t.Fatalf("paused status: %+v", s)
	}
	if j, _ := h.job(a.Id); j.State != JobStateQueued || !j.Paused {
		t.Fatalf("job while paused: %+v", j)
	}
	if code := h.do(http.MethodPost, "/api/v1/resume", nil, "", nil); code != http.StatusNoContent {
		t.Fatalf("resume: %d", code)
	}
	h.eventually("completed after resume", func() bool { j, _ := h.job(a.Id); return j.State == JobStateCompleted })
}

func TestNotFound(t *testing.T) {
	h := newHarness(t)
	for _, r := range []struct{ method, path string }{
		{http.MethodGet, "/api/v1/jobs/nope"},
		{http.MethodDelete, "/api/v1/jobs/nope"},
		{http.MethodGet, "/api/v1/jobs/nope/report"},
	} {
		var e Error
		if code := h.do(r.method, r.path, nil, "", &e); code != http.StatusNotFound || e.Error == "" {
			t.Errorf("%s %s: %d %+v", r.method, r.path, code, e)
		}
	}
}

func TestSettingsMaskRoundTrip(t *testing.T) {
	h := newHarness(t)
	var s Settings
	if code := h.do(http.MethodGet, "/api/v1/settings", nil, "", &s); code != http.StatusOK || s.ApiKey != "key" || len(s.Categories) != 2 {
		t.Fatalf("get: %d %+v", code, s)
	}
	news := Provider{Host: "news.example.com", Port: 563, User: "me", Password: "hunter2", Connections: 20, PipelineDepth: 4}
	s.Providers = []Provider{news}
	if code := h.json(http.MethodPut, "/api/v1/settings", s, &s); code != http.StatusOK || s.Providers[0].Password != mask {
		t.Fatalf("put with password: %d %+v", code, s)
	}

	// The UI sends back what it got, with another provider added in front.
	s.Providers = append([]Provider{{Host: "fill.example.com", Port: 563, User: "u", Password: "pw2", Connections: 5, Group: 1, PipelineDepth: 2}}, s.Providers...)
	s.Providers[1].Connections = 30
	if code := h.json(http.MethodPut, "/api/v1/settings", s, &s); code != http.StatusOK {
		t.Fatalf("put with mask: %d %+v", code, s)
	}
	got := h.eng.Settings().Providers
	if len(got) != 2 || got[0].Password != "pw2" || got[1].Password != "hunter2" || got[1].Connections != 30 {
		t.Fatalf("stored providers: %+v", got)
	}

	var ps ProviderList
	if h.do(http.MethodGet, "/api/v1/providers", nil, "", &ps); len(ps.Providers) != 2 || ps.Providers[1].Password != mask || ps.Providers[1].Host != news.Host {
		t.Fatalf("providers: %+v", ps)
	}
	var cs CategoryList
	if h.do(http.MethodGet, "/api/v1/categories", nil, "", &cs); len(cs.Categories) != 2 || cs.Categories[1].Name != "tv" {
		t.Fatalf("categories: %+v", cs)
	}

	// A mask for a host with no stored password cannot keep anything.
	s.Providers[1].Host = "other.example.com"
	var e Error
	if code := h.json(http.MethodPut, "/api/v1/settings", s, &e); code != http.StatusUnprocessableEntity || e.Fields == nil || (*e.Fields)[0].Field != "providers[1].password" {
		t.Fatalf("mask for a new host: %d %+v", code, e)
	}
	if got := h.eng.Settings().Providers[1]; got.Host != news.Host || got.Password != "hunter2" {
		t.Fatalf("rejected put changed settings: %+v", got)
	}
}

func TestSettingsErrors(t *testing.T) {
	h := newHarness(t)
	var s Settings
	h.do(http.MethodGet, "/api/v1/settings", nil, "", &s)
	s.Providers = []Provider{{Host: "news.example.com", Port: 0, Connections: 1, PipelineDepth: 1}}
	s.Categories = append(s.Categories, Category{Name: "TV", Folder: "tv2"})
	var e Error
	if code := h.json(http.MethodPut, "/api/v1/settings", s, &e); code != http.StatusUnprocessableEntity || e.Fields == nil || len(*e.Fields) != 2 {
		t.Fatalf("invalid settings: %d %+v", code, e)
	}
	if code := h.do(http.MethodPut, "/api/v1/settings", strings.NewReader("{"), "application/json", &e); code != http.StatusBadRequest {
		t.Fatalf("malformed json: %d %+v", code, e)
	}
}

func TestErrorStatus(t *testing.T) {
	a := &api{log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	for _, c := range []struct {
		err  error
		want int
	}{
		{fmt.Errorf("%w: eof", engine.ErrInvalidNZB), http.StatusBadRequest},
		{fmt.Errorf("%w: x", engine.ErrNotFound), http.StatusNotFound},
		{fmt.Errorf("check: %w", &settings.ValidationError{Fields: []settings.FieldError{{Field: "f", Msg: "m"}}}), http.StatusUnprocessableEntity},
		{fmt.Errorf("%w: tv is on device 2", engine.ErrCrossDevice), http.StatusUnprocessableEntity},
		{engine.ErrShuttingDown, http.StatusServiceUnavailable},
		{errors.New("disk on fire"), http.StatusInternalServerError},
	} {
		w := httptest.NewRecorder()
		a.writeErr(w, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", nil), c.err)
		if w.Code != c.want {
			t.Errorf("%v: %d, want %d", c.err, w.Code, c.want)
		}
	}
}

func TestDiagnostics(t *testing.T) {
	h := newHarness(t)
	var d Diagnostics
	if code := h.do(http.MethodGet, "/api/v1/diagnostics", nil, "", &d); code != http.StatusOK || d.Providers == nil {
		t.Fatalf("empty diagnostics: %d %+v", code, d)
	}
	until := time.Now().Add(time.Minute).UTC().Truncate(time.Second)
	h.diag.Store(&Diagnostics{
		IdleReason: IdleReasonProviderBackoff, Capacity: 32, Buffers: 40,
		Providers: []ProviderDiagnostics{{Name: "news", Connections: 8, BackoffUntil: &until, Conns: []ConnDiagnostics{{Lane: "fetch", State: "busy", InFlight: 4}}}},
	})
	if h.do(http.MethodGet, "/api/v1/diagnostics", nil, "", &d); d.Capacity != 32 || !d.Providers[0].BackoffUntil.Equal(until) || d.Providers[0].Conns[0].InFlight != 4 {
		t.Fatalf("diagnostics: %+v", d)
	}
}

func TestHealthAndReady(t *testing.T) {
	h := newHarness(t)
	if code := h.do(http.MethodGet, "/healthz", nil, "", nil); code != http.StatusOK {
		t.Fatalf("healthz: %d", code)
	}
	if code := h.do(http.MethodGet, "/readyz", nil, "", nil); code != http.StatusOK {
		t.Fatalf("readyz when ready: %d", code)
	}
	h.ready.Store(false)
	if code := h.do(http.MethodGet, "/readyz", nil, "", nil); code != http.StatusServiceUnavailable {
		t.Fatalf("readyz when not ready: %d", code)
	}
}

func TestOpenAPIDocument(t *testing.T) {
	h := newHarness(t)
	var doc openapi3.T
	if code := h.do(http.MethodGet, "/api/v1/openapi.json", nil, "", &doc); code != http.StatusOK {
		t.Fatalf("openapi.json: %d", code)
	}
	if doc.OpenAPI != "3.0.3" || doc.Paths.Find("/api/v1/jobs/{id}/report") == nil {
		t.Fatalf("served document: openapi %q, paths %v", doc.OpenAPI, doc.Paths.InMatchingOrder())
	}
}

// plain fetches without spec validation, for routes outside the API.
func (h *harness) plain(path string) (int, string, string) {
	h.t.Helper()
	req, _ := http.NewRequestWithContext(h.t.Context(), http.MethodGet, h.srv.URL+path, nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		h.t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, resp.Header.Get("Content-Type"), string(b)
}

func TestUIAndMetrics(t *testing.T) {
	h := newHarness(t)
	for _, c := range []struct {
		path, wantType, wantBody string
		want                     int
	}{
		{"/", "text/html", "<div id=root>", http.StatusOK},
		{"/history", "text/html", "<div id=root>", http.StatusOK},
		{"/settings/providers", "text/html", "<div id=root>", http.StatusOK},
		{"/assets/app.js", "javascript", "console.log", http.StatusOK},
		{"/assets/gone.js", "text/plain", "404", http.StatusNotFound},
		{"/api/v1/nope", "application/json", "no such route", http.StatusNotFound},
		{"/api/other", "application/json", "no such route", http.StatusNotFound},
		{"/metrics", "", "snzbd_up 1", http.StatusOK},
	} {
		code, ct, body := h.plain(c.path)
		if code != c.want || !strings.Contains(ct, c.wantType) || !strings.Contains(body, c.wantBody) {
			t.Errorf("%s: %d %q %q", c.path, code, ct, body)
		}
	}
}
