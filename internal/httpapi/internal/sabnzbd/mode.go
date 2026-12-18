// Package sabnzbd is SABnzbd 5.2's wire format for the calls Sonarr and
// Radarr make: field names, status strings, error texts and the API-key
// check. It maps engine.JobView and settings to those fields.
package sabnzbd

import (
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/srliao/snzbd/internal/engine"
	"github.com/srliao/snzbd/internal/metrics"
)

// version is the SABnzbd release whose wire format this package copies.
// Sonarr and Radarr gate features on it.
const version = "5.2.0"

const (
	msgKeyRequired  = "API Key Required"
	msgKeyIncorrect = "API Key Incorrect"
	msgNoValue      = "expects one parameter"
	msgNotImpl      = "not implemented"
)

// nzb.Parse has no input limit, so the upload is capped here.
const (
	maxNZB    = 64 << 20
	formSlack = 1 << 20
)

type handler struct {
	eng      *engine.Engine
	complete string
	m        *metrics.Set
}

// call is one SABnzbd API call. It returns the JSON body, or an error
// whose text SABnzbd would put in {"status": false, "error": ...}.
type call struct {
	mode metrics.SABMode
	run  func(*handler, *http.Request) (any, error)
}

type callKey struct{ mode, name string }

// calls is keyed like SABnzbd's own table: a (mode, name) entry wins, and
// otherwise the name is ignored, so mode=queue&name=x returns the queue.
var calls = map[callKey]call{
	{"addfile", ""}:       {metrics.SABAddFile, (*handler).addFile},
	{"queue", ""}:         {metrics.SABQueue, (*handler).queue},
	{"queue", "delete"}:   {metrics.SABQueueDelete, (*handler).queueDelete},
	{"history", ""}:       {metrics.SABHistory, (*handler).history},
	{"history", "delete"}: {metrics.SABHistoryDelete, (*handler).historyDelete},
	{"version", ""}:       {metrics.SABVersion, (*handler).version},
	{"get_config", ""}:    {metrics.SABGetConfig, (*handler).getConfig},
	{"fullstatus", ""}:    {metrics.SABFullStatus, (*handler).fullStatus},
}

var notImplemented = call{metrics.SABOther, func(*handler, *http.Request) (any, error) { return nil, badRequest(msgNotImpl) }}

// New returns the handler for /api. completeDir is the complete/ root that
// Sonarr and Radarr resolve category folders against.
func New(eng *engine.Engine, completeDir string, m *metrics.Set) http.Handler {
	return &handler{eng: eng, complete: completeDir, m: m}
}

// badRequest is an error SABnzbd reports in the body with status 200.
type badRequest string

func (e badRequest) Error() string { return string(e) }

func (h *handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if err := parseForm(w, r); err != nil {
		h.m.SABCall(metrics.SABOther, metrics.SABBadRequest)
		if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
			writeJSON(w, http.StatusRequestEntityTooLarge, failure("nzb: larger than 64 MiB"))
			return
		}
		writeJSON(w, http.StatusOK, failure(err.Error()))
		return
	}
	mode, name := r.Form.Get("mode"), r.Form.Get("name")
	c, ok := calls[callKey{mode, name}]
	if !ok {
		if c, ok = calls[callKey{mode, ""}]; !ok {
			c = notImplemented
		}
	}
	if mode != "version" {
		if msg := h.checkKey(r.Form.Get("apikey")); msg != "" {
			h.m.SABCall(c.mode, metrics.SABAuthError)
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			w.WriteHeader(http.StatusForbidden)
			_, _ = io.WriteString(w, msg)
			return
		}
	}
	body, err := c.run(h, r)
	var bad badRequest
	switch {
	case errors.As(err, &bad):
		h.m.SABCall(c.mode, metrics.SABBadRequest)
		writeJSON(w, http.StatusOK, failure(err.Error()))
	case err != nil:
		h.m.SABCall(c.mode, metrics.SABError)
		writeJSON(w, http.StatusOK, failure(err.Error()))
	default:
		h.m.SABCall(c.mode, metrics.SABOK)
		writeJSON(w, http.StatusOK, body)
	}
}

// checkKey reads the key from the settings on every request, so a new key
// applies without a restart.
func (h *handler) checkKey(got string) string {
	if got == "" {
		return msgKeyRequired
	}
	want := string(h.eng.Settings().APIKey)
	if want == "" || subtle.ConstantTimeCompare([]byte(got), []byte(want)) != 1 {
		return msgKeyIncorrect
	}
	return ""
}

func parseForm(w http.ResponseWriter, r *http.Request) error {
	if r.Method == http.MethodPost {
		r.Body = http.MaxBytesReader(w, r.Body, maxNZB+formSlack)
	}
	if strings.HasPrefix(r.Header.Get("Content-Type"), "multipart/form-data") {
		return r.ParseMultipartForm(maxNZB + formSlack)
	}
	return r.ParseForm()
}

type status struct {
	Status bool   `json:"status"`
	Error  string `json:"error,omitempty"`
}

func failure(msg string) status { return status{Error: msg} }

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}
