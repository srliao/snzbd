package postproc

import (
	"context"
	cryptorand "crypto/rand"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/srliao/snzbd/internal/core/job"
	"github.com/srliao/snzbd/internal/metrics"
)

const fixtures = "../../../core/par2/testdata"

// fakeTools keeps the tools seam's contract: Unpack checks every entry
// before it writes any, and known failures are *job.ReasonError.
type fakeTools struct {
	damaged   bool
	encrypted bool
	// entries maps an archive's base name to the entries it holds.
	entries map[string][]string
	// repair, when set, stands in for the files par2 repair rewrites.
	repair func()
	calls  []string
}

func (f *fakeTools) Verify(_ context.Context, par2 string, extra ...string) (bool, job.ToolRun, error) {
	f.calls = append(f.calls, "verify "+filepath.Base(par2))
	return f.damaged, job.ToolRun{Tool: "par2"}, nil
}

func (f *fakeTools) Repair(_ context.Context, par2 string, extra ...string) (job.ToolRun, error) {
	f.calls = append(f.calls, "repair "+filepath.Base(par2))
	if f.repair != nil {
		f.repair()
	}
	return job.ToolRun{Tool: "par2"}, nil
}

func (f *fakeTools) Unpack(_ context.Context, archive, dest string, check func(string) error) (job.ToolRun, error) {
	f.calls = append(f.calls, "unpack "+filepath.Base(archive))
	run := job.ToolRun{Tool: "unrar"}
	if f.encrypted {
		return run, &job.ReasonError{Reason: job.ReasonEncrypted}
	}
	entries := f.entries[filepath.Base(archive)]
	for _, e := range entries {
		if err := check(e); err != nil {
			return run, &job.ReasonError{Reason: job.ReasonUnsafeEntry, Err: err}
		}
	}
	for _, e := range entries {
		p := filepath.Join(dest, e)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			return run, err
		}
		if err := os.WriteFile(p, []byte(e), 0o644); err != nil {
			return run, err
		}
	}
	return run, nil
}

type env struct {
	in      Input
	tools   *fakeTools
	p       *Processor
	reg     *prometheus.Registry
	entered []job.State
}

func newEnv(t *testing.T, fixture string) *env {
	t.Helper()
	base := t.TempDir()
	e := &env{tools: &fakeTools{}, reg: prometheus.NewRegistry()}
	e.in = Input{
		Log:   slog.New(slog.NewTextHandler(io.Discard, nil)),
		Dir:   filepath.Join(base, "incomplete"),
		Stage: filepath.Join(base, "staging"),
		Enter: func(s job.State) error { e.entered = append(e.entered, s); return nil },
	}
	for _, d := range []string{e.in.Dir, e.in.Stage} {
		if err := os.Mkdir(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if fixture != "" {
		src := filepath.Join(fixtures, fixture)
		ents, err := os.ReadDir(src)
		if err != nil {
			t.Fatal(err)
		}
		for _, ent := range ents {
			b, err := os.ReadFile(filepath.Join(src, ent.Name()))
			if err != nil {
				t.Fatal(err)
			}
			e.write(t, ent.Name(), b)
		}
	}
	e.p = New(e.tools, metrics.New(e.reg))
	return e
}

func (e *env) write(t *testing.T, name string, b []byte) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(e.in.Dir, name), b, 0o644); err != nil {
		t.Fatal(err)
	}
}

func (e *env) run(t *testing.T) Outcome {
	t.Helper()
	return e.p.Run(context.Background(), e.in)
}

func names(files []File) []string {
	var out []string
	for _, f := range files {
		out = append(out, f.Name)
	}
	return out
}

func reason(err error) job.Reason {
	var re *job.ReasonError
	if errors.As(err, &re) {
		return re.Reason
	}
	return ""
}

func TestCleanTallySkipsPar2(t *testing.T) {
	e := newEnv(t, "set1")
	out := e.run(t)
	if out.Err != nil {
		t.Fatal(out.Err)
	}
	if len(e.tools.calls) != 0 {
		t.Fatalf("tool calls %v, want none", e.tools.calls)
	}
	want := []File{{Name: "show.s01e01.mkv", From: "show.s01e01.mkv"}, {Name: "show.s01e01.nfo", From: "show.s01e01.nfo"}}
	if !slices.Equal(out.Files, want) {
		t.Fatalf("files %v, want %v", out.Files, want)
	}
	if !slices.Equal(e.entered, []job.State{job.Extracting}) {
		t.Fatalf("entered %v", e.entered)
	}
}

func TestForcedVerifyFindsVolumes(t *testing.T) {
	e := newEnv(t, "set1")
	e.in.ForceVerify = true
	out := e.run(t)
	if out.Err != nil {
		t.Fatal(out.Err)
	}
	if len(e.tools.calls) != 1 || !strings.HasPrefix(e.tools.calls[0], "verify ") {
		t.Fatalf("calls %v, want one verify", e.tools.calls)
	}
	index := strings.TrimPrefix(e.tools.calls[0], "verify ")
	base := strings.TrimSuffix(index, ".par2")
	vols, _ := filepath.Glob(filepath.Join(e.in.Dir, base+".*.par2"))
	if len(vols) != 4 {
		t.Fatalf("verify sees %d volumes beside %s, want 4", len(vols), index)
	}
	if len(out.Runs) != 1 || toolRuns(t, e.reg) != 1 {
		t.Fatalf("runs %d, metric %v", len(out.Runs), toolRuns(t, e.reg))
	}
}

func TestDamagedRepairs(t *testing.T) {
	e := newEnv(t, "set1")
	e.in.Damaged = true
	e.tools.damaged = true
	out := e.run(t)
	if out.Err != nil {
		t.Fatal(out.Err)
	}
	if len(e.tools.calls) != 2 || !strings.HasPrefix(e.tools.calls[1], "repair ") {
		t.Fatalf("calls %v, want verify then repair", e.tools.calls)
	}
	if !slices.Equal(e.entered, []job.State{job.Repairing, job.Extracting}) {
		t.Fatalf("entered %v", e.entered)
	}
	if toolRuns(t, e.reg) != 2 {
		t.Fatalf("tool run metric %v, want 2", toolRuns(t, e.reg))
	}
}

func TestObfuscatedNamesRestored(t *testing.T) {
	e := newEnv(t, "obfuscated")
	e.in.ForceVerify = true
	for range 2 {
		out := e.run(t)
		if out.Err != nil {
			t.Fatal(out.Err)
		}
		want := []File{{Name: "show.s01e02.mkv", From: "show.s01e02.mkv"}}
		if !slices.Equal(out.Files, want) {
			t.Fatalf("files %v, want %v", out.Files, want)
		}
		got, err := os.ReadFile(filepath.Join(e.in.Dir, "show.s01e02.mkv"))
		if err != nil {
			t.Fatal(err)
		}
		posted, _ := os.ReadFile(filepath.Join(fixtures, "obfuscated", "7d793037a0760186"))
		if string(got) != string(posted) {
			t.Fatal("restored name holds other bytes than the posted file")
		}
	}
	if n := strings.Count(strings.Join(e.tools.calls, "\n"), "verify"); n != 2 {
		t.Fatalf("calls %v", e.tools.calls)
	}
}

func rar(body string) []byte { return append([]byte("Rar!\x1a\x07\x01\x00"), body...) }

func TestFinalListHasOnlyFinalFiles(t *testing.T) {
	e := newEnv(t, "set1")
	e.write(t, "movie.part01.rar", rar("1"))
	e.write(t, "movie.part02.rar", rar("2"))
	e.write(t, "old.rar", rar("a"))
	e.write(t, "old.r00", rar("b"))
	e.write(t, "box.7z.001", []byte("7z\xbc\xaf\x27\x1c"))
	e.write(t, "box.7z.002", []byte("tail"))
	e.write(t, "obfuscated", rar("c"))
	e.write(t, "release.nzb", []byte("<nzb/>"))
	e.write(t, "show.s01e01.mkv.1", []byte("backup"))
	e.write(t, "renamed.par2", []byte("not really par2"))
	e.tools.entries = map[string][]string{
		"movie.part01.rar": {"Movie/movie.mkv", "Movie/Subs/en.srt"},
		"old.rar":          {"old.mkv"},
		"box.7z.001":       {"box.iso"},
		"obfuscated":       {"other.mkv"},
	}
	out := e.run(t)
	if out.Err != nil {
		t.Fatal(out.Err)
	}
	want := []string{"Movie/Subs/en.srt", "Movie/movie.mkv", "box.iso", "old.mkv", "other.mkv", "show.s01e01.mkv", "show.s01e01.nfo"}
	if got := names(out.Files); !slices.Equal(got, want) {
		t.Fatalf("files %v, want %v", got, want)
	}
	if got := slices.Sorted(slices.Values(e.tools.calls)); len(got) != 4 {
		t.Fatalf("unpack calls %v, want one per first volume", got)
	}
}

func TestUnsafeEntryFailsBeforeExtract(t *testing.T) {
	for _, entry := range []string{"../../x", "/etc/x", `a\..\..\x`} {
		e := newEnv(t, "")
		e.write(t, "a.rar", rar(""))
		e.tools.entries = map[string][]string{"a.rar": {"ok.mkv", entry}}
		out := e.run(t)
		if reason(out.Err) != job.ReasonUnsafeEntry {
			t.Fatalf("%q: err %v, want unsafe_entry", entry, out.Err)
		}
		if ents, _ := os.ReadDir(e.in.Stage); len(ents) != 0 {
			t.Fatalf("%q: staging holds %v", entry, ents)
		}
		if out.Files != nil {
			t.Fatalf("%q: files %v", entry, out.Files)
		}
	}
}

func TestEncryptedFails(t *testing.T) {
	e := newEnv(t, "")
	e.write(t, "a.rar", rar(""))
	e.tools.encrypted = true
	out := e.run(t)
	if reason(out.Err) != job.ReasonEncrypted {
		t.Fatalf("err %v, want encrypted", out.Err)
	}
	if len(out.Runs) != 1 {
		t.Fatalf("runs %v, want the unpack run", out.Runs)
	}
}

func TestEnterErrorStops(t *testing.T) {
	e := newEnv(t, "")
	e.write(t, "a.rar", rar(""))
	stop := errors.New("deleted")
	e.in.Enter = func(job.State) error { return stop }
	if out := e.run(t); !errors.Is(out.Err, stop) || len(e.tools.calls) != 0 {
		t.Fatalf("err %v, calls %v", out.Err, e.tools.calls)
	}
}

func TestAdoptedNameAvoidsUnpacked(t *testing.T) {
	e := newEnv(t, "")
	e.write(t, "a.rar", rar(""))
	e.write(t, "readme.txt", []byte("posted"))
	e.tools.entries = map[string][]string{"a.rar": {"readme.txt"}}
	out := e.run(t)
	want := []File{{Name: "readme.txt"}, {Name: "readme.txt.1", From: "readme.txt"}}
	if out.Err != nil || !slices.Equal(out.Files, want) {
		t.Fatalf("files %v err %v, want %v", out.Files, out.Err, want)
	}
}

func toolRuns(t *testing.T, reg *prometheus.Registry) float64 {
	t.Helper()
	mfs, err := reg.Gather()
	if err != nil {
		t.Fatal(err)
	}
	var n float64
	for _, mf := range mfs {
		if mf.GetName() == "snzbd_tool_runs_total" {
			for _, m := range mf.GetMetric() {
				n += m.GetCounter().GetValue()
			}
		}
	}
	return n
}

// After a repair, the posted file still holds the damaged bytes beside the
// rebuilt real-name file. A restart must not offer it as a final file.
func TestRestartAfterRepair(t *testing.T) {
	e := newEnv(t, "obfuscated")
	e.in.Damaged = true
	e.tools.damaged = true
	posted := filepath.Join(e.in.Dir, "7d793037a0760186")
	real := filepath.Join(e.in.Dir, "show.s01e02.mkv")
	e.tools.repair = func() {
		b, err := os.ReadFile(real)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(real); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(real, b, 0o644); err != nil {
			t.Fatal(err)
		}
		b[len(b)-1] ^= 0xff
		if err := os.WriteFile(posted, b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want := []File{{Name: "show.s01e02.mkv", From: "show.s01e02.mkv"}}
	for _, damaged := range []bool{true, false} {
		e.tools.damaged = damaged
		e.in.ForceVerify = true
		out := e.run(t)
		if out.Err != nil || !slices.Equal(out.Files, want) {
			t.Fatalf("damaged=%v: files %v err %v, want %v", damaged, out.Files, out.Err, want)
		}
	}
}

// Damage in the first 16 KiB hides the posted file from the par2 name
// match, so repair rebuilds the real name beside it. The damaged copy is
// neither unpacked nor a final file, on the first run or a restart. An
// unprotected extra file stays final.
func TestHeadDamagedCopySuperseded(t *testing.T) {
	for name, damage := range map[string]func([]byte){
		"zeroed":         func(b []byte) { clear(b[:5000]) },
		"looks like rar": func(b []byte) { copy(b, rar("")) },
	} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t, "obfuscated")
			posted := filepath.Join(e.in.Dir, "7d793037a0760186")
			good, err := os.ReadFile(posted)
			if err != nil {
				t.Fatal(err)
			}
			bad := slices.Clone(good)
			damage(bad)
			e.write(t, "7d793037a0760186", bad)
			e.write(t, "notes.srt", []byte("1\n00:00:01,000 --> 00:00:02,000\nhi\n"))
			e.tools.repair = func() { e.write(t, "show.s01e02.mkv", good) }
			e.in.Damaged = true
			e.tools.damaged = true
			want := []File{{Name: "notes.srt", From: "notes.srt"}, {Name: "show.s01e02.mkv", From: "show.s01e02.mkv"}}
			for _, restart := range []bool{false, true} {
				e.in.ForceVerify = restart
				out := e.run(t)
				if out.Err != nil || !slices.Equal(out.Files, want) {
					t.Fatalf("restart=%v: files %v err %v, want %v", restart, out.Files, out.Err, want)
				}
				for _, c := range e.tools.calls {
					if strings.HasPrefix(c, "unpack") {
						t.Fatalf("restart=%v: calls %v", restart, e.tools.calls)
					}
				}
				e.tools.damaged = false
			}
		})
	}
}

// A file that only shares some bytes with a par2 file is not a damaged
// copy of it and stays final.
func TestUnrelatedFileKept(t *testing.T) {
	real, err := os.ReadFile(filepath.Join(fixtures, "obfuscated", "7d793037a0760186"))
	if err != nil {
		t.Fatal(err)
	}
	noise := func(n int) []byte {
		b := make([]byte, n)
		_, _ = cryptorand.Read(b)
		return b
	}
	for name, extra := range map[string][]byte{
		"prefix sample":                slices.Clone(real[:30000]),
		"tiny prefix":                  slices.Clone(real[:100]),
		"same first 4 KiB, other size": append(slices.Clone(real[:4096]), noise(100000)...),
		"same size, same first 4 KiB": func() []byte {
			b := noise(len(real))
			copy(b, real[:4096])
			return b
		}(),
		"zeros with one window of the real file": func() []byte {
			b := make([]byte, len(real))
			copy(b[30000:], real[30000:34096])
			return b
		}(),
	} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t, "obfuscated")
			e.write(t, "extra.bin", extra)
			e.in.ForceVerify = true
			out := e.run(t)
			want := []File{{Name: "extra.bin", From: "extra.bin"}, {Name: "show.s01e02.mkv", From: "show.s01e02.mkv"}}
			if out.Err != nil || !slices.Equal(out.Files, want) {
				t.Fatalf("files %v err %v, want %v", out.Files, out.Err, want)
			}
		})
	}
}

// On a restart the posted name sits beside its real-name link. A sample
// with the same first 16 KiB, listed before it, neither hides the posted
// copy nor is taken for one.
func TestRestartKeepsSameHeadSample(t *testing.T) {
	e := newEnv(t, "obfuscated")
	if out := e.run(t); out.Err != nil {
		t.Fatal(out.Err)
	}
	real, err := os.ReadFile(filepath.Join(fixtures, "obfuscated", "7d793037a0760186"))
	if err != nil {
		t.Fatal(err)
	}
	e.write(t, "0sample.mkv", real[:30000])
	out := e.run(t)
	want := []File{{Name: "0sample.mkv", From: "0sample.mkv"}, {Name: "show.s01e02.mkv", From: "show.s01e02.mkv"}}
	if out.Err != nil || !slices.Equal(out.Files, want) {
		t.Fatalf("files %v err %v, want %v", out.Files, out.Err, want)
	}
}
