package httpapi

import (
	"errors"
	"io"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/srliao/snzbd/internal/core/job"
	"github.com/srliao/snzbd/internal/engine"
)

// nzb.Parse has no input limit, so the upload is capped here.
const (
	maxNZB = 64 << 20
	// formSlack leaves room for the multipart fields around the file.
	formSlack = 1 << 20
)

const (
	defaultPerPage = 50
	maxPerPage     = 500
	maxPage        = 1 << 20
)

func (a *api) listJobs(w http.ResponseWriter, r *http.Request) {
	final, err := boolParam(r, "final")
	if err != nil {
		badRequest(w, err.Error())
		return
	}
	a.list(w, r, final)
}

func (a *api) listHistory(w http.ResponseWriter, r *http.Request) { a.list(w, r, true) }

func (a *api) list(w http.ResponseWriter, r *http.Request, final bool) {
	q := r.URL.Query()
	var state job.State
	if s := q.Get("state"); s != "" {
		var err error
		if state, err = job.ParseState(s); err != nil {
			badRequest(w, err.Error())
			return
		}
	}
	page, err := intParam(q.Get("page"), 1, 1, maxPage)
	if err != nil {
		badRequest(w, "page: "+err.Error())
		return
	}
	perPage, err := intParam(q.Get("per_page"), defaultPerPage, 1, maxPerPage)
	if err != nil {
		badRequest(w, "per_page: "+err.Error())
		return
	}
	views, err := a.eng.Jobs(r.Context(), engine.Filter{Final: final})
	if err != nil {
		a.writeErr(w, r, err)
		return
	}
	if state != "" {
		views = slices.DeleteFunc(views, func(v engine.JobView) bool { return v.State != state })
	}
	out := JobList{Jobs: []Job{}, Total: len(views), Page: page, PerPage: perPage}
	if start := (page - 1) * perPage; start < len(views) {
		for _, v := range views[start:min(start+perPage, len(views))] {
			out.Jobs = append(out.Jobs, jobDTO(v))
		}
	}
	writeJSON(w, http.StatusOK, out)
}

func (a *api) addJob(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, maxNZB+formSlack)
	if err := r.ParseMultipartForm(maxNZB); err != nil {
		if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
			tooLarge(w)
			return
		}
		badRequest(w, "multipart form: "+err.Error())
		return
	}
	defer func() { _ = r.MultipartForm.RemoveAll() }()
	f, hdr, err := r.FormFile("nzb")
	if err != nil {
		badRequest(w, "nzb: "+err.Error())
		return
	}
	defer func() { _ = f.Close() }()
	if hdr.Size > maxNZB {
		tooLarge(w)
		return
	}
	data, err := io.ReadAll(f)
	if err != nil {
		badRequest(w, "nzb: "+err.Error())
		return
	}
	in := engine.AddInput{Name: r.FormValue("name"), Category: r.FormValue("category"), Source: job.SourceUI}
	if in.Name == "" {
		in.Name = nameFromFile(hdr.Filename)
	}
	if p := r.FormValue("priority"); p != "" {
		if in.Priority, err = strconv.Atoi(p); err != nil {
			badRequest(w, "priority: not an integer")
			return
		}
	}
	id, existed, err := a.eng.Add(r.Context(), data, in)
	if err != nil {
		a.writeErr(w, r, err)
		return
	}
	status := http.StatusCreated
	if existed {
		status = http.StatusOK
	}
	writeJSON(w, status, AddResult{Id: string(id), Existed: existed})
}

func (a *api) getJob(w http.ResponseWriter, r *http.Request) {
	id := job.ID(r.PathValue("id"))
	for _, final := range []bool{false, true} {
		views, err := a.eng.Jobs(r.Context(), engine.Filter{Final: final})
		if err != nil {
			a.writeErr(w, r, err)
			return
		}
		if i := slices.IndexFunc(views, func(v engine.JobView) bool { return v.ID == id }); i >= 0 {
			writeJSON(w, http.StatusOK, jobDTO(views[i]))
			return
		}
	}
	a.writeErr(w, r, engine.ErrNotFound)
}

func (a *api) deleteJob(w http.ResponseWriter, r *http.Request) {
	files, err := boolParam(r, "files")
	if err != nil {
		badRequest(w, err.Error())
		return
	}
	var opts []engine.DeleteOption
	if files {
		opts = append(opts, engine.WithFiles)
	}
	if err := a.eng.Delete(r.Context(), job.ID(r.PathValue("id")), opts...); err != nil {
		a.writeErr(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (a *api) getReport(w http.ResponseWriter, r *http.Request) {
	rep, err := a.eng.Report(r.Context(), job.ID(r.PathValue("id")))
	if err != nil {
		a.writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, reportDTO(rep))
}

func tooLarge(w http.ResponseWriter) {
	writeJSON(w, http.StatusRequestEntityTooLarge, Error{Error: "nzb: larger than 64 MiB"})
}

func nameFromFile(name string) string {
	if strings.EqualFold(name[max(len(name)-4, 0):], ".nzb") {
		return name[:len(name)-4]
	}
	return name
}

func boolParam(r *http.Request, name string) (bool, error) {
	s := r.URL.Query().Get(name)
	if s == "" {
		return false, nil
	}
	b, err := strconv.ParseBool(s)
	if err != nil {
		return false, errors.New(name + ": not a boolean")
	}
	return b, nil
}

func intParam(s string, def, lo, hi int) (int, error) {
	if s == "" {
		return def, nil
	}
	n, err := strconv.Atoi(s)
	if err != nil || n < lo || n > hi {
		return 0, errors.New("must be an integer from " + strconv.Itoa(lo) + " to " + strconv.Itoa(hi))
	}
	return n, nil
}

func jobDTO(v engine.JobView) Job {
	j := Job{
		Id: string(v.ID), Name: v.Name, Category: v.Category, Source: Source(v.Source), Priority: v.Priority,
		State: JobState(v.State), Paused: v.Paused, Size: v.Size, Downloaded: v.Downloaded, Percent: v.Percent,
		TimeLeft: v.TimeLeft.Seconds(), OutputName: v.OutputName, OutputPath: v.OutputPath, Stale: v.Stale,
		Added: v.Added,
	}
	if v.Reason != "" {
		reason := JobReason(v.Reason)
		j.Reason = &reason
	}
	if !v.Finished.IsZero() {
		j.Finished = &v.Finished
	}
	return j
}

func reportDTO(r job.Report) Report {
	out := Report{
		JobId: string(r.JobID), Added: r.Added, Source: Source(r.Source), Key: r.Key,
		PublishFixes:      r.PublishFixes,
		MissingByProvider: map[string]int{},
		ToolRuns:          make([]ToolRun, len(r.ToolRuns)),
		Stages:            make(map[string]float64, len(r.Stages)),
	}
	for p, n := range r.MissingByProvider {
		out.MissingByProvider[p] = n
	}
	for i, t := range r.ToolRuns {
		out.ToolRuns[i] = ToolRun{
			Tool: t.Tool, Args: append([]string{}, t.Args...), ExitCode: t.ExitCode,
			Duration: t.Duration.Seconds(), OutputTail: t.OutputTail,
		}
	}
	for s, d := range r.Stages {
		out.Stages[string(s)] = d.Seconds()
	}
	if r.Precheck != nil {
		out.Precheck = &Precheck{Checked: r.Precheck.Checked, Missing: r.Precheck.Missing}
	}
	if r.Par2 != nil {
		out.Par2 = &Par2Blocks{Needed: r.Par2.Needed, Available: r.Par2.Available}
	}
	if r.Reason != "" {
		reason := JobReason(r.Reason)
		out.Reason = &reason
	}
	return out
}

func (a *api) setPaused(paused bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if err := a.eng.SetPaused(r.Context(), paused); err != nil {
			a.writeErr(w, r, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}

func (a *api) getStatus(w http.ResponseWriter, _ *http.Request) {
	s := a.eng.Status()
	writeJSON(w, http.StatusOK, Status{
		PauseReasons: pauseReasons(s.PauseReasons),
		Speed:        s.Speed,
		IdleReason:   IdleReason(s.Idle),
		Remaining:    s.Remaining,
		TimeLeft:     s.TimeLeft.Seconds(),
		FreeSpace:    int64(min(s.FreeSpace, math.MaxInt64)),
	})
}

func pauseReasons(rs []engine.PauseReason) []PauseReason {
	out := make([]PauseReason, len(rs))
	for i, r := range rs {
		out[i] = PauseReason(r)
	}
	return out
}
