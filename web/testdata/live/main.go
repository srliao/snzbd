// Command live serves the built web UI (webui.FS) through httpapi over the
// real engine with enginetest fakes, for drive.mjs. It writes fixture.nzb
// into -work. The last segment of the fixture's archive stalls, so a job
// added from it stays in the queue, downloading.
//
//	(cd web && pnpm build) && go run ./web/testdata/live -work DIR -addr 127.0.0.1:8412
package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"

	"github.com/srliao/snzbd/internal/core/settings"
	"github.com/srliao/snzbd/internal/engine"
	"github.com/srliao/snzbd/internal/engine/enginetest"
	"github.com/srliao/snzbd/internal/httpapi"
	"github.com/srliao/snzbd/internal/metrics"
	"github.com/srliao/snzbd/internal/store"
	webui "github.com/srliao/snzbd/web"
)

func main() {
	work := flag.String("work", "", "empty folder for the fixture, the state and the three roots")
	addr := flag.String("addr", "127.0.0.1:0", "listen address")
	flag.Parse()
	if *work == "" {
		fail(errors.New("-work is required"))
	}
	if err := run(*work, *addr); err != nil {
		fail(err)
	}
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, "live:", err)
	os.Exit(1)
}

func run(work, addr string) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	const seg = 64 << 10
	pool := enginetest.NewPool(16)
	archive := enginetest.Archive("movie.mkv", bytes.Repeat([]byte("snzbd live movie bytes\n"), 100_000))
	nzb := pool.Post(seg, enginetest.File{Name: "Some.Movie.2026.rar", Data: archive})
	pool.Stall("Some.Movie.2026.rar", (len(archive)-1)/seg)
	if err := os.MkdirAll(work, 0o775); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(work, "Some.Movie.2026.nzb"), nzb, 0o664); err != nil {
		return err
	}

	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	st, err := store.Open(ctx, filepath.Join(work, "state.db"))
	if err != nil {
		return err
	}
	defer func() { _ = st.Close() }()
	set := settings.Default()
	set.APIKey = "live"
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
	diag := func() httpapi.Diagnostics { return httpapi.Diagnostics{} }
	h := httpapi.New(eng, webui.FS, promhttp.HandlerFor(reg, promhttp.HandlerOpts{}), diag, ready, httpapi.WithLogger(log))
	srv := &http.Server{Handler: h, ReadHeaderTimeout: 5 * time.Second}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	fmt.Printf("listening on http://%s\nfixture: %s\n", ln.Addr(), filepath.Join(work, "Some.Movie.2026.nzb"))

	engCtx, stopEng := context.WithCancel(context.WithoutCancel(ctx))
	engDone := make(chan error, 1)
	go func() { engDone <- eng.Run(engCtx) }()
	srvDone := make(chan error, 1)
	go func() { srvDone <- srv.Serve(ln) }()

	select {
	case <-ctx.Done():
	case err = <-srvDone:
	}
	shutCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	err = errors.Join(err, srv.Shutdown(shutCtx))
	stopEng()
	pool.Release()
	if errors.Is(err, http.ErrServerClosed) {
		err = nil
	}
	return errors.Join(err, <-engDone)
}
