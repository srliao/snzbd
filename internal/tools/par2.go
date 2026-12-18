package tools

import (
	"context"
	"path/filepath"
	"strconv"

	"github.com/srliao/snzbd/internal/core/job"
)

var par2Exits = map[int]string{
	1: "repair possible",
	2: "repair not possible",
	3: "invalid command line",
	4: "insufficient critical data",
	5: "repair failed",
	6: "file I/O error",
	7: "logic error",
	8: "out of memory",
}

// Verify checks the files of the par2 set whose index is par2. extra names
// more files to scan for data blocks, such as files posted under obfuscated
// names. damaged reports that repair is needed and possible. When repair is
// needed and impossible, err is a ReasonError with ReasonRepairFailed.
func (r *Runner) Verify(ctx context.Context, par2 string, extra ...string) (damaged bool, run job.ToolRun, err error) {
	run, err = r.run(ctx, filepath.Dir(par2), nil, "par2", r.par2Args("v", par2, extra)...)
	if err != nil {
		return false, run, err
	}
	switch run.ExitCode {
	case 0:
		return false, run, nil
	case 1:
		return true, run, nil
	case 2:
		return false, run, r.fail(ctx, run, par2Exits, job.ReasonRepairFailed)
	}
	return false, run, r.fail(ctx, run, par2Exits, job.ReasonToolFailed)
}

// Repair repairs the par2 set and renames files found under other names in
// extra. On success par2 deletes its backups and the par2 files.
func (r *Runner) Repair(ctx context.Context, par2 string, extra ...string) (job.ToolRun, error) {
	run, err := r.run(ctx, filepath.Dir(par2), nil, "par2", r.par2Args("r", par2, extra, "-p")...)
	if err != nil {
		return run, err
	}
	switch run.ExitCode {
	case 0:
		return run, nil
	case 2, 5:
		return run, r.fail(ctx, run, par2Exits, job.ReasonRepairFailed)
	}
	return run, r.fail(ctx, run, par2Exits, job.ReasonToolFailed)
}

func (r *Runner) par2Args(op, par2 string, extra []string, flags ...string) []string {
	args := append([]string{op, "-m" + strconv.Itoa(r.par2MemMB)}, flags...)
	args = append(args, "--", par2)
	return append(args, extra...)
}
