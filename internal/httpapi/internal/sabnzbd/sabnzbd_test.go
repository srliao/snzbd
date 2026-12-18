package sabnzbd

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"go.uber.org/goleak"

	"github.com/srliao/snzbd/internal/core/job"
	"github.com/srliao/snzbd/internal/core/settings"
	"github.com/srliao/snzbd/internal/engine"
	"github.com/srliao/snzbd/internal/engine/enginetest"
	"github.com/srliao/snzbd/internal/metrics"
	"github.com/srliao/snzbd/internal/store"
)

func TestMain(m *testing.M) { goleak.VerifyTestMain(m) }

const key = "apikey"

type harness struct {
	t     *testing.T
	pool  *enginetest.Pool
	tools *enginetest.Tools
	eng   *engine.Engine
	// reg holds only the SABnzbd handler's metrics.
	reg      *prometheus.Registry
	complete string
	srv      *httptest.Server
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	root := t.TempDir()
	h := &harness{t: t, pool: enginetest.NewPool(8), tools: &enginetest.Tools{}, reg: prometheus.NewRegistry(), complete: filepath.Join(root, "complete")}
	if err := os.Mkdir(h.complete, 0o777); err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(t.Context(), filepath.Join(root, "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	set := settings.Default()
	set.APIKey = key
	set.Categories = append(set.Categories, settings.Category{Name: "tv", Folder: "tv"}, settings.Category{Name: "movies", Folder: "movies"})
	if err := st.SaveSettings(t.Context(), set); err != nil {
		t.Fatal(err)
	}
	var ready atomic.Bool
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	folders := engine.Folders{Incomplete: filepath.Join(root, "incomplete"), Staging: filepath.Join(root, "staging"), Complete: h.complete}
	h.eng, err = engine.New(st, h.pool, h.tools, folders, metrics.New(prometheus.NewRegistry()), log, engine.WithReady(&ready))
	if err != nil {
		t.Fatal(err)
	}
	h.srv = httptest.NewServer(New(h.eng, h.complete, metrics.New(h.reg)))
	t.Cleanup(h.srv.Close)

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- h.eng.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("Run: %v", err)
		}
	})
	h.eventually("ready", ready.Load)
	return h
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

// reply is one response, shaped like a golden envelope.
type reply struct {
	Status      int             `json:"status"`
	ContentType string          `json:"content_type"`
	Body        json.RawMessage `json:"body"`
	text        string
}

func (h *harness) send(method, query string, body io.Reader, contentType string) reply {
	h.t.Helper()
	req, err := http.NewRequestWithContext(h.t.Context(), method, h.srv.URL+"/api?"+query, body)
	if err != nil {
		h.t.Fatal(err)
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		h.t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		h.t.Fatal(err)
	}
	r := reply{Status: resp.StatusCode, ContentType: resp.Header.Get("Content-Type"), text: string(b)}
	if json.Valid(b) {
		r.Body = b
	}
	return r
}

func (h *harness) get(query string) reply {
	h.t.Helper()
	return h.send(http.MethodGet, query+"&apikey="+key+"&output=json", nil, "")
}

// addFile uploads the way Sonarr's SabnzbdProxy does: query parameters
// and a multipart "name" file.
func (h *harness) addFile(query, filename string, data []byte) reply {
	h.t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	fw, err := mw.CreateFormFile("name", filename)
	if err != nil {
		h.t.Fatal(err)
	}
	_, _ = fw.Write(data)
	_ = mw.Close()
	return h.send(http.MethodPost, "mode=addfile&"+query+"&apikey="+key+"&output=json", &buf, mw.FormDataContentType())
}

func (h *harness) decode(r reply, v any) {
	h.t.Helper()
	if err := json.Unmarshal(r.Body, v); err != nil {
		h.t.Fatalf("decode %s: %v", r.text, err)
	}
}

func (h *harness) nzb(name string, size int) []byte {
	return h.pool.Post(1000, enginetest.File{Name: name, Data: bytes.Repeat([]byte{'x'}, size)})
}

// unrepairable posts core/par2's set2 with 8 lost blocks against 5
// recovery blocks, so the job fails with missing articles.
func (h *harness) unrepairable() []byte {
	h.t.Helper()
	const set2 = "../../../core/par2/testdata/set2"
	entries, err := os.ReadDir(set2)
	if err != nil {
		h.t.Fatal(err)
	}
	var files []enginetest.File
	for _, e := range entries {
		b, err := os.ReadFile(filepath.Join(set2, e.Name()))
		if err != nil {
			h.t.Fatal(err)
		}
		files = append(files, enginetest.File{Name: e.Name(), Data: b})
	}
	nzb := h.pool.Post(4096, files...)
	for seg := range 8 {
		h.pool.Missing("show.s01e02.mkv", seg)
	}
	return nzb
}

func (h *harness) history() history {
	h.t.Helper()
	var hr historyReply
	h.decode(h.get("mode=history&start=0&limit=30"), &hr)
	return hr.History
}

func (h *harness) historySlot(id string) (historySlot, bool) {
	for _, s := range h.history().Slots {
		if s.NzoID == id {
			return s, true
		}
	}
	return historySlot{}, false
}

func (h *harness) waitHistory(id, status string) historySlot {
	h.t.Helper()
	var s historySlot
	h.eventually(id+" "+status, func() bool {
		var ok bool
		s, ok = h.historySlot(id)
		return ok && s.Status == status
	})
	return s
}

func added(t *testing.T, h *harness, r reply) string {
	t.Helper()
	var a addReply
	h.decode(r, &a)
	if !a.Status || len(a.NzoIDs) != 1 {
		t.Fatalf("addfile: %s", r.text)
	}
	return a.NzoIDs[0]
}

// TestGoldenShapes runs each call against the engine and checks that the
// reply has the field set and JSON types SABnzbd 5.2 sent for the same
// request (testdata/golden, captured by ~/work/snzbd/sabtools/capture.sh).
// get_config and fullstatus send only the fields *arr reads, so those are
// checked as a subset.
func TestGoldenShapes(t *testing.T) {
	h := newHarness(t)
	got := map[string]reply{}
	got["version"] = h.get("mode=version")
	got["api_key_required"] = h.send(http.MethodGet, "mode=get_config&output=json", nil, "")
	got["api_key_incorrect"] = h.send(http.MethodGet, "mode=get_config&apikey=wrong&output=json", nil, "")
	got["get_config"] = h.get("mode=get_config")
	got["fullstatus"] = h.get("mode=fullstatus&skip_dashboard=1")

	if err := h.eng.SetPaused(t.Context(), true); err != nil {
		t.Fatal(err)
	}
	show := h.nzb("Show.S01E01.mkv", 3000)
	got["addfile"] = h.addFile("cat=tv&priority=-100", "Show.S01E01.nzb", show)
	got["addfile_invalid"] = h.addFile("cat=tv&priority=-100", "Bad.Release.nzb", []byte("not an nzb"))
	missingID := added(t, h, h.addFile("cat=tv&priority=-100", "Show.S01E02.nzb", h.unrepairable()))
	got["queue"] = h.get("mode=queue&start=0&limit=0&category=tv")

	if err := h.eng.SetPaused(t.Context(), false); err != nil {
		t.Fatal(err)
	}
	showID := added(t, h, got["addfile"])
	h.waitHistory(showID, "Completed")
	h.waitHistory(missingID, "Failed")
	got["history"] = h.get("mode=history&start=0&limit=30&category=tv")

	if err := h.eng.SetPaused(t.Context(), true); err != nil {
		t.Fatal(err)
	}
	del := added(t, h, h.addFile("cat=tv&priority=-100", "Show.S01E03.nzb", h.nzb("Show.S01E03.mkv", 1000)))
	got["queue_delete"] = h.get("mode=queue&name=delete&del_files=1&value=" + del)
	got["history_delete"] = h.get("mode=history&name=delete&del_files=1&value=" + showID + "&archive=1")

	for name, r := range got {
		t.Run(name, func(t *testing.T) {
			var want reply
			b, err := os.ReadFile(filepath.Join("testdata", "golden", name+".json"))
			if err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(b, &want); err != nil {
				t.Fatal(err)
			}
			if r.Status != want.Status || r.ContentType != want.ContentType {
				t.Errorf("got %d %q, golden %d %q", r.Status, r.ContentType, want.Status, want.ContentType)
			}
			var wantText string
			if json.Unmarshal(want.Body, &wantText) == nil {
				if r.text != wantText {
					t.Errorf("body %q, golden %q", r.text, wantText)
				}
				return
			}
			var gv, wv any
			if err := json.Unmarshal(r.Body, &gv); err != nil {
				t.Fatalf("not JSON: %q", r.text)
			}
			_ = json.Unmarshal(want.Body, &wv)
			subset := name == "get_config" || name == "fullstatus"
			for _, d := range shapeDiff("", wv, gv, subset) {
				t.Error(d)
			}
		})
	}
}

// shapeDiff lists where got's keys or JSON types differ from want's. Array
// elements are compared to the golden's first element.
func shapeDiff(path string, want, got any, subset bool) []string {
	if kind(want) != kind(got) {
		return []string{fmt.Sprintf("%s: %s, golden %s", path, kind(got), kind(want))}
	}
	var diffs []string
	switch w := want.(type) {
	case map[string]any:
		g := got.(map[string]any)
		for k, gv := range g {
			wv, ok := w[k]
			if !ok {
				diffs = append(diffs, fmt.Sprintf("%s.%s: not in golden", path, k))
				continue
			}
			diffs = append(diffs, shapeDiff(path+"."+k, wv, gv, subset)...)
		}
		if !subset {
			for k := range w {
				if _, ok := g[k]; !ok {
					diffs = append(diffs, fmt.Sprintf("%s.%s: missing", path, k))
				}
			}
		}
	case []any:
		g := got.([]any)
		if len(w) > 0 {
			for i, gv := range g {
				diffs = append(diffs, shapeDiff(fmt.Sprintf("%s[%d]", path, i), w[0], gv, subset)...)
			}
		}
	}
	slices.Sort(diffs)
	return diffs
}

func kind(v any) string {
	switch v.(type) {
	case nil:
		return "null"
	case bool:
		return "bool"
	case float64:
		return "number"
	case string:
		return "string"
	case []any:
		return "array"
	default:
		return "object"
	}
}

func TestAPIKey(t *testing.T) {
	h := newHarness(t)
	for _, tc := range []struct{ query, want string }{
		{"mode=queue&output=json", msgKeyRequired},
		{"mode=queue&apikey=&output=json", msgKeyRequired},
		{"mode=queue&apikey=wrong&output=json", msgKeyIncorrect},
		{"mode=addfile&apikey=wrong&output=json", msgKeyIncorrect},
		{"mode=nosuchmode&output=json", msgKeyRequired},
	} {
		r := h.send(http.MethodGet, tc.query, nil, "")
		if r.Status != http.StatusForbidden || r.text != tc.want || r.ContentType != "text/plain; charset=utf-8" {
			t.Errorf("%s: %d %q %q, want 403 %q", tc.query, r.Status, r.ContentType, r.text, tc.want)
		}
	}
	if r := h.send(http.MethodGet, "mode=version&output=json", nil, ""); r.Status != http.StatusOK || !strings.Contains(r.text, version) {
		t.Errorf("version without a key: %d %s", r.Status, r.text)
	}

	set := h.eng.Settings()
	set.APIKey = "rotated"
	if err := h.eng.UpdateSettings(t.Context(), set); err != nil {
		t.Fatal(err)
	}
	if r := h.send(http.MethodGet, "mode=queue&apikey="+key+"&output=json", nil, ""); r.text != msgKeyIncorrect {
		t.Errorf("old key after rotation: %q", r.text)
	}
	if r := h.send(http.MethodGet, "mode=queue&apikey=rotated&output=json", nil, ""); r.Status != http.StatusOK {
		t.Errorf("new key after rotation: %d %s", r.Status, r.text)
	}
}

func TestAddFileFields(t *testing.T) {
	h := newHarness(t)
	if err := h.eng.SetPaused(t.Context(), true); err != nil {
		t.Fatal(err)
	}
	id := added(t, h, h.addFile("cat=movies&priority=1&nzbname=Movie.2024.Renamed", "Movie.2024.nzb", h.nzb("movie.mkv", 2048)))
	plain := added(t, h, h.addFile("cat=nosuch&priority=-100", "Show.S01E01.nzb", h.nzb("show.mkv", 1024)))

	var q queueReply
	h.decode(h.get("mode=queue&start=0&limit=0"), &q)
	if !q.Queue.Paused || q.Queue.Status != "Paused" || len(q.Queue.Slots) != 2 {
		t.Fatalf("queue: %+v", q.Queue)
	}
	bySlot := map[string]queueSlot{}
	for _, s := range q.Queue.Slots {
		bySlot[s.NzoID] = s
	}
	if s := bySlot[id]; s.Filename != "Movie.2024.Renamed" || s.Cat != "movies" || s.Priority != "High" || s.Status != "Paused" {
		t.Errorf("renamed job: %+v", s)
	}
	if s := bySlot[plain]; s.Filename != "Show.S01E01" || s.Cat != settings.DefaultCategory || s.Priority != "Normal" {
		t.Errorf("plain job: %+v", s)
	}

	var tv queueReply
	h.decode(h.get("mode=queue&start=0&limit=0&category=movies"), &tv)
	if len(tv.Queue.Slots) != 1 || tv.Queue.Slots[0].NzoID != id || tv.Queue.NoOfSlotsTotal != 2 {
		t.Errorf("category filter: %+v", tv.Queue)
	}

	var a addReply
	h.decode(h.addFile("cat=tv", "empty.nzb", nil), &a)
	if a.Status || a.NzoIDs == nil || len(a.NzoIDs) != 0 {
		t.Errorf("empty NZB: %+v", a)
	}
	r := h.send(http.MethodPost, "mode=addfile&apikey="+key+"&output=json", nil, "")
	if !strings.Contains(r.text, msgNoValue) {
		t.Errorf("no upload: %s", r.text)
	}
}

func TestHistoryStates(t *testing.T) {
	h := newHarness(t)
	h.tools.Slow = true
	data := h.pool.Post(1000, enginetest.File{Name: "show.rar", Data: enginetest.Archive("show.mkv", []byte("video"))})
	id := added(t, h, h.addFile("cat=tv", "Show.S01E01.nzb", data))
	s := h.waitHistory(id, "Extracting")
	if s.Category != "tv" || s.Storage != "" {
		t.Errorf("extracting slot: %+v", s)
	}
	if hist := h.history(); hist.PPSlots != 1 {
		t.Errorf("ppslots %d, want 1", hist.PPSlots)
	}
	var q queueReply
	h.decode(h.get("mode=queue&start=0&limit=0"), &q)
	if len(q.Queue.Slots) != 0 {
		t.Errorf("a job in post-processing is in the queue: %+v", q.Queue.Slots)
	}
	h.get("mode=history&name=delete&del_files=1&value=" + id)
	if _, ok := h.historySlot(id); ok {
		t.Error("deleted job still in history")
	}

	for state, want := range map[job.State]string{
		job.Downloaded: "Queued", job.Verifying: "Verifying", job.Repairing: "Repairing",
		job.Moving: "Moving", job.Completed: "Completed", job.Failed: "Failed",
	} {
		if got := historyStatus[state]; got != want {
			t.Errorf("%s shows as %q, want %q", state, got, want)
		}
	}
}

func TestCompletedAndFailed(t *testing.T) {
	h := newHarness(t)
	ok := added(t, h, h.addFile("cat=tv", "Show.S01E01.nzb", h.nzb("Show.S01E01.mkv", 3000)))
	failed := added(t, h, h.addFile("cat=tv", "Show.S01E02.nzb", h.unrepairable()))

	s := h.waitHistory(ok, "Completed")
	if s.Name != "Show.S01E01" || s.Storage != filepath.Join(h.complete, "tv", "Show.S01E01") || s.FailMessage != "" {
		t.Errorf("completed slot: %+v", s)
	}
	if _, err := os.Stat(filepath.Join(s.Storage, "Show.S01E01.mkv")); err != nil {
		t.Errorf("storage does not hold the file: %v", err)
	}
	f := h.waitHistory(failed, "Failed")
	if f.FailMessage != failMessages[job.ReasonMissingArticles] || f.Storage != "" {
		t.Errorf("failed slot: %+v", f)
	}

	h.get("mode=history&name=delete&del_files=1&value=" + ok)
	if _, err := os.Stat(s.Storage); !os.IsNotExist(err) {
		t.Errorf("del_files=1 left %s: %v", s.Storage, err)
	}

	var page historyReply
	h.decode(h.get("mode=history&start=0&limit=1"), &page)
	if page.History.NoOfSlots != 1 || len(page.History.Slots) != 1 {
		t.Errorf("history page: %+v", page.History)
	}
}

func TestBadRequests(t *testing.T) {
	h := newHarness(t)
	for _, tc := range []struct{ query, want string }{
		{"mode=nosuchmode", msgNotImpl},
		{"mode=queue&name=delete", msgNoValue},
		{"mode=history&name=delete", msgNoValue},
	} {
		var s status
		h.decode(h.get(tc.query), &s)
		if s.Status || s.Error != tc.want {
			t.Errorf("%s: %+v, want error %q", tc.query, s, tc.want)
		}
	}
	var d deleteReply
	h.decode(h.get("mode=queue&name=delete&value=nosuchjob"), &d)
	if d.Status || d.NzoIDs == nil {
		t.Errorf("delete unknown: %+v", d)
	}

	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	fw, _ := mw.CreateFormFile("name", "big.nzb")
	_, _ = fw.Write(make([]byte, maxNZB+formSlack))
	_ = mw.Close()
	if r := h.send(http.MethodPost, "mode=addfile&apikey="+key, &buf, mw.FormDataContentType()); r.Status != http.StatusRequestEntityTooLarge {
		t.Errorf("oversize upload: %d", r.Status)
	}
}

func TestConfigRetention(t *testing.T) {
	h := newHarness(t)
	var c configReply
	h.decode(h.get("mode=get_config"), &c)
	if c.Config.Misc.CompleteDir != h.complete || c.Config.Misc.HistoryRetentionOption != "all" {
		t.Errorf("misc: %+v", c.Config.Misc)
	}
	if i := slices.IndexFunc(c.Config.Categories, func(c category) bool { return c.Name == "tv" }); i < 0 || c.Config.Categories[i].Dir != "tv" {
		t.Errorf("categories: %+v", c.Config.Categories)
	}

	set := h.eng.Settings()
	set.Cleanup = settings.Cleanup{ArrDelete: true, Days: 7}
	if err := h.eng.UpdateSettings(t.Context(), set); err != nil {
		t.Fatal(err)
	}
	h.decode(h.get("mode=get_config"), &c)
	if m := c.Config.Misc; m.HistoryRetentionOption != "days-delete" || m.HistoryRetentionNumber != 7 {
		t.Errorf("misc with arr delete: %+v", m)
	}
}

func TestMetrics(t *testing.T) {
	h := newHarness(t)
	h.get("mode=queue")
	h.get("mode=queue")
	h.send(http.MethodGet, "mode=queue&apikey=wrong", nil, "")
	h.get("mode=history&name=delete")
	h.get("mode=nosuchmode")
	want := map[string]float64{
		"queue/ok": 2, "queue/auth_error": 1, "history_delete/bad_request": 1, "other/bad_request": 1,
	}
	got := map[string]float64{}
	mfs, err := h.reg.Gather()
	if err != nil {
		t.Fatal(err)
	}
	for _, mf := range mfs {
		if !strings.HasSuffix(mf.GetName(), "sabnzbd_requests_total") {
			continue
		}
		for _, m := range mf.GetMetric() {
			l := map[string]string{}
			for _, lp := range m.GetLabel() {
				l[lp.GetName()] = lp.GetValue()
			}
			got[l["mode"]+"/"+l["result"]] = m.GetCounter().GetValue()
		}
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s = %v, want %v (all: %v)", k, got[k], v, got)
		}
	}
}

func TestUnits(t *testing.T) {
	for _, tc := range []struct {
		v       float64
		postfix string
		want    string
	}{
		{0, "B", "0 B"}, {0, "", "0"}, {1031890, "B", "1008 KB"}, {3095537, "B", "3.0 MB"},
		{1048575, "B", "1.0 MB"}, {5.08 * (1 << 30), "", "5.1 G"},
	} {
		if got := units(tc.v, tc.postfix); got != tc.want {
			t.Errorf("units(%v, %q) = %q, want %q", tc.v, tc.postfix, got, tc.want)
		}
	}
	for d, want := range map[time.Duration]string{0: "0:00:00", 65 * time.Second: "0:01:05", 26*time.Hour + 3*time.Minute: "1:02:03:00"} {
		if got := timeLeft(d); got != want {
			t.Errorf("timeLeft(%v) = %q, want %q", d, got, want)
		}
	}
}
