// Command livedriver serves httpapi on a port over the real engine with
// enginetest fakes, and checks every /api/v1, /healthz and /readyz response
// against openapi.json with kin-openapi. It writes fixture.nzb into -work,
// so curl can add it, and logs one line per checked response.
//
// With -perf it instead measures /healthz and /readyz while a DELETE holds
// the engine's job lock: another SQLite connection holds the write lock,
// so the delete's state write waits inside the lock.
//
//	go run ./internal/httpapi/testdata/livedriver -work DIR [-addr 127.0.0.1:8411] [-perf]
package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"mime/multipart"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"sync/atomic"
	"syscall"
	"testing/fstest"
	"time"

	"github.com/getkin/kin-openapi/openapi3"
	"github.com/getkin/kin-openapi/openapi3filter"
	"github.com/getkin/kin-openapi/routers"
	"github.com/getkin/kin-openapi/routers/legacy"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	_ "modernc.org/sqlite"

	"github.com/srliao/snzbd/internal/core/settings"
	"github.com/srliao/snzbd/internal/engine"
	"github.com/srliao/snzbd/internal/engine/enginetest"
	"github.com/srliao/snzbd/internal/httpapi"
	"github.com/srliao/snzbd/internal/metrics"
	"github.com/srliao/snzbd/internal/store"
)

func main() {
	work := flag.String("work", "", "empty folder for the fixture, the state and the three roots")
	addr := flag.String("addr", "127.0.0.1:0", "listen address")
	perf := flag.Bool("perf", false, "measure the probes while a delete holds the job lock, then exit")
	flag.Parse()
	if *work == "" {
		fail(errors.New("-work is required"))
	}
	if err := run(*work, *addr, *perf); err != nil {
		fail(err)
	}
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, "livedriver:", err)
	os.Exit(1)
}

func run(work, addr string, perf bool) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	syscall.Umask(0o002)

	pool := enginetest.NewPool(16)
	movie := bytes.Repeat([]byte("snzbd live movie bytes\n"), 100_000)
	nzb := pool.Post(64<<10,
		enginetest.File{Name: "release.rar", Data: enginetest.Archive("movie.mkv", movie)},
		enginetest.File{Name: "release.nfo", Data: []byte("info")},
	)
	if err := os.MkdirAll(work, 0o775); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(work, "fixture.nzb"), nzb, 0o664); err != nil {
		return err
	}

	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	dbPath := filepath.Join(work, "state.db")
	st, err := store.Open(ctx, dbPath)
	if err != nil {
		return err
	}
	defer func() { _ = st.Close() }()
	set := settings.Default()
	set.APIKey = "live"
	set.Categories = append(set.Categories, settings.Category{Name: "tv", Folder: "tv"})
	set.Providers = []settings.Provider{{Host: "news.example.com", Port: 563, User: "me", Password: "hunter2", Connections: 8, PipelineDepth: 4}}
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
	ready := new(atomic.Bool)
	eng, err := engine.New(st, pool, &enginetest.Tools{}, folders, metrics.New(reg), log, engine.WithReady(ready))
	if err != nil {
		return err
	}
	diag := func() httpapi.Diagnostics {
		s := eng.Status()
		reasons := make([]httpapi.PauseReason, len(s.PauseReasons))
		for i, r := range s.PauseReasons {
			reasons[i] = httpapi.PauseReason(r)
		}
		return httpapi.Diagnostics{
			IdleReason: httpapi.IdleReason(s.Idle), PauseReasons: reasons, Speed: s.Speed,
			Capacity: pool.Capacity(),
			Providers: []httpapi.ProviderDiagnostics{{
				Name: "enginetest", Connections: 16, Served: int64(pool.Fetched()),
				Conns: []httpapi.ConnDiagnostics{{Lane: "fetch", State: "idle"}},
			}},
		}
	}
	ui := fstest.MapFS{"index.html": {Data: []byte("<!doctype html><div id=root></div>\n")}}
	h := httpapi.New(eng, ui, promhttp.HandlerFor(reg, promhttp.HandlerOpts{}), diag, ready, httpapi.WithLogger(log))
	router, err := specRouter(ctx, h)
	if err != nil {
		return err
	}
	var bad atomic.Int64
	srv := &http.Server{Handler: validate(h, router, &bad), ReadHeaderTimeout: 5 * time.Second}

	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	fmt.Printf("listening on http://%s\nfixture: %s\n", ln.Addr(), filepath.Join(work, "fixture.nzb"))
	engCtx, stopEng := context.WithCancel(context.WithoutCancel(ctx))
	engDone := make(chan error, 1)
	go func() { engDone <- eng.Run(engCtx) }()
	srvDone := make(chan error, 1)
	go func() { srvDone <- srv.Serve(ln) }()

	if perf {
		err = measure(ctx, "http://"+ln.Addr().String(), dbPath, nzb, eng)
	} else {
		<-ctx.Done()
	}
	shutCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	err = errors.Join(err, srv.Shutdown(shutCtx))
	if serr := <-srvDone; !errors.Is(serr, http.ErrServerClosed) {
		err = errors.Join(err, serr)
	}
	stopEng()
	err = errors.Join(err, <-engDone)
	if n := bad.Load(); n > 0 {
		err = errors.Join(err, fmt.Errorf("%d responses did not match openapi.json", n))
	}
	fmt.Printf("responses not matching openapi.json: %d\n", bad.Load())
	return err
}

// specRouter loads the spec the handler itself serves at /api/v1/openapi.json.
func specRouter(ctx context.Context, h http.Handler) (routers.Router, error) {
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequestWithContext(ctx, http.MethodGet, "/api/v1/openapi.json", nil))
	doc, err := openapi3.NewLoader().LoadFromData(rec.Body.Bytes())
	if err != nil {
		return nil, err
	}
	if err := doc.Validate(ctx); err != nil {
		return nil, fmt.Errorf("openapi.json: %w", err)
	}
	return legacy.NewRouter(doc)
}

func validate(next http.Handler, router routers.Router, bad *atomic.Int64) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec := httptest.NewRecorder()
		next.ServeHTTP(rec, r)
		res := rec.Result()
		body := rec.Body.Bytes()
		for k, v := range res.Header {
			w.Header()[k] = v
		}
		w.WriteHeader(res.StatusCode)
		_, _ = w.Write(body)

		route, params, err := router.FindRoute(r)
		if err != nil {
			fmt.Printf("unchecked %s %s -> %d (not in openapi.json)\n", r.Method, r.URL.Path, res.StatusCode)
			return
		}
		in := &openapi3filter.ResponseValidationInput{
			RequestValidationInput: &openapi3filter.RequestValidationInput{Request: r, PathParams: params, Route: route},
			Status:                 res.StatusCode,
			Header:                 res.Header,
			Body:                   io.NopCloser(bytes.NewReader(body)),
			Options:                &openapi3filter.Options{IncludeResponseStatus: true},
		}
		if err := openapi3filter.ValidateResponse(r.Context(), in); err != nil {
			bad.Add(1)
			fmt.Printf("INVALID %s %s -> %d: %v\n", r.Method, r.URL.Path, res.StatusCode, err)
			return
		}
		fmt.Printf("valid %s %s -> %d (%s)\n", r.Method, r.URL.RequestURI(), res.StatusCode, route.Operation.OperationID)
	})
}

// measure takes the probes' latency first with nothing held, then while a
// DELETE waits inside the engine's lock for SQLite's write lock.
func measure(ctx context.Context, base, dbPath string, nzb []byte, eng *engine.Engine) error {
	const n = 2000
	c := &http.Client{Timeout: 5 * time.Second}
	waitReady := time.Now().Add(10 * time.Second)
	for time.Now().Before(waitReady) {
		if code, _ := get(ctx, c, base+"/readyz"); code == http.StatusOK {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	for _, p := range []string{"/healthz", "/readyz"} {
		if err := probe(ctx, c, base+p, n, "idle"); err != nil {
			return err
		}
	}

	if code, _ := do(ctx, c, http.MethodPost, base+"/api/v1/pause", nil, ""); code != http.StatusNoContent {
		return fmt.Errorf("pause: %d", code)
	}
	id, err := addJob(ctx, c, base, nzb)
	if err != nil {
		return err
	}

	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }()
	conn, err := db.Conn(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()
	if _, err := conn.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		return err
	}
	fmt.Println("perf: second SQLite connection holds the write lock")

	delDone := make(chan int, 1)
	go func() {
		// No client timeout: the delete waits as long as the lock is held.
		code, _ := do(ctx, http.DefaultClient, http.MethodDelete, base+"/api/v1/jobs/"+id, nil, "")
		delDone <- code
	}()
	// Status takes the same lock as the delete's transition, so a stuck
	// status call shows the delete is inside it.
	time.Sleep(100 * time.Millisecond)
	held := make(chan struct{})
	go func() { _ = eng.Status(); close(held) }()
	select {
	case <-held:
		_, _ = conn.ExecContext(ctx, "ROLLBACK")
		return errors.New("perf: engine lock is not held; the measurement would prove nothing")
	case <-time.After(200 * time.Millisecond):
		fmt.Println("perf: engine.Status blocked for 200 ms: DELETE holds the job lock")
	}

	start := time.Now()
	for _, p := range []string{"/healthz", "/readyz"} {
		if err := probe(ctx, c, base+p, n, "delete holds lock"); err != nil {
			return err
		}
	}
	window := time.Since(start)
	select {
	case code := <-delDone:
		return fmt.Errorf("perf: delete returned %d before the lock was released", code)
	default:
	}
	fmt.Printf("perf: delete still waiting after %v of probes\n", window.Round(time.Millisecond))
	if _, err := conn.ExecContext(ctx, "ROLLBACK"); err != nil {
		return err
	}
	<-held
	fmt.Printf("perf: lock released; DELETE -> %d\n", <-delDone)
	return nil
}

func probe(ctx context.Context, c *http.Client, url string, n int, label string) error {
	d := make([]time.Duration, n)
	for i := range d {
		t := time.Now()
		code, err := get(ctx, c, url)
		d[i] = time.Since(t)
		if err != nil {
			return err
		}
		if code != http.StatusOK {
			return fmt.Errorf("%s: %d", url, code)
		}
	}
	slices.Sort(d)
	q := func(p float64) time.Duration { return d[int(p*float64(n-1))] }
	fmt.Printf("perf: %-28s %-18s n=%d p50=%v p99=%v max=%v\n", url, label, n, q(0.50), q(0.99), d[n-1])
	return nil
}

func get(ctx context.Context, c *http.Client, url string) (int, error) {
	return do(ctx, c, http.MethodGet, url, nil, "")
}

func do(ctx context.Context, c *http.Client, method, url string, body []byte, ct string) (int, error) {
	req, err := http.NewRequestWithContext(ctx, method, url, bytes.NewReader(body))
	if err != nil {
		return 0, err
	}
	if ct != "" {
		req.Header.Set("Content-Type", ct)
	}
	resp, err := c.Do(req)
	if err != nil {
		return 0, err
	}
	defer func() { _ = resp.Body.Close() }()
	_, _ = io.Copy(io.Discard, resp.Body)
	return resp.StatusCode, nil
}

func addJob(ctx context.Context, c *http.Client, base string, nzb []byte) (string, error) {
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	fw, err := mw.CreateFormFile("nzb", "perf.nzb")
	if err != nil {
		return "", err
	}
	_, _ = fw.Write(nzb)
	_ = mw.Close()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/api/v1/jobs", &buf)
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", mw.FormDataContentType())
	resp, err := c.Do(req)
	if err != nil {
		return "", err
	}
	defer func() { _ = resp.Body.Close() }()
	b, _ := io.ReadAll(resp.Body)
	var r httpapi.AddResult
	if resp.StatusCode != http.StatusCreated {
		return "", fmt.Errorf("add: %d %s", resp.StatusCode, b)
	}
	if err := json.Unmarshal(b, &r); err != nil {
		return "", err
	}
	return r.Id, nil
}
