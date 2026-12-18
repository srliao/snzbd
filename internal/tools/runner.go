// Package tools runs par2cmdline-turbo, unrar and 7zz as child processes.
package tools

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"regexp"
	"sync"
	"syscall"
	"time"

	"github.com/srliao/snzbd/internal/core/job"
)

const (
	tailBytes = 4 << 10
	tailLines = 50
)

// passwordPrompt matches what unrar and 7zz print when an archive needs a
// password they were not given.
var passwordPrompt = regexp.MustCompile(`(?i)(incorrect|wrong|enter) password`)

// Runner runs the tools found on PATH. It is safe for concurrent use.
type Runner struct {
	log       *slog.Logger
	par2MemMB int
}

type Option func(*Runner)

// WithPar2Memory caps the memory par2 may use, in MiB. The default is 512.
func WithPar2Memory(mb int) Option {
	return func(r *Runner) { r.par2MemMB = mb }
}

func New(log *slog.Logger, opts ...Option) *Runner {
	r := &Runner{log: log, par2MemMB: 512}
	for _, o := range opts {
		o(r)
	}
	return r
}

// run starts tool in its own process group with HOME=/tmp and no stdin.
// Cancelling ctx kills the whole group. A non-zero exit is not an error here;
// the caller maps run.ExitCode. err is set only when the tool did not run to
// completion: it could not start, or ctx was cancelled. When stdout is not
// nil it also gets all of the tool's stdout.
func (r *Runner) run(ctx context.Context, dir string, stdout io.Writer, tool string, args ...string) (job.ToolRun, error) {
	run := job.ToolRun{Tool: tool, Args: args, ExitCode: -1}
	out := &tail{}
	cmd := exec.CommandContext(ctx, tool, args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "HOME=/tmp")
	cmd.Stdout, cmd.Stderr = out, out
	if stdout != nil {
		cmd.Stdout = io.MultiWriter(stdout, out)
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = 5 * time.Second

	start := time.Now()
	err := cmd.Run()
	run.Duration = time.Since(start)
	run.OutputTail = out.String()
	if cmd.ProcessState != nil {
		run.ExitCode = cmd.ProcessState.ExitCode()
	}
	r.log.InfoContext(ctx, "tool run", "tool", tool, "args", args, "exit", run.ExitCode, "duration", run.Duration)

	if ctx.Err() != nil {
		return run, fmt.Errorf("%s: %w", tool, ctx.Err())
	}
	var exitErr *exec.ExitError
	if err != nil && !errors.As(err, &exitErr) {
		return run, fmt.Errorf("%s: %w", tool, err)
	}
	return run, nil
}

// fail builds the ReasonError for a failed run: encrypted when the output asks
// for a password, else reason. Exit codes outside known are logged.
func (r *Runner) fail(ctx context.Context, run job.ToolRun, known map[int]string, reason job.Reason) *job.ReasonError {
	if passwordPrompt.MatchString(run.OutputTail) {
		return &job.ReasonError{Reason: job.ReasonEncrypted, Err: fmt.Errorf("%s: exit %d: archive needs a password", run.Tool, run.ExitCode)}
	}
	what, ok := known[run.ExitCode]
	if !ok {
		what = "unknown exit code"
		r.log.WarnContext(ctx, "tool: unknown exit code", "tool", run.Tool, "exit", run.ExitCode, "output", run.OutputTail)
	}
	return &job.ReasonError{Reason: reason, Err: fmt.Errorf("%s: exit %d: %s", run.Tool, run.ExitCode, what)}
}

// tail keeps the last tailBytes of everything written to it.
type tail struct {
	mu  sync.Mutex
	buf []byte
}

func (t *tail) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.buf = append(t.buf, p...)
	if over := len(t.buf) - tailBytes; over > 0 {
		t.buf = append(t.buf[:0], t.buf[over:]...)
	}
	return len(p), nil
}

// String returns at most the last tailLines lines.
func (t *tail) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	b := bytes.TrimRight(t.buf, "\n")
	for i, n := len(b)-1, 0; i >= 0; i-- {
		if b[i] == '\n' {
			if n++; n == tailLines {
				b = b[i+1:]
				break
			}
		}
	}
	return string(b)
}
