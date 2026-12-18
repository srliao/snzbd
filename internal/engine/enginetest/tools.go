package enginetest

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"

	"github.com/srliao/snzbd/internal/core/job"
)

// rarMagic opens every RAR archive; the post-processor detects archives by
// it.
var rarMagic = []byte("Rar!\x1a\x07\x01\x00")

// Archive returns a fake RAR archive holding one entry. Tools.Unpack
// extracts it.
func Archive(entry string, data []byte) []byte {
	return bytes.Join([][]byte{rarMagic, []byte(entry), data}, []byte("\n"))
}

// Tools fakes par2, unrar and 7zz. Set its fields before the engine runs.
type Tools struct {
	// Damaged makes par2 verify report damage.
	Damaged bool
	// RepairFails makes par2 repair fail with job.ReasonRepairFailed.
	RepairFails bool
	// Encrypted makes every archive fail with job.ReasonEncrypted.
	Encrypted bool
	// Slow makes Unpack run until its context ends, like a killed tool.
	Slow bool
}

func (t *Tools) Verify(_ context.Context, par2 string, _ ...string) (bool, job.ToolRun, error) {
	return t.Damaged, job.ToolRun{Tool: "par2", Args: []string{"v", par2}, ExitCode: exit(t.Damaged)}, nil
}

func (t *Tools) Repair(_ context.Context, par2 string, _ ...string) (job.ToolRun, error) {
	run := job.ToolRun{Tool: "par2", Args: []string{"r", par2}}
	if t.RepairFails {
		run.ExitCode = 2
		return run, &job.ReasonError{Reason: job.ReasonRepairFailed}
	}
	return run, nil
}

func (t *Tools) Unpack(ctx context.Context, archive, dest string, check func(entry string) error) (job.ToolRun, error) {
	run := job.ToolRun{Tool: "unrar", Args: []string{"x", archive, dest}}
	if t.Slow {
		<-ctx.Done()
		run.ExitCode = -1
		return run, ctx.Err()
	}
	if t.Encrypted {
		run.ExitCode = 11
		return run, &job.ReasonError{Reason: job.ReasonEncrypted}
	}
	b, err := os.ReadFile(archive)
	if err != nil {
		return run, err
	}
	parts := bytes.SplitN(b, []byte("\n"), 3)
	if len(parts) != 3 || !bytes.Equal(parts[0], rarMagic) {
		run.ExitCode = 10
		return run, &job.ReasonError{Reason: job.ReasonToolFailed, Err: errors.New("not an enginetest archive")}
	}
	entry := string(parts[1])
	if err := check(entry); err != nil {
		return run, &job.ReasonError{Reason: job.ReasonUnsafeEntry, Err: err}
	}
	p := filepath.Join(dest, entry)
	if err := os.MkdirAll(filepath.Dir(p), 0o777); err != nil {
		return run, err
	}
	return run, os.WriteFile(p, parts[2], 0o666)
}

func exit(damaged bool) int {
	if damaged {
		return 1
	}
	return 0
}
