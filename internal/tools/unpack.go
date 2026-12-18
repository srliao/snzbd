package tools

import (
	"bytes"
	"context"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/srliao/snzbd/internal/core/job"
)

// archiver is the part of a tool's command line that Unpack needs. Neither
// tool is ever given a password, so an encrypted archive fails with a
// password message instead of waiting on a prompt.
type archiver struct {
	name    string
	list    func(archive string) []string
	extract func(archive, dest string) []string
	// entries parses the full list output. encrypted reports an entry that
	// needs a password.
	entries func(out string) (names []string, encrypted bool)
	exits   map[int]string
}

// Unpack lists archive, passes each entry name to check, then extracts it
// into dest. archive is a .rar file (the first volume of a set) or anything
// 7zz opens. A check error stops the unpack before any file is written and
// becomes a ReasonError with ReasonUnsafeEntry. An archive that needs a
// password gives ReasonEncrypted. run is the extract run, or the list run
// when Unpack stopped there.
func (r *Runner) Unpack(ctx context.Context, archive, dest string, check func(entry string) error) (job.ToolRun, error) {
	a := sevenZip
	if strings.EqualFold(filepath.Ext(archive), ".rar") {
		a = unrar
	}

	var list bytes.Buffer
	run, err := r.run(ctx, "", &list, a.name, a.list(archive)...)
	if err != nil {
		return run, err
	}
	if run.ExitCode != 0 {
		return run, r.fail(ctx, run, a.exits, job.ReasonToolFailed)
	}
	names, encrypted := a.entries(list.String())
	if encrypted {
		return run, &job.ReasonError{Reason: job.ReasonEncrypted, Err: fmt.Errorf("%s: %s has encrypted entries", a.name, filepath.Base(archive))}
	}
	for _, n := range names {
		if err := check(n); err != nil {
			return run, &job.ReasonError{Reason: job.ReasonUnsafeEntry, Err: err}
		}
	}

	run, err = r.run(ctx, "", nil, a.name, a.extract(archive, dest)...)
	if err != nil || run.ExitCode == 0 {
		return run, err
	}
	return run, r.fail(ctx, run, a.exits, job.ReasonToolFailed)
}
