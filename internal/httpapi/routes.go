// Package httpapi is the HTTP surface: the native API under /api/v1, its
// OpenAPI document, health and readiness, /metrics and the web UI.
// openapi.yaml is the /api/v1 contract; openapi.gen.go holds its types.
package httpapi

import (
	"encoding/json"
	"errors"
	"io/fs"
	"log/slog"
	"net/http"
	"sync/atomic"

	"github.com/srliao/snzbd/internal/core/settings"
	"github.com/srliao/snzbd/internal/engine"
	"github.com/srliao/snzbd/internal/httpapi/internal/sabnzbd"
	"github.com/srliao/snzbd/internal/metrics"
)

type Option func(*api)

// WithLogger sets the logger for errors the API cannot map to a status.
func WithLogger(log *slog.Logger) Option {
	return func(a *api) { a.log = log }
}

// WithSABnzbd serves the SABnzbd API on /api. completeDir is the complete/
// root that Sonarr and Radarr resolve category folders against.
func WithSABnzbd(completeDir string, m *metrics.Set) Option {
	return func(a *api) { a.sab = sabnzbd.New(a.eng, completeDir, m) }
}

type api struct {
	eng  *engine.Engine
	diag func() Diagnostics
	log  *slog.Logger
	sab  http.Handler
}

// New returns the handler for every route. diag builds the diagnostics
// snapshot on each request; ready is set once startup reconcile is done.
func New(eng *engine.Engine, ui fs.FS, metrics http.Handler, diag func() Diagnostics, ready *atomic.Bool, opts ...Option) http.Handler {
	a := &api{eng: eng, diag: diag, log: slog.Default()}
	for _, o := range opts {
		o(a)
	}
	mux := http.NewServeMux()

	mux.HandleFunc("GET /api/v1/jobs", a.listJobs)
	mux.HandleFunc("POST /api/v1/jobs", a.addJob)
	mux.HandleFunc("GET /api/v1/jobs/{id}", a.getJob)
	mux.HandleFunc("DELETE /api/v1/jobs/{id}", a.deleteJob)
	mux.HandleFunc("GET /api/v1/jobs/{id}/report", a.getReport)
	mux.HandleFunc("GET /api/v1/history", a.listHistory)
	mux.HandleFunc("POST /api/v1/pause", a.setPaused(true))
	mux.HandleFunc("POST /api/v1/resume", a.setPaused(false))
	mux.HandleFunc("GET /api/v1/status", a.getStatus)
	mux.HandleFunc("GET /api/v1/settings", a.getSettings)
	mux.HandleFunc("PUT /api/v1/settings", a.putSettings)
	mux.HandleFunc("GET /api/v1/categories", a.listCategories)
	mux.HandleFunc("GET /api/v1/providers", a.listProviders)
	mux.HandleFunc("GET /api/v1/diagnostics", a.getDiagnostics)
	mux.HandleFunc("GET /api/v1/openapi.json", getOpenAPI)
	// Without this, an unknown API path would fall through to the UI.
	mux.HandleFunc("GET /api/", notFound)

	if a.sab != nil {
		// Methods are named because a bare "/api" conflicts with "GET /".
		mux.Handle("GET /api", a.sab)
		mux.Handle("POST /api", a.sab)
	}

	mux.HandleFunc("GET /healthz", healthz)
	mux.Handle("GET /readyz", readyz(ready))
	mux.Handle("GET /metrics", metrics)
	mux.Handle("GET /", spa(ui))
	return mux
}

func notFound(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusNotFound, Error{Error: "no such route"})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func (a *api) writeErr(w http.ResponseWriter, r *http.Request, err error) {
	var verr *settings.ValidationError
	switch {
	case errors.Is(err, engine.ErrInvalidNZB):
		writeJSON(w, http.StatusBadRequest, Error{Error: err.Error()})
	case errors.Is(err, engine.ErrNotFound):
		writeJSON(w, http.StatusNotFound, Error{Error: err.Error()})
	case errors.As(err, &verr):
		fields := make([]FieldError, len(verr.Fields))
		for i, f := range verr.Fields {
			fields[i] = FieldError{Field: f.Field, Message: f.Msg}
		}
		writeJSON(w, http.StatusUnprocessableEntity, Error{Error: err.Error(), Fields: &fields})
	case errors.Is(err, engine.ErrCrossDevice):
		writeJSON(w, http.StatusUnprocessableEntity, Error{Error: err.Error()})
	case errors.Is(err, engine.ErrShuttingDown):
		writeJSON(w, http.StatusServiceUnavailable, Error{Error: err.Error()})
	default:
		a.log.ErrorContext(r.Context(), "api request failed", "method", r.Method, "path", r.URL.Path, "err", err)
		writeJSON(w, http.StatusInternalServerError, Error{Error: "internal error"})
	}
}

func badRequest(w http.ResponseWriter, msg string) {
	writeJSON(w, http.StatusBadRequest, Error{Error: msg})
}
