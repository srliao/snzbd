package store

import (
	"context"
	"encoding/binary"
	"fmt"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/srliao/snzbd/internal/core/job"
)

const (
	crashJobs  = 50
	crashFiles = 20
	// crashBytes holds 50 articles per file, 1,000 per job, with room for
	// the round number.
	crashBytes = 8
)

// crashBatch builds one checkpoint where every bitmap holds round, so a
// reader can tell whether a batch landed whole.
func crashBatch(round uint64) []Progress {
	ps := make([]Progress, crashJobs)
	for i := range ps {
		done := map[int][]byte{}
		for f := range crashFiles {
			b := make([]byte, crashBytes)
			binary.LittleEndian.PutUint64(b, round)
			done[f] = b
		}
		ps[i] = Progress{JobID: job.ID(fmt.Sprintf("job-%02d", i)), Damaged: round%2 == 1, Done: done}
	}
	return ps
}

// TestCrashDuringSaveProgress runs the SaveProgress loop in a child process
// that SIGKILLs itself at a random moment, then reopens the file.
func TestCrashDuringSaveProgress(t *testing.T) {
	if file := os.Getenv("SNZBD_STORE_CRASH_CHILD"); file != "" {
		crashChild(file)
		return
	}
	if testing.Short() {
		t.Skip("spawns a child process")
	}
	for run := range 5 {
		file := filepath.Join(t.TempDir(), "state.db")
		s := openAt(t, file)
		for i := range crashJobs {
			move(t, s, insert(t, s, newJob(fmt.Sprintf("job-%02d", i), fmt.Sprintf("k%d", i))), job.Downloading)
		}
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}

		cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestCrashDuringSaveProgress$")
		cmd.Env = append(os.Environ(), "SNZBD_STORE_CRASH_CHILD="+file)
		out, err := cmd.CombinedOutput()
		ws, ok := cmd.ProcessState.Sys().(syscall.WaitStatus)
		if !ok || !ws.Signaled() || ws.Signal() != syscall.SIGKILL {
			t.Fatalf("child did not die by SIGKILL: %v\n%s", err, out)
		}

		s = openAt(t, file)
		var check string
		if err := s.db.QueryRowContext(t.Context(), `PRAGMA integrity_check`).Scan(&check); err != nil || check != "ok" {
			t.Fatalf("integrity_check = %q, %v", check, err)
		}
		rounds := map[uint64]int{}
		for i := range crashJobs {
			p, err := s.Progress(t.Context(), job.ID(fmt.Sprintf("job-%02d", i)))
			if err != nil {
				t.Fatal(err)
			}
			if len(p.Done) != crashFiles {
				t.Fatalf("job %d has %d files saved, want %d", i, len(p.Done), crashFiles)
			}
			for _, b := range p.Done {
				r := binary.LittleEndian.Uint64(b)
				rounds[r]++
				if p.Damaged != (r%2 == 1) {
					t.Fatalf("job %d damaged=%v with round %d", i, p.Damaged, r)
				}
			}
		}
		if len(rounds) != 1 {
			t.Fatalf("a torn checkpoint: rounds %v", rounds)
		}
		for r := range rounds {
			t.Logf("run %d: killed after round %d, integrity ok, every bitmap at round %d", run, r, r)
		}
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

func crashChild(file string) {
	s, err := Open(context.Background(), file)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	if _, err := s.SaveProgress(context.Background(), crashBatch(0)); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	go func() {
		time.Sleep(time.Duration(50+rand.IntN(400)) * time.Millisecond)
		_ = syscall.Kill(os.Getpid(), syscall.SIGKILL)
	}()
	for round := uint64(1); ; round++ {
		if _, err := s.SaveProgress(context.Background(), crashBatch(round)); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(2)
		}
	}
}
