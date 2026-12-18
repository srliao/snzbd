package store

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"go.uber.org/goleak"

	"github.com/srliao/snzbd/internal/core/job"
	"github.com/srliao/snzbd/internal/core/settings"
)

func TestMain(m *testing.M) { goleak.VerifyTestMain(m) }

func openAt(t *testing.T, file string, opts ...Option) *Store {
	t.Helper()
	s, err := Open(t.Context(), file, opts...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func newJob(id, key string) job.Job {
	return job.Job{
		ID: job.ID(id), Key: key, Name: id, Folder: id, Category: "tv", Source: job.SourceArr,
		State: job.Queued, Added: time.Unix(1_700_000_000, 123),
	}
}

func insert(t *testing.T, s *Store, j job.Job) job.Job {
	t.Helper()
	got, existed, err := s.InsertJobIfNew(t.Context(), j, []byte("<nzb>"+string(j.ID)+"</nzb>"))
	if err != nil || existed {
		t.Fatalf("insert %s: existed=%v err=%v", j.ID, existed, err)
	}
	return got
}

func move(t *testing.T, s *Store, j job.Job, to job.State) job.Job {
	t.Helper()
	from := j.State
	j.State = to
	if to == job.Deleted {
		j.Deleted = time.Unix(1_800_000_000, 0)
	}
	if err := s.UpdateState(t.Context(), from, j); err != nil {
		t.Fatalf("%s %s -> %s: %v", j.ID, from, to, err)
	}
	return j
}

func TestMigrationIsIdempotent(t *testing.T) {
	file := filepath.Join(t.TempDir(), "state.db")
	s, err := Open(t.Context(), file)
	if err != nil {
		t.Fatal(err)
	}
	j := insert(t, s, newJob("a", "k"))
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		s := openAt(t, file)
		var v, rows int
		if err := s.db.QueryRowContext(t.Context(), `SELECT version, (SELECT COUNT(*) FROM schema_version) FROM schema_version`).Scan(&v, &rows); err != nil {
			t.Fatal(err)
		}
		if v != 1 || rows != 1 {
			t.Fatalf("schema_version = %d in %d rows, want 1 in 1", v, rows)
		}
		jobs, err := s.Jobs(t.Context())
		if err != nil || len(jobs) != 1 || jobs[0].ID != j.ID {
			t.Fatalf("jobs after reopen = %v, %v", jobs, err)
		}
		var mode string
		if err := s.db.QueryRowContext(t.Context(), `PRAGMA journal_mode`).Scan(&mode); err != nil || mode != "wal" {
			t.Fatalf("journal_mode = %q, %v", mode, err)
		}
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

func TestInsertJobIfNew(t *testing.T) {
	for _, tc := range []struct {
		prior   job.State
		existed bool
	}{
		{job.Queued, true},
		{job.Downloading, true},
		{job.Completed, true},
		{job.Failed, false},
		{job.Deleted, false},
	} {
		t.Run(string(tc.prior), func(t *testing.T) {
			s := openAt(t, filepath.Join(t.TempDir(), "state.db"))
			first := insert(t, s, newJob("first", "k"))
			if tc.prior != job.Queued {
				if _, err := s.db.ExecContext(t.Context(), `UPDATE jobs SET state = ? WHERE id = 'first'`, tc.prior); err != nil {
					t.Fatal(err)
				}
				first.State = tc.prior
			}
			got, existed, err := s.InsertJobIfNew(t.Context(), newJob("retry", "k"), []byte("<nzb>retry</nzb>"))
			if err != nil {
				t.Fatal(err)
			}
			if existed != tc.existed {
				t.Fatalf("existed = %v, want %v", existed, tc.existed)
			}
			jobs, err := s.Jobs(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if tc.existed {
				if got.ID != "first" || len(jobs) != 1 {
					t.Fatalf("got %s with %d rows, want first with 1", got.ID, len(jobs))
				}
				return
			}
			if got.ID != "retry" || len(jobs) != 2 || got.Position <= first.Position {
				t.Fatalf("got %s at %d (first at %d) with %d rows", got.ID, got.Position, first.Position, len(jobs))
			}
			nzb, err := s.NZB(t.Context(), "retry")
			if err != nil || string(nzb) != "<nzb>retry</nzb>" {
				t.Fatalf("nzb = %q, %v", nzb, err)
			}
		})
	}
}

func TestJobRoundTrip(t *testing.T) {
	s := openAt(t, filepath.Join(t.TempDir(), "state.db"))
	j := insert(t, s, newJob("a", "k"))
	j.State, j.Reason = job.Failed, job.ReasonRepairFailed
	j.OutputName, j.OutputPath, j.Damaged = "Show.S01E01", "/data/complete/tv/Show.S01E01", true
	j.Finished = time.Unix(1_750_000_000, 456)
	if err := s.UpdateState(t.Context(), job.Queued, j); err != nil {
		t.Fatal(err)
	}
	jobs, err := s.Jobs(t.Context())
	if err != nil || len(jobs) != 1 {
		t.Fatalf("jobs = %v, %v", jobs, err)
	}
	got := jobs[0]
	if !got.Added.Equal(j.Added) || !got.Finished.Equal(j.Finished) || !got.Deleted.IsZero() {
		t.Fatalf("times = %v %v %v", got.Added, got.Finished, got.Deleted)
	}
	got.Added, got.Finished = j.Added, j.Finished
	if got != j {
		t.Fatalf("got %+v\nwant %+v", got, j)
	}
}

func TestUpdateStateCASLosesToConcurrentWriter(t *testing.T) {
	s := openAt(t, filepath.Join(t.TempDir(), "state.db"))
	j := insert(t, s, newJob("a", "k"))
	targets := []job.State{job.Downloading, job.Deleted, job.Failed, job.Downloading, job.Deleted, job.Failed, job.Downloading, job.Deleted}
	errs := make([]error, len(targets))
	var wg sync.WaitGroup
	for i, to := range targets {
		wg.Go(func() {
			next := j
			next.State = to
			errs[i] = s.UpdateState(context.Background(), job.Queued, next)
		})
	}
	wg.Wait()
	var won []job.State
	for i, err := range errs {
		switch {
		case err == nil:
			won = append(won, targets[i])
		case !errors.Is(err, ErrStateChanged):
			t.Fatalf("writer %d: %v", i, err)
		}
	}
	jobs, err := s.Jobs(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(won) != 1 || jobs[0].State != won[0] {
		t.Fatalf("winners %v, stored %s", won, jobs[0].State)
	}
}

func TestUpdateStateUnknownJob(t *testing.T) {
	s := openAt(t, filepath.Join(t.TempDir(), "state.db"))
	if err := s.UpdateState(t.Context(), job.Queued, newJob("ghost", "k")); !errors.Is(err, ErrNotFound) {
		t.Fatalf("err = %v, want ErrNotFound", err)
	}
	if err := s.RemoveJob(t.Context(), "ghost", job.Queued); !errors.Is(err, ErrNotFound) {
		t.Fatalf("err = %v, want ErrNotFound", err)
	}
}

func TestSaveProgressOnlyWhileDownloading(t *testing.T) {
	s := openAt(t, filepath.Join(t.TempDir(), "state.db"))
	queued := insert(t, s, newJob("queued", "k1"))
	active := move(t, s, insert(t, s, newJob("active", "k2")), job.Downloading)

	rejected, err := s.SaveProgress(t.Context(), []Progress{
		{JobID: queued.ID, Damaged: true, Done: map[int][]byte{0: {0xff}}},
		{JobID: active.ID, Damaged: true, Done: map[int][]byte{0: {0x0f}, 3: {0x01, 0x80}}},
		{JobID: "ghost", Done: map[int][]byte{0: {0xff}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(rejected) != "[queued ghost]" {
		t.Fatalf("rejected = %v", rejected)
	}
	p, err := s.Progress(t.Context(), queued.ID)
	if err != nil || p.Damaged || len(p.Done) != 0 {
		t.Fatalf("queued progress = %+v, %v", p, err)
	}
	p, err = s.Progress(t.Context(), active.ID)
	if err != nil || !p.Damaged || !bytes.Equal(p.Done[0], []byte{0x0f}) || !bytes.Equal(p.Done[3], []byte{0x01, 0x80}) {
		t.Fatalf("active progress = %+v, %v", p, err)
	}

	back := move(t, s, active, job.Queued)
	if p, _ := s.Progress(t.Context(), back.ID); len(p.Done) != 2 {
		t.Fatalf("bitmap lost on downloading -> queued: %+v", p)
	}
	failed := move(t, s, move(t, s, back, job.Downloading), job.Failed)
	if p, _ := s.Progress(t.Context(), failed.ID); len(p.Done) != 0 {
		t.Fatalf("progress kept after failed: %+v", p)
	}
}

func TestReportExpiresAfterDelete(t *testing.T) {
	s := openAt(t, filepath.Join(t.TempDir(), "state.db"))
	j := insert(t, s, newJob("a", "k"))
	if err := s.SaveReport(t.Context(), job.Report{JobID: "ghost"}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("report of unknown job: %v", err)
	}
	rep := job.Report{JobID: j.ID, Key: "k", Precheck: &job.Precheck{Checked: 10, Missing: 1},
		Stages: map[job.State]time.Duration{job.Downloading: time.Minute}}
	if err := s.SaveReport(t.Context(), rep); err != nil {
		t.Fatal(err)
	}
	if exp, _ := s.ReportExpiries(t.Context()); len(exp) != 0 {
		t.Fatalf("live report expires: %v", exp)
	}
	j = move(t, s, j, job.Deleted)
	want := j.Deleted.Add(reportRetention)
	exp, err := s.ReportExpiries(t.Context())
	if err != nil || !exp[j.ID].Equal(want) {
		t.Fatalf("expiries = %v, %v; want %v", exp, err, want)
	}
	rep.Precheck.Missing = 2
	if err := s.SaveReport(t.Context(), rep); err != nil {
		t.Fatal(err)
	}
	if exp, _ := s.ReportExpiries(t.Context()); !exp[j.ID].Equal(want) {
		t.Fatalf("resave moved expiry: %v", exp)
	}
	got, err := s.Report(t.Context(), j.ID)
	if err != nil || got.Precheck.Missing != 2 || got.Stages[job.Downloading] != time.Minute {
		t.Fatalf("report = %+v, %v", got, err)
	}
	if err := s.DeleteReport(t.Context(), j.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Report(t.Context(), j.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("report after delete: %v", err)
	}
}

func TestRemoveJob(t *testing.T) {
	s := openAt(t, filepath.Join(t.TempDir(), "state.db"))
	j := move(t, s, insert(t, s, newJob("a", "k")), job.Downloading)
	if _, err := s.SaveProgress(t.Context(), []Progress{{JobID: j.ID, Done: map[int][]byte{0: {1}}}}); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveReport(t.Context(), job.Report{JobID: j.ID}); err != nil {
		t.Fatal(err)
	}
	if err := s.RemoveJob(t.Context(), j.ID, job.Completed); !errors.Is(err, ErrStateChanged) {
		t.Fatalf("remove with stale state: %v", err)
	}
	if err := s.RemoveJob(t.Context(), j.ID, job.Downloading); err != nil {
		t.Fatal(err)
	}
	if _, err := s.NZB(t.Context(), j.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("nzb after remove: %v", err)
	}
	if _, err := s.Report(t.Context(), j.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("report after remove: %v", err)
	}
	var n int
	if err := s.db.QueryRowContext(t.Context(), `SELECT COUNT(*) FROM progress`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("progress rows after remove = %d, %v", n, err)
	}
}

func TestSettingsRoundTrip(t *testing.T) {
	file := filepath.Join(t.TempDir(), "state.db")
	s := openAt(t, file)
	got, err := s.Settings(t.Context())
	if err != nil || fmt.Sprintf("%#v", got) != fmt.Sprintf("%#v", settings.Default()) {
		t.Fatalf("empty store settings = %#v, %v", got, err)
	}
	want := settings.Settings{
		Providers: []settings.Provider{
			{Host: "news.example", Port: 563, User: "u", Password: "hunter2", Connections: 50, Group: 0, PipelineDepth: 4},
			{Host: "fill.example", Port: 443, User: "v", Password: "pa\"ss", Connections: 8, Group: 1, PipelineDepth: 2},
		},
		Categories: []settings.Category{{Name: "tv", Folder: "tv", Default: true}, {Name: "movies", Folder: "films"}},
		Cleanup:    settings.Cleanup{ArrDelete: true, Days: 7},
		APIKey:     "abc",
	}
	if err := s.SaveSettings(t.Context(), want); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	got, err = openAt(t, file).Settings(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if string(got.Providers[0].Password) != "hunter2" || string(got.Providers[1].Password) != "pa\"ss" || string(got.APIKey) != "abc" {
		t.Fatal("secrets did not round-trip")
	}
	if fmt.Sprintf("%#v", got) != fmt.Sprintf("%#v", want) {
		t.Fatalf("got %#v\nwant %#v", got, want)
	}
}

func TestSeedAPIKey(t *testing.T) {
	hexKey := regexp.MustCompile(`^[0-9a-f]{32}$`)
	for _, tc := range []struct {
		name, stored, seed string
		want               func(string) bool
		warn               bool
	}{
		{name: "empty store takes the env key", seed: "Kenv9", want: func(k string) bool { return k == "Kenv9" }},
		{name: "empty store without env generates", want: hexKey.MatchString},
		{name: "stored key wins over a different env", stored: "Kst0red", seed: "Kenv9", want: func(k string) bool { return k == "Kst0red" }, warn: true},
		{name: "same env is quiet", stored: "Kst0red", seed: "Kst0red", want: func(k string) bool { return k == "Kst0red" }},
		{name: "stored key without env", stored: "Kst0red", want: func(k string) bool { return k == "Kst0red" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var logs bytes.Buffer
			file := filepath.Join(t.TempDir(), "state.db")
			s := openAt(t, file, WithLogger(slog.New(slog.NewTextHandler(&logs, nil))))
			if tc.stored != "" {
				set := settings.Default()
				set.APIKey = settings.Secret(tc.stored)
				if err := s.SaveSettings(t.Context(), set); err != nil {
					t.Fatal(err)
				}
			}
			set, err := s.SeedAPIKey(t.Context(), tc.seed)
			if err != nil {
				t.Fatal(err)
			}
			key := string(set.APIKey)
			if !tc.want(key) {
				t.Fatalf("key = %q", key)
			}
			if warned := strings.Contains(logs.String(), "level=WARN"); warned != tc.warn {
				t.Fatalf("warned = %v, want %v: %s", warned, tc.warn, logs.String())
			}
			if strings.Contains(logs.String(), key) || (tc.seed != "" && strings.Contains(logs.String(), tc.seed)) {
				t.Fatalf("log leaks a key: %s", logs.String())
			}
			again, err := s.SeedAPIKey(t.Context(), "")
			if err != nil || string(again.APIKey) != key {
				t.Fatalf("second seed = %q, %v; want %q", string(again.APIKey), err, key)
			}
			if len(set.Categories) == 0 {
				t.Fatal("seeding dropped the default category")
			}
		})
	}
}
