//go:build realtools

package tools

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/srliao/snzbd/internal/core/job"
)

func need(t *testing.T, bins ...string) {
	t.Helper()
	for _, b := range bins {
		if _, err := exec.LookPath(b); err != nil {
			t.Skipf("%s not on PATH (run just tools)", b)
		}
	}
}

func sh(t *testing.T, dir, name string, args ...string) {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), name, args...)
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%s %v: %v\n%s", name, args, err, out)
	}
}

func randFile(t *testing.T, path string, n int) []byte {
	t.Helper()
	b := make([]byte, n)
	rand.Read(b)
	if err := os.WriteFile(path, b, 0o644); err != nil {
		t.Fatal(err)
	}
	return b
}

func corrupt(t *testing.T, path string, off, n int) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.WriteAt(bytes.Repeat([]byte{0xAA}, n), int64(off))
	if err := errors.Join(err, f.Close()); err != nil {
		t.Fatal(err)
	}
}

func reason(err error) job.Reason {
	var re *job.ReasonError
	if errors.As(err, &re) {
		return re.Reason
	}
	return ""
}

func newRunner() *Runner { return New(slog.New(slog.NewTextHandler(io.Discard, nil))) }

func TestPar2(t *testing.T) {
	need(t, "par2")
	tests := []struct {
		name        string
		damage      func(t *testing.T, dir string) (extra []string)
		wantDamaged bool
		wantReason  job.Reason
	}{
		{name: "clean", damage: func(*testing.T, string) []string { return nil }},
		{
			name:        "small damage repairs",
			damage:      func(t *testing.T, dir string) []string { corrupt(t, filepath.Join(dir, "d.bin"), 5000, 64); return nil },
			wantDamaged: true,
		},
		{
			name: "obfuscated name repairs by rename",
			damage: func(t *testing.T, dir string) []string {
				if err := os.Rename(filepath.Join(dir, "d.bin"), filepath.Join(dir, "x7f3a")); err != nil {
					t.Fatal(err)
				}
				return []string{"x7f3a"}
			},
			wantDamaged: true,
		},
		{
			name: "too much damage fails",
			damage: func(t *testing.T, dir string) []string {
				corrupt(t, filepath.Join(dir, "d.bin"), 0, 300_000)
				return nil
			},
			wantReason: job.ReasonRepairFailed,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			want := randFile(t, filepath.Join(dir, "d.bin"), 1_000_000)
			sh(t, dir, "par2", "c", "-q", "-r10", "-n2", "set.par2", "d.bin")
			extra := tt.damage(t, dir)
			r := newRunner()
			index := filepath.Join(dir, "set.par2")

			damaged, run, err := r.Verify(t.Context(), index, extra...)
			if damaged != tt.wantDamaged || reason(err) != tt.wantReason {
				t.Fatalf("Verify = %v, %v; want %v, %q\n%s", damaged, err, tt.wantDamaged, tt.wantReason, run.OutputTail)
			}
			if !slices.Contains(run.Args, "-m512") {
				t.Errorf("Verify args %v lack the memory flag", run.Args)
			}
			if !damaged && tt.wantReason == "" {
				return
			}

			run, err = r.Repair(t.Context(), index, extra...)
			if reason(err) != tt.wantReason || (tt.wantReason == "" && err != nil) {
				t.Fatalf("Repair = %v; want %q\n%s", err, tt.wantReason, run.OutputTail)
			}
			if tt.wantReason != "" {
				return
			}
			got, err := os.ReadFile(filepath.Join(dir, "d.bin"))
			if err != nil || !bytes.Equal(got, want) {
				t.Fatalf("d.bin not restored: %v", err)
			}
			left, _ := filepath.Glob(filepath.Join(dir, "*"))
			if len(left) != 1 {
				t.Errorf("Repair left %v, want only d.bin", left)
			}
		})
	}
}

func TestUnpack(t *testing.T) {
	need(t, "rar", "unrar", "7zz")
	tests := []struct {
		name       string
		make       []string // archiver argv; files a.bin and b.txt exist
		archive    string
		reject     string
		wantReason job.Reason
	}{
		{name: "rar volumes", make: []string{"rar", "a", "-inul", "-v100k", "set.rar", "a.bin", "b.txt"}, archive: "set.part1.rar"},
		{name: "7z", make: []string{"7zz", "a", "-bd", "set.7z", "a.bin", "b.txt"}, archive: "set.7z"},
		{name: "rar encrypted data", make: []string{"rar", "a", "-inul", "-psecret", "set.rar", "a.bin", "b.txt"}, archive: "set.rar", wantReason: job.ReasonEncrypted},
		{name: "rar encrypted headers", make: []string{"rar", "a", "-inul", "-hpsecret", "set.rar", "a.bin", "b.txt"}, archive: "set.rar", wantReason: job.ReasonEncrypted},
		{name: "7z encrypted data", make: []string{"7zz", "a", "-bd", "-psecret", "set.7z", "a.bin", "b.txt"}, archive: "set.7z", wantReason: job.ReasonEncrypted},
		{name: "7z encrypted headers", make: []string{"7zz", "a", "-bd", "-psecret", "-mhe=on", "set.7z", "a.bin", "b.txt"}, archive: "set.7z", wantReason: job.ReasonEncrypted},
		{name: "rar unsafe entry", make: []string{"rar", "a", "-inul", "set.rar", "a.bin", "b.txt"}, archive: "set.rar", reject: "b.txt", wantReason: job.ReasonUnsafeEntry},
		{name: "7z unsafe entry", make: []string{"7zz", "a", "-bd", "set.7z", "a.bin", "b.txt"}, archive: "set.7z", reject: "b.txt", wantReason: job.ReasonUnsafeEntry},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			src, dest := t.TempDir(), t.TempDir()
			a := randFile(t, filepath.Join(src, "a.bin"), 300_000)
			randFile(t, filepath.Join(src, "b.txt"), 10)
			sh(t, src, tt.make[0], tt.make[1:]...)

			var seen []string
			run, err := newRunner().Unpack(t.Context(), filepath.Join(src, tt.archive), dest, func(e string) error {
				seen = append(seen, e)
				if e == tt.reject {
					return fmt.Errorf("unsafe %q", e)
				}
				return nil
			})
			if reason(err) != tt.wantReason || (tt.wantReason == "" && err != nil) {
				t.Fatalf("Unpack = %v; want %q\n%s", err, tt.wantReason, run.OutputTail)
			}
			if slices.ContainsFunc(run.Args, func(s string) bool { return strings.Contains(s, "secret") }) {
				t.Errorf("args %v carry a password", run.Args)
			}
			if tt.wantReason != "" {
				if out, _ := os.ReadDir(dest); tt.wantReason == job.ReasonUnsafeEntry && len(out) != 0 {
					t.Errorf("rejected unpack wrote %v", out)
				}
				return
			}
			if !slices.Contains(seen, "a.bin") || !slices.Contains(seen, "b.txt") {
				t.Errorf("check saw %v", seen)
			}
			got, err := os.ReadFile(filepath.Join(dest, "a.bin"))
			if err != nil || !bytes.Equal(got, a) {
				t.Fatalf("a.bin not extracted: %v", err)
			}
		})
	}
}

func TestUnpackCorruptIsToolFailed(t *testing.T) {
	need(t, "7zz")
	src := t.TempDir()
	randFile(t, filepath.Join(src, "set.7z"), 4096)
	_, err := newRunner().Unpack(t.Context(), filepath.Join(src, "set.7z"), t.TempDir(), func(string) error { return nil })
	if reason(err) != job.ReasonToolFailed {
		t.Fatalf("Unpack = %v; want tool_failed", err)
	}
}

func TestOutputTail(t *testing.T) {
	need(t, "7zz")
	src := t.TempDir()
	var names []string
	for i := range 300 {
		n := fmt.Sprintf("file-with-a-long-name-%04d.txt", i)
		randFile(t, filepath.Join(src, n), 1)
		names = append(names, n)
	}
	sh(t, src, "7zz", append([]string{"a", "-bd", "set.7z"}, names...)...)
	run, err := newRunner().Unpack(t.Context(), filepath.Join(src, "set.7z"), t.TempDir(), func(string) error { return errors.New("stop after list") })
	if reason(err) != job.ReasonUnsafeEntry {
		t.Fatalf("Unpack = %v", err)
	}
	lines := strings.Count(run.OutputTail, "\n") + 1
	if len(run.OutputTail) > 4096 || lines > 50 {
		t.Fatalf("tail is %d bytes, %d lines", len(run.OutputTail), lines)
	}
	if !strings.Contains(run.OutputTail, names[len(names)-1]) {
		t.Errorf("tail lacks the last entry:\n%s", run.OutputTail)
	}
}

// bigRARSet writes a 3-volume RAR set of a 2 GiB sparse file; it compresses
// to ~90 KB but takes seconds to extract.
func bigRARSet(t *testing.T, dir string) string {
	t.Helper()
	f, err := os.Create(filepath.Join(dir, "z.bin"))
	if err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(f.Truncate(2<<30), f.Close()); err != nil {
		t.Fatal(err)
	}
	sh(t, dir, "rar", "a", "-inul", "-m1", "-v32k", "big.rar", "z.bin")
	vols, _ := filepath.Glob(filepath.Join(dir, "big.part*.rar"))
	if len(vols) != 3 {
		t.Fatalf("want 3 volumes, got %v", vols)
	}
	return vols[0]
}

func TestUnpackCancelKillsGroup(t *testing.T) {
	need(t, "rar", "unrar", "pgrep")
	src := t.TempDir()
	first := bigRARSet(t, src)

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := newRunner().Unpack(ctx, first, t.TempDir(), func(string) error { return nil })
		done <- err
	}()

	pid := waitPID(t, "unrar x .*"+first)
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("Unpack = %v; want context.Canceled", err)
	}
	if out, err := exec.CommandContext(t.Context(), "pgrep", "-g", strconv.Itoa(pid)).Output(); err == nil {
		t.Fatalf("process group %d still has %s", pid, out)
	}
}

func waitPID(t *testing.T, pattern string) int {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if out, err := exec.CommandContext(t.Context(), "pgrep", "-f", pattern).Output(); err == nil {
			pid, err := strconv.Atoi(strings.Fields(string(out))[0])
			if err != nil {
				t.Fatal(err)
			}
			return pid
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("no process matched %q", pattern)
	return 0
}
