// Command livedriver serves httpapi (with the SABnzbd API mounted) over the
// real engine, the real usenet pool and the real tools runner, fetching
// from a running cmd/fakenntp. It then replays the requests Sonarr's and
// Radarr's SabnzbdProxy send, byte for byte in query order, and decodes
// each reply into Go mirrors of their C# models (sonarr.go). It logs one
// line per request and exits non-zero on the first mismatch.
//
//	go run ./cmd/fakenntp -dir DATA -ca CA -listen 127.0.0.1:0
//	go run ./internal/httpapi/internal/sabnzbd/testdata/livedriver -work DIR -nntp HOST:PORT -ca CA -data DATA
package main

import (
	"bytes"
	"context"
	"crypto/x509"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"mime/multipart"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"testing/fstest"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/srliao/snzbd/internal/core/settings"
	"github.com/srliao/snzbd/internal/engine"
	"github.com/srliao/snzbd/internal/httpapi"
	"github.com/srliao/snzbd/internal/metrics"
	"github.com/srliao/snzbd/internal/store"
	"github.com/srliao/snzbd/internal/tools"
	"github.com/srliao/snzbd/internal/usenet"
)

const apiKey = "live-key"

var segment = regexp.MustCompile(`(<segment[^>]*>)`)

func main() {
	work := flag.String("work", "", "empty folder for the state and the three roots")
	nntp := flag.String("nntp", "", "fakenntp address, host:port")
	ca := flag.String("ca", "", "fakenntp's CA certificate (PEM)")
	data := flag.String("data", "", "fakenntp's -dir: holds <name>.nzb beside each file")
	flag.Parse()
	if *work == "" || *nntp == "" || *ca == "" || *data == "" {
		fail(errors.New("-work, -nntp, -ca and -data are required"))
	}
	if err := run(*work, *nntp, *ca, *data); err != nil {
		fail(err)
	}
	fmt.Println("\nPASS: every Sonarr and Radarr request decoded into their models")
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, "FAIL:", err)
	os.Exit(1)
}

func run(work, nntpAddr, caPath, data string) error {
	ctx := context.Background()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	host, portS, err := net.SplitHostPort(nntpAddr)
	if err != nil {
		return err
	}
	port, _ := strconv.Atoi(portS)
	pem, err := os.ReadFile(caPath)
	if err != nil {
		return err
	}
	roots := x509.NewCertPool()
	roots.AppendCertsFromPEM(pem)

	st, err := store.Open(ctx, filepath.Join(work, "state.db"))
	if err != nil {
		return err
	}
	defer func() { _ = st.Close() }()
	set := settings.Default()
	set.APIKey = apiKey
	prov := settings.DefaultProvider()
	prov.Host, prov.Port, prov.Connections = host, port, 4
	set.Providers = []settings.Provider{prov}
	set.Categories = append(set.Categories, settings.Category{Name: "tv", Folder: "tv"}, settings.Category{Name: "movies", Folder: "movies"})
	if err := st.SaveSettings(ctx, set); err != nil {
		return err
	}
	folders := engine.Folders{
		Incomplete: filepath.Join(work, "incomplete"),
		Staging:    filepath.Join(work, "staging"),
		Complete:   filepath.Join(work, "complete"),
	}
	if err := os.MkdirAll(folders.Complete, 0o775); err != nil {
		return err
	}
	reg := prometheus.NewRegistry()
	m := metrics.New(reg)
	pool := usenet.New(set.Providers, m, log, usenet.WithRootCAs(roots))
	var ready atomic.Bool
	eng, err := engine.New(st, pool, tools.New(log), folders, m, log, engine.WithReady(&ready))
	if err != nil {
		return err
	}
	runCtx, stop := context.WithCancel(ctx)
	defer stop()
	go func() { _ = pool.Run(runCtx) }()
	go func() { _ = eng.Run(runCtx) }()

	ui := fstest.MapFS{"index.html": {Data: []byte("<!doctype html>")}}
	h := httpapi.New(eng, ui, http.NotFoundHandler(), func() httpapi.Diagnostics { return httpapi.Diagnostics{} }, &ready,
		httpapi.WithSABnzbd(folders.Complete, m))
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return err
	}
	srv := &http.Server{Handler: h, ReadHeaderTimeout: 5 * time.Second}
	go func() { _ = srv.Serve(ln) }()
	defer func() { _ = srv.Close() }()
	base := "http://" + ln.Addr().String()
	fmt.Println("serving", base, "fetching from", nntpAddr)
	for !ready.Load() {
		time.Sleep(10 * time.Millisecond)
	}

	nzb := func(name string) []byte {
		b, err := os.ReadFile(filepath.Join(data, name+".nzb"))
		if err != nil {
			fail(err)
		}
		return b
	}
	sonarr := &proxy{base: base, key: apiKey, category: "tv"}
	radarr := &proxy{base: base, key: apiKey, category: "movies"}

	for _, p := range []*proxy{sonarr, radarr} {
		if err := p.testConnection(); err != nil {
			return err
		}
	}
	if err := sonarr.release(work, "Show.S01E01.1080p.WEB.mkv", nzb("Show.S01E01.1080p.WEB.mkv"), data); err != nil {
		return err
	}
	if err := radarr.release(work, "Movie.2024.1080p.mkv", nzb("Movie.2024.1080p.mkv"), data); err != nil {
		return err
	}
	if err := sonarr.removeQueued(base, nzb("Movie.2024.1080p.mkv")); err != nil {
		return err
	}
	if err := sonarr.failed(data); err != nil {
		return err
	}
	wrong := &proxy{base: base, key: "wrong", category: "tv"}
	if _, err := wrong.getConfig(); err == nil || !strings.Contains(err.Error(), "403") {
		return fmt.Errorf("wrong key: want HTTP 403, got %v", err)
	}
	fmt.Println("wrong key: HTTP 403, as SABnzbd 5.2 answers")

	return printCalls(reg)
}

// printCalls shows snzbd_sabnzbd_requests_total, the counter the handler
// feeds through metrics.SABCall.
func printCalls(reg *prometheus.Registry) error {
	mfs, err := reg.Gather()
	if err != nil {
		return err
	}
	fmt.Println()
	for _, mf := range mfs {
		if !strings.HasSuffix(mf.GetName(), "sabnzbd_requests_total") {
			continue
		}
		for _, m := range mf.GetMetric() {
			var labels []string
			for _, l := range m.GetLabel() {
				labels = append(labels, l.GetName()+"="+l.GetValue())
			}
			fmt.Printf("%s{%s} %v\n", mf.GetName(), strings.Join(labels, ","), m.GetCounter().GetValue())
		}
	}
	return nil
}

// testConnection is Sabnzbd.Test: version, the API key, the global config
// and the category, then GetStatus.
func (p *proxy) testConnection() error {
	v, err := p.getVersion()
	if err != nil {
		return err
	}
	if !versionRegex.MatchString(v) {
		return fmt.Errorf("version %q does not parse", v)
	}
	cfg, err := p.getConfig()
	if err != nil {
		return err
	}
	cats, err := p.categories(cfg)
	if err != nil {
		return err
	}
	var found *SabnzbdCategory
	for i := range cats {
		if string(cats[i].Name) == p.category {
			found = &cats[i]
		}
	}
	if found == nil {
		return fmt.Errorf("category %q missing from get_config", p.category)
	}
	if strings.HasSuffix(string(found.Dir), "*") {
		return fmt.Errorf("category %q has no job folders", p.category)
	}
	st, err := p.getFullStatus()
	if err != nil {
		return err
	}
	if st.CompleteDir != cfg.Misc.Complete_dir {
		return fmt.Errorf("fullstatus completedir %q, get_config complete_dir %q", st.CompleteDir, cfg.Misc.Complete_dir)
	}
	if removesCompletedDownloads(cfg.Misc) {
		return errors.New("get_config says completed downloads are removed")
	}
	fmt.Printf("[%s] test: version %s, category %s -> %s\n", p.category, v, found.Name, found.FullPath)
	return nil
}

// release adds an NZB, polls the queue and history until the job is
// Completed, checks the files at storage, then removes it from the history
// with its data, as Sonarr does after import.
func (p *proxy) release(work, file string, nzb []byte, data string) error {
	add, err := p.downloadNzb(nzb, strings.TrimSuffix(file, ".mkv")+".nzb", -100)
	if err != nil {
		return err
	}
	if !add.Status || len(add.Ids) != 1 {
		return fmt.Errorf("addfile: %+v", add)
	}
	id := string(add.Ids[0])
	item, err := p.waitHistory(id, "Completed")
	if err != nil {
		return err
	}
	got, err := os.ReadFile(filepath.Join(item.Storage, file))
	if err != nil {
		return fmt.Errorf("storage %s: %w", item.Storage, err)
	}
	want, err := os.ReadFile(filepath.Join(data, file))
	if err != nil {
		return err
	}
	if !bytes.Equal(got, want) {
		return fmt.Errorf("%s differs from the posted file", file)
	}
	fmt.Printf("[%s] %s Completed at %s, file identical\n", p.category, item.Title, item.Storage)
	if err := p.removeFromHistory(id, true, false); err != nil {
		return err
	}
	if _, err := os.Stat(item.Storage); !os.IsNotExist(err) {
		return fmt.Errorf("history delete del_files=1 left %s", item.Storage)
	}
	h, err := p.getHistory(0, 30)
	if err != nil {
		return err
	}
	for _, it := range h.Items {
		if it.Id == id {
			return fmt.Errorf("%s still in history after delete", id)
		}
	}
	fmt.Printf("[%s] removed from history with data\n", p.category)
	return nil
}

func (p *proxy) waitHistory(id, status string) (SabnzbdHistoryItem, error) {
	deadline := time.Now().Add(60 * time.Second)
	last := "absent"
	for time.Now().Before(deadline) {
		q, err := p.getQueue(0, 0)
		if err != nil {
			return SabnzbdHistoryItem{}, err
		}
		for _, it := range q.Items {
			if it.Id == id {
				last = fmt.Sprintf("queue %s %d%%", it.Status, it.Percentage)
			}
		}
		h, err := p.getHistory(0, 30)
		if err != nil {
			return SabnzbdHistoryItem{}, err
		}
		for _, it := range h.Items {
			if it.Id == id {
				if string(it.Status) == status {
					return it, nil
				}
				last = fmt.Sprintf("history %s %q", it.Status, it.FailMessage)
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	return SabnzbdHistoryItem{}, fmt.Errorf("%s never reached %s; last seen: %s", id, status, last)
}

// removeQueued pauses through the native API so the job stays queued, then
// removes it the way Sonarr removes a queue item.
func (p *proxy) removeQueued(base string, nzb []byte) error {
	if _, err := http.Post(base+"/api/v1/pause", "", nil); err != nil {
		return err
	}
	defer func() { _, _ = http.Post(base+"/api/v1/resume", "", nil) }()
	add, err := p.downloadNzb(nzb, "Show.S01E09.nzb", 1)
	if err != nil {
		return err
	}
	q, err := p.getQueue(0, 0)
	if err != nil {
		return err
	}
	var item *SabnzbdQueueItem
	for i := range q.Items {
		if q.Items[i].Id == string(add.Ids[0]) {
			item = &q.Items[i]
		}
	}
	if item == nil || !q.Paused || item.Status != "Paused" || item.Priority != PriorityHigh || item.Title != "Show.S01E09" {
		return fmt.Errorf("paused queue item: paused=%v %+v", q.Paused, item)
	}
	fmt.Printf("[%s] queued item: %s status=%s priority=%d size=%vMB left=%vMB timeleft=%v\n", p.category, item.Title, item.Status, item.Priority, item.Size, item.Sizeleft, item.Timeleft)
	if err := p.removeFromQueue(item.Id, true); err != nil {
		return err
	}
	if q, err = p.getQueue(0, 0); err != nil {
		return err
	}
	if len(q.Items) != 0 {
		return fmt.Errorf("queue after delete: %+v", q.Items)
	}
	fmt.Printf("[%s] removed from queue\n", p.category)
	return nil
}

// failed adds a par2 set whose video articles the server does not have,
// more than its recovery blocks cover, and waits for Failed with a
// fail_message.
func (p *proxy) failed(data string) error {
	var files []string
	for _, f := range []string{"show.s01e02.mkv", "show.s01e02.par2", "show.s01e02.vol0+1.par2", "show.s01e02.vol1+2.par2", "show.s01e02.vol3+2.par2"} {
		b, err := os.ReadFile(filepath.Join(data, f+".nzb"))
		if err != nil {
			return err
		}
		s := string(b)
		file := s[strings.Index(s, "<file "):strings.LastIndex(s, "</nzb>")]
		if strings.HasSuffix(f, ".mkv") {
			file = segment.ReplaceAllString(file, "${1}missing-")
		}
		files = append(files, file)
	}
	nzb := `<?xml version="1.0" encoding="UTF-8"?>` + "\n" + `<nzb xmlns="http://www.newzbin.com/DTD/2003/nzb">` + strings.Join(files, "") + "</nzb>\n"
	add, err := p.downloadNzb([]byte(nzb), "Show.S01E02.Missing.nzb", -100)
	if err != nil {
		return err
	}
	if len(add.Ids) != 1 {
		return fmt.Errorf("addfile: %+v", add)
	}
	item, err := p.waitHistory(string(add.Ids[0]), "Failed")
	if err != nil {
		return err
	}
	if item.FailMessage == "" {
		return errors.New("failed item has no fail_message")
	}
	fmt.Printf("[%s] %s Failed: %q\n", p.category, item.Title, item.FailMessage)
	return p.removeFromHistory(item.Id, true, true)
}

// proxy sends what SabnzbdProxy sends: mode first, then the call's
// parameters, then apikey and output=json as suffix parameters.
type proxy struct {
	base, key, category string
}

func (p *proxy) url(mode string, params ...string) string {
	q := []string{"mode=" + url.QueryEscape(mode)}
	for i := 0; i < len(params); i += 2 {
		q = append(q, params[i]+"="+url.QueryEscape(params[i+1]))
	}
	q = append(q, "apikey="+url.QueryEscape(p.key), "output=json")
	return p.base + "/api?" + strings.Join(q, "&")
}

// execute mirrors Sonarr's HttpClient: a status outside 2xx is an
// HttpException, whose message has the status but not the body.
func (p *proxy) execute(req *http.Request) (string, error) {
	req.Header.Set("Accept", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", err
	}
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		return "", err
	}
	fmt.Printf("  %s %s -> %d\n", req.Method, strings.Replace(req.URL.RequestURI(), p.key, "KEY", 1), resp.StatusCode)
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return "", fmt.Errorf("HTTP request failed: [%d:%s] [%s] at [%s]", resp.StatusCode, http.StatusText(resp.StatusCode), req.Method, req.URL)
	}
	return string(b), nil
}

func (p *proxy) get(mode string, params ...string) (string, error) {
	req, err := http.NewRequest(http.MethodGet, p.url(mode, params...), nil)
	if err != nil {
		return "", err
	}
	body, err := p.execute(req)
	if err != nil {
		return "", err
	}
	return body, checkForError(body)
}

func (p *proxy) downloadNzb(nzb []byte, filename string, priority int) (SabnzbdAddResponse, error) {
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	hdr := make(map[string][]string)
	hdr["Content-Disposition"] = []string{fmt.Sprintf(`form-data; name="name"; filename="%s"`, filename)}
	hdr["Content-Type"] = []string{"application/x-nzb"}
	fw, err := mw.CreatePart(hdr)
	if err != nil {
		return SabnzbdAddResponse{}, err
	}
	_, _ = fw.Write(nzb)
	_ = mw.Close()
	req, err := http.NewRequest(http.MethodPost, p.url("addfile", "cat", p.category, "priority", strconv.Itoa(priority)), &buf)
	if err != nil {
		return SabnzbdAddResponse{}, err
	}
	req.Header.Set("Content-Type", mw.FormDataContentType())
	body, err := p.execute(req)
	if err != nil {
		return SabnzbdAddResponse{}, err
	}
	if err := checkForError(body); err != nil {
		return SabnzbdAddResponse{}, err
	}
	var r SabnzbdAddResponse
	if err := deserialize(body, &r); err != nil {
		return SabnzbdAddResponse{Status: true}, nil
	}
	return r, nil
}

func (p *proxy) removeFromQueue(id string, deleteData bool) error {
	_, err := p.get("queue", "name", "delete", "del_files", b01(deleteData), "value", id)
	return err
}

func (p *proxy) removeFromHistory(id string, deleteData, deletePermanently bool) error {
	_, err := p.get("history", "name", "delete", "del_files", b01(deleteData), "value", id, "archive", b01(!deletePermanently))
	return err
}

func (p *proxy) getVersion() (string, error) {
	body, err := p.get("version")
	if err != nil {
		return "", err
	}
	var r SabnzbdVersionResponse
	if err := deserialize(body, &r); err != nil {
		return "", err
	}
	return string(r.Version), nil
}

func (p *proxy) getConfig() (SabnzbdConfig, error) {
	body, err := p.get("get_config")
	if err != nil {
		return SabnzbdConfig{}, err
	}
	var r SabnzbdConfigResponse
	if err := deserialize(body, &r); err != nil {
		return SabnzbdConfig{}, err
	}
	return r.Config, nil
}

func (p *proxy) getFullStatus() (SabnzbdFullStatus, error) {
	body, err := p.get("fullstatus", "skip_dashboard", "1")
	if err != nil {
		return SabnzbdFullStatus{}, err
	}
	var r SabnzbdFullStatusResponse
	if err := deserialize(body, &r); err != nil {
		return SabnzbdFullStatus{}, err
	}
	return r.Status, nil
}

func (p *proxy) getQueue(start, limit int) (SabnzbdQueue, error) {
	var r SabnzbdQueueResponse
	if err := p.processRequest(&r, &r.SabnzbdJsonError, "queue", "start", strconv.Itoa(start), "limit", strconv.Itoa(limit), "category", p.category); err != nil {
		return SabnzbdQueue{}, err
	}
	return r.Queue, nil
}

func (p *proxy) getHistory(start, limit int) (SabnzbdHistory, error) {
	var r SabnzbdHistoryResponse
	if err := p.processRequest(&r, &r.SabnzbdJsonError, "history", "start", strconv.Itoa(start), "limit", strconv.Itoa(limit), "category", p.category); err != nil {
		return SabnzbdHistory{}, err
	}
	return r.History, nil
}

// processRequest is ProcessRequest<T>: decode, then fail on status false.
func (p *proxy) processRequest(v any, e *SabnzbdJsonError, mode string, params ...string) error {
	req, err := http.NewRequest(http.MethodGet, p.url(mode, params...), nil)
	if err != nil {
		return err
	}
	body, err := p.execute(req)
	if err != nil {
		return err
	}
	if err := deserialize(body, v); err != nil {
		return err
	}
	if e.Failed() {
		return fmt.Errorf("error response received from SABnzbd: %s", e.Error)
	}
	return nil
}

// categories is Sabnzbd.GetCategories: complete_dir, or fullstatus's
// completedir when complete_dir is not rooted, joined with each category's
// dir.
func (p *proxy) categories(cfg SabnzbdConfig) ([]SabnzbdCategory, error) {
	complete := string(cfg.Misc.Complete_dir)
	if !filepath.IsAbs(complete) {
		st, err := p.getFullStatus()
		if err != nil {
			return nil, err
		}
		complete = string(st.CompleteDir)
	}
	if !filepath.IsAbs(complete) {
		return nil, fmt.Errorf("no rooted complete dir: %q", complete)
	}
	for i := range cfg.Categories {
		cfg.Categories[i].FullPath = filepath.Join(complete, strings.TrimRight(string(cfg.Categories[i].Dir), "*"))
	}
	return cfg.Categories, nil
}

func removesCompletedDownloads(m SabnzbdConfigMisc) bool {
	switch m.History_retention_option {
	case "all":
		return false
	case "number-archive", "number-delete", "all-archive", "all-delete":
		return true
	case "days-archive", "days-delete":
		return m.History_retention_number < 14
	}
	return m.History_retention != "" && m.History_retention != "0"
}

func b01(b bool) string {
	if b {
		return "1"
	}
	return "0"
}
