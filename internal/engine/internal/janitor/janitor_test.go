package janitor

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/srliao/snzbd/internal/core/job"
	"github.com/srliao/snzbd/internal/core/settings"
)

var now = time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)

const day = 24 * time.Hour

func mk(state job.State, edit ...func(*job.Job)) job.Job {
	j := job.Job{ID: "j1", State: state, Source: job.SourceUI, OutputPath: "/c/tv/Show"}
	for _, e := range edit {
		e(&j)
	}
	return j
}

func purge(j *job.Job) { j.PurgePending = true }
func arr(j *job.Job)   { j.Source = job.SourceArr }
func finished(d time.Duration) func(*job.Job) {
	return func(j *job.Job) { j.Finished = now.Add(-d) }
}
func deletedAgo(d time.Duration) func(*job.Job) {
	return func(j *job.Job) { j.Deleted = now.Add(-d) }
}

func facts(edit ...func(*Facts)) Facts {
	f := Facts{CompleteReadable: true, Outputs: map[job.ID]Output{}}
	for _, e := range edit {
		e(&f)
	}
	return f
}

func inIncomplete(f *Facts) { f.Incomplete = append(f.Incomplete, "j1") }
func inStaging(f *Facts)    { f.Staging = append(f.Staging, "j1") }
func output(o Output) func(*Facts) {
	return func(f *Facts) { f.Outputs["j1"] = o }
}

func act(state job.State, k Kind) []Action {
	return []Action{{Job: "j1", ExpectedState: state, Kind: k}}
}

type row struct {
	name  string
	job   job.Job
	facts Facts
	want  []Action
}

// One row per row of the design section 7 reconcile table, plus the moving
// fallback and the startup-only removal of unknown items.
var reconcileRows = []row{
	{"queued waits", mk(job.Queued), facts(inIncomplete), nil},
	{"downloaded waits", mk(job.Downloaded), facts(inIncomplete), nil},
	{"downloading back to queued", mk(job.Downloading), facts(inIncomplete), act(job.Downloading, Requeue)},
	{"verifying restarts post-processing", mk(job.Verifying), facts(inStaging), act(job.Verifying, RestartPostProc)},
	{"repairing restarts post-processing", mk(job.Repairing), facts(inStaging), act(job.Repairing, RestartPostProc)},
	{"extracting restarts post-processing", mk(job.Extracting), facts(), act(job.Extracting, RestartPostProc)},
	{"moving with output present completes", mk(job.Moving), facts(output(OutputPresent)), act(job.Moving, FinishMove)},
	{"moving with output present and staging completes", mk(job.Moving), facts(output(OutputPresent), inStaging), act(job.Moving, FinishMove)},
	{"moving with output empty completes", mk(job.Moving), facts(output(OutputEmpty)), act(job.Moving, FinishMove)},
	{"moving with staging redoes publish", mk(job.Moving), facts(output(OutputMissing), inStaging), act(job.Moving, RedoPublish)},
	{"moving with nothing fails", mk(job.Moving), facts(output(OutputMissing)), act(job.Moving, FailPublish)},
	{"moving not probed is left alone", mk(job.Moving), facts(inStaging), nil},
	{"completed with incomplete folder removes it", mk(job.Completed), facts(inIncomplete), act(job.Completed, RemoveWork)},
	{"completed with staging folder removes it", mk(job.Completed), facts(inStaging), act(job.Completed, RemoveWork)},
	{"completed and clean", mk(job.Completed), facts(), nil},
	{"failed with incomplete folder removes it", mk(job.Failed), facts(inIncomplete), act(job.Failed, RemoveWork)},
	{"failed and clean", mk(job.Failed), facts(), nil},
	{"deleted with purge pending finishes the removal", mk(job.Deleted, purge), facts(inIncomplete), act(job.Deleted, FinishPurge)},
	{"deleted with a leftover folder removes it", mk(job.Deleted), facts(inIncomplete), act(job.Deleted, RemoveWork)},
	{"deleted and clean", mk(job.Deleted), facts(), nil},
	{"unknown items in incomplete and staging are removed", mk(job.Queued), facts(inIncomplete, func(f *Facts) {
		f.Incomplete = append(f.Incomplete, "stray")
		f.Staging = append(f.Staging, "j1", "other")
	}), []Action{{Kind: RemoveUnknownIncomplete, Entry: "stray"}, {Kind: RemoveUnknownStaging, Entry: "other"}}},
	{"unknown items in complete are not touched at startup", mk(job.Completed), facts(output(OutputPresent), func(f *Facts) {
		f.Complete = []string{"/c/tv/Show", "/c/tv/Stray"}
	}), nil},
}

func TestReconcile(t *testing.T) {
	for _, tt := range reconcileRows {
		t.Run(tt.name, func(t *testing.T) {
			if got := Reconcile(tt.facts, []job.Job{tt.job}); !slices.Equal(got, tt.want) {
				t.Errorf("Reconcile = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestReconcileCoversEveryState(t *testing.T) {
	for _, s := range job.States {
		if !slices.ContainsFunc(reconcileRows, func(r row) bool { return r.job.State == s }) {
			t.Errorf("no reconcile row for state %s", s)
		}
	}
}

var cfg = settings.Cleanup{Days: 14}

var optIn = settings.Cleanup{Days: 14, ArrDelete: true}

// One row per sweep rule, at a fixed clock.
var sweepRows = []struct {
	row
	cfg settings.Cleanup
}{
	{row{"ui job with output gone drops history", mk(job.Completed), facts(output(OutputMissing)), act(job.Completed, DropHistory)}, cfg},
	{row{"ui job with output empty drops history", mk(job.Completed), facts(output(OutputEmpty)), act(job.Completed, DropHistory)}, cfg},
	{row{"arr job the arr forgot drops history", mk(job.Completed, arr, finished(30*day)), facts(output(OutputMissing)), act(job.Completed, DropHistory)}, optIn},
	{row{"ui job with output present stays, however old", mk(job.Completed, finished(400*day)), facts(output(OutputPresent)), nil}, optIn},
	{row{"output not probed is left alone", mk(job.Completed, arr, finished(30*day)), facts(), nil}, optIn},
	{row{"arr job at exactly N days is not flagged", mk(job.Completed, arr, finished(14*day)), facts(output(OutputPresent)), nil}, cfg},
	{row{"arr job past N days is flagged", mk(job.Completed, arr, finished(14*day+time.Second)), facts(output(OutputPresent)), act(job.Completed, FlagStale)}, cfg},
	{row{"arr job past N days is deleted with the opt-in", mk(job.Completed, arr, finished(14*day+time.Second)), facts(output(OutputPresent)), act(job.Completed, DeleteStale)}, optIn},
	{row{"N comes from the settings", mk(job.Completed, arr, finished(3*day+time.Second)), facts(output(OutputPresent)), act(job.Completed, FlagStale)}, settings.Cleanup{Days: 3}},
	{row{"report kept before 14 days", mk(job.Deleted, deletedAgo(14*day-time.Second)), facts(), nil}, cfg},
	{row{"report expires at 14 days", mk(job.Deleted, deletedAgo(14*day)), facts(), act(job.Deleted, ExpireReport)}, cfg},
	{row{"report waits for a pending purge", mk(job.Deleted, purge, deletedAgo(30*day)), facts(inIncomplete), nil}, cfg},
	{row{"leftover incomplete of a completed job", mk(job.Completed), facts(inIncomplete, output(OutputPresent)), act(job.Completed, RemoveWork)}, cfg},
	{row{"leftover incomplete of a failed job", mk(job.Failed), facts(inIncomplete), act(job.Failed, RemoveWork)}, cfg},
	{row{"leftover staging of a deleted job", mk(job.Deleted, deletedAgo(day)), facts(inStaging), act(job.Deleted, RemoveWork)}, cfg},
	{row{"active jobs keep their folders", mk(job.Downloading), facts(inIncomplete), nil}, cfg},
	{row{"unknown items in incomplete and staging are startup-only", mk(job.Queued), facts(func(f *Facts) {
		f.Incomplete = []string{"stray"}
		f.Staging = []string{"other"}
	}), nil}, cfg},
	{row{"unknown items in complete are reported, never deleted", mk(job.Completed, arr, finished(30*day)), facts(output(OutputPresent), func(f *Facts) {
		f.Complete = []string{"/c/tv/Show", "/c/tv/Stray"}
	}), append(act(job.Completed, DeleteStale), Action{Kind: ReportUnknownComplete, Entry: "/c/tv/Stray"})}, optIn},
	{row{"a deleted job does not own its old output path", mk(job.Deleted, deletedAgo(day)), facts(func(f *Facts) {
		f.Complete = []string{"/c/tv/Show"}
	}), []Action{{Kind: ReportUnknownComplete, Entry: "/c/tv/Show"}}}, cfg},
}

func TestSweep(t *testing.T) {
	for _, tt := range sweepRows {
		t.Run(tt.name, func(t *testing.T) {
			if got := Sweep(tt.facts, []job.Job{tt.job}, now, tt.cfg); !slices.Equal(got, tt.want) {
				t.Errorf("Sweep = %v, want %v", got, tt.want)
			}
		})
	}
}

// space builds every combination of job and facts the rules read.
func space() []row {
	var out []row
	ages := []time.Duration{0, day, 14 * day, 30 * day}
	for _, s := range job.States {
		for _, src := range []job.Source{job.SourceUI, job.SourceArr} {
			for _, p := range []bool{false, true} {
				for _, age := range ages {
					for _, o := range []Output{OutputUnknown, OutputMissing, OutputEmpty, OutputPresent} {
						for mask := range 8 {
							j := job.Job{ID: "j1", State: s, Source: src, PurgePending: p,
								OutputPath: "/c/tv/Show", Finished: now.Add(-age), Deleted: now.Add(-age)}
							f := facts(output(o))
							if mask&1 != 0 {
								inIncomplete(&f)
							}
							if mask&2 != 0 {
								inStaging(&f)
							}
							if mask&4 != 0 {
								f.Incomplete = append(f.Incomplete, "stray")
								f.Staging = append(f.Staging, "stray")
								f.Complete = []string{"/c/tv/Show", "/c/tv/Stray"}
							}
							out = append(out, row{job: j, facts: f})
						}
					}
				}
			}
		}
	}
	return out
}

func TestUnreadableCompleteActsOnNothing(t *testing.T) {
	for _, c := range space() {
		c.facts.CompleteReadable = false
		for _, k := range []settings.Cleanup{cfg, optIn} {
			if got := Sweep(c.facts, []job.Job{c.job}, now, k); got != nil {
				t.Fatalf("Sweep(%+v, %+v) = %v, want nothing", c.facts, c.job, got)
			}
		}
		if got := Reconcile(c.facts, []job.Job{c.job}); got != nil {
			t.Fatalf("Reconcile(%+v, %+v) = %v, want nothing", c.facts, c.job, got)
		}
	}
}

func TestRulesHoldEverywhere(t *testing.T) {
	needsOutput := []Kind{FinishMove, RedoPublish, FailPublish, DropHistory, FlagStale, DeleteStale}
	for _, c := range space() {
		rec := Reconcile(c.facts, []job.Job{c.job})
		sw := Sweep(c.facts, []job.Job{c.job}, now, optIn)
		for _, a := range append(slices.Clone(rec), sw...) {
			if a.Job != "" && a.ExpectedState != c.job.State {
				t.Fatalf("%v expects %s, job is %s", a, a.ExpectedState, c.job.State)
			}
			if slices.Contains(needsOutput, a.Kind) && c.facts.Outputs["j1"] == OutputUnknown {
				t.Fatalf("%v acted on an unprobed output for %+v", a, c.job)
			}
			if slices.Contains(c.facts.Complete, a.Entry) && a.Kind != ReportUnknownComplete {
				t.Fatalf("%v names a complete/ entry", a)
			}
		}
		for _, a := range sw {
			if a.Kind == RemoveUnknownIncomplete || a.Kind == RemoveUnknownStaging {
				t.Fatalf("Sweep removed unknown %q; that is startup-only", a.Entry)
			}
		}
		for _, a := range rec {
			if a.Kind == ReportUnknownComplete {
				t.Fatalf("Reconcile reported %q; the poll owns complete/", a.Entry)
			}
		}
		if c.job.State == job.Queued || c.job.State == job.Downloaded {
			for _, a := range append(rec, sw...) {
				if a.Job != "" {
					t.Fatalf("%v acted on a waiting job", a)
				}
			}
		}
	}
}

func TestKindNames(t *testing.T) {
	seen := map[string]bool{}
	for k := Requeue; k <= ReportUnknownComplete; k++ {
		n := k.String()
		if n == "" || seen[n] || strings.HasPrefix(n, "kind(") {
			t.Errorf("kind %d has name %q", int(k), n)
		}
		seen[n] = true
	}
	if got := Kind(0).String(); got != "kind(0)" {
		t.Errorf("Kind(0) = %q", got)
	}
}
