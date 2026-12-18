package main

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"path/filepath"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"golang.org/x/sync/errgroup"

	"github.com/srliao/snzbd/internal/engine"
	"github.com/srliao/snzbd/internal/httpapi"
	"github.com/srliao/snzbd/internal/metrics"
	"github.com/srliao/snzbd/internal/store"
	"github.com/srliao/snzbd/internal/tools"
	"github.com/srliao/snzbd/internal/usenet"
	webui "github.com/srliao/snzbd/web"
)

const shutdownHTTP = 10 * time.Second

// run wires every package and stops them in order: HTTP first so no add
// arrives, then the engine drains and saves, then the pool closes.
func run(ctx context.Context, cfg config, log *slog.Logger) (err error) {
	// jobdir gives folders the setgid bit and complete/'s group; with this
	// umask the files the tools write are group-writable too.
	syscall.Umask(0o002)

	st, err := store.Open(ctx, filepath.Join(cfg.ConfigDir, "state.db"), store.WithLogger(log))
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, st.Close()) }()
	set, err := st.SeedAPIKey(ctx, cfg.SeedAPIKey)
	if err != nil {
		return err
	}
	reg := prometheus.NewRegistry()
	m, ready := metrics.New(reg), new(atomic.Bool)
	pool := usenet.New(set.Providers, m, log, poolOptions()...)
	eng, err := engine.New(st, pool, tools.New(log), cfg.Folders, m, log, engine.WithReady(ready))
	if err != nil {
		return err
	}
	diag := func() httpapi.Diagnostics { return diagnostics(pool.Snapshot(), eng.Status()) }
	h := httpapi.New(eng, webui.FS, promhttp.HandlerFor(reg, promhttp.HandlerOpts{}), diag, ready,
		httpapi.WithSABnzbd(cfg.Folders.Complete, m), httpapi.WithLogger(log))

	ln, err := new(net.ListenConfig).Listen(ctx, "tcp", cfg.Listen)
	if err != nil {
		return err
	}
	log.Info("listening", "addr", ln.Addr().String(), "providers", len(set.Providers))

	engCtx, stopEng := context.WithCancel(context.WithoutCancel(ctx))
	poolCtx, stopPool := context.WithCancel(context.WithoutCancel(ctx))
	g, gctx := errgroup.WithContext(ctx)
	g.Go(func() error { defer stopEng(); return serve(gctx, ln, h) })
	g.Go(func() error {
		defer stopPool()
		err := eng.Run(engCtx)
		// A stop that lands during startup reconcile is a clean exit.
		if errors.Is(err, context.Canceled) && engCtx.Err() != nil {
			return nil
		}
		return err
	})
	g.Go(func() error { return pool.Run(poolCtx) })
	return g.Wait()
}

func serve(ctx context.Context, ln net.Listener, h http.Handler) error {
	srv := &http.Server{Handler: h, ReadHeaderTimeout: 10 * time.Second}
	errc := make(chan error, 1)
	go func() { errc <- srv.Serve(ln) }()
	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
	}
	sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), shutdownHTTP)
	defer cancel()
	err := srv.Shutdown(sctx)
	if errors.Is(err, context.DeadlineExceeded) {
		err = srv.Close()
	}
	if serr := <-errc; !errors.Is(serr, http.ErrServerClosed) {
		err = errors.Join(err, serr)
	}
	return err
}
