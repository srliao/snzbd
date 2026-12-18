package engine

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"

	"github.com/srliao/snzbd/internal/core/job"
	"github.com/srliao/snzbd/internal/engine/internal/postproc"
	"github.com/srliao/snzbd/internal/store"
)

var errPublish = errors.New("engine: publish")

// postLoop runs the one post-processing slot: the oldest downloaded job,
// one at a time, while storage works.
func (e *Engine) postLoop(ctx context.Context) {
	for e.wait(ctx, func() bool { return e.nextDownloadedLocked() != nil }) {
		e.process(ctx)
	}
}

func (e *Engine) nextDownloadedLocked() *entry {
	if e.paused[PauseStorageError] || e.paused[PauseDiskFull] {
		return nil
	}
	return e.oldestLocked(func(ent *entry) bool { return ent.job.State == job.Downloaded && ent.stage == nil })
}

// process post-processes one job, publishes its final files, and moves it
// to completed, failed, or back to downloaded when it cannot finish now.
func (e *Engine) process(ctx context.Context) {
	e.mu.Lock()
	ent := e.nextDownloadedLocked()
	if ent == nil {
		e.mu.Unlock()
		return
	}
	jctx := e.startStageLocked(ctx, ent)
	damaged := ent.job.Damaged
	e.mu.Unlock()
	defer e.endStage(ent)

	bg := context.WithoutCancel(jctx)
	if err := e.transition(bg, ent.id, job.Downloaded, job.Verifying, nil); err != nil {
		return
	}
	state := job.Verifying
	enter := func(s job.State) error {
		if err := e.transition(bg, ent.id, state, s, nil); err != nil {
			return err
		}
		state = s
		return nil
	}
	out := e.runPostproc(jctx, ent, damaged, enter)
	e.mu.Lock()
	if ent.report != nil {
		ent.report.ToolRuns = append(ent.report.ToolRuns, out.Runs...)
	}
	e.mu.Unlock()
	if out.Err == nil {
		out.Err = e.publish(bg, ent, out.Files, &state)
	}
	if out.Err != nil {
		e.postFailed(jctx, ent, state, out.Err)
	}
}

func (e *Engine) runPostproc(ctx context.Context, ent *entry, damaged bool, enter func(job.State) error) postproc.Outcome {
	dir, err := e.layout.Create(ent.id, nil)
	if err != nil {
		return postproc.Outcome{Err: err}
	}
	stage, err := e.layout.Stage(ent.id)
	if err != nil {
		return postproc.Outcome{Err: err}
	}
	return e.post.Run(ctx, postproc.Input{Log: ent.log, Dir: dir.Path(), Stage: stage, Damaged: damaged, Enter: enter})
}

// publish moves the final files into staging, then staging into
// complete/<category folder>/<name>. The moving transition records the
// path before the rename, so history shows the real folder even after a
// crash.
func (e *Engine) publish(ctx context.Context, ent *entry, files []postproc.File, state *job.State) error {
	for _, f := range files {
		if f.From == "" {
			continue
		}
		if err := e.layout.Adopt(ent.id, f.From, f.Name); err != nil {
			return fmt.Errorf("%w: %w", errPublish, err)
		}
	}
	e.mu.Lock()
	folder, name := ent.job.Folder, ent.job.Name
	e.mu.Unlock()
	_, fixed, err := e.layout.Publish(ent.id, folder, name, func(path string) error {
		err := e.transition(ctx, ent.id, *state, job.Moving, func(j *job.Job) {
			j.OutputPath, j.OutputName = path, filepath.Base(path)
		})
		if err != nil {
			return err
		}
		*state = job.Moving
		if e.onMoving != nil {
			e.onMoving(ent.id)
		}
		return nil
	})
	e.m.PublishFixes(fixed)
	e.mu.Lock()
	if ent.report != nil {
		ent.report.PublishFixes += fixed
	}
	e.mu.Unlock()
	if err != nil {
		return fmt.Errorf("%w: %w", errPublish, err)
	}
	e.removeWork(ent)
	return e.transition(ctx, ent.id, job.Moving, job.Completed, nil)
}

// postFailed settles a post-processing that did not finish. A cancelled
// job was deleted or the engine is stopping: a stopping job waits in
// downloaded and verifies again. Failing storage pauses the queue and puts
// the job back too. Anything else fails the job.
func (e *Engine) postFailed(ctx context.Context, ent *entry, state job.State, err error) {
	bg := context.WithoutCancel(ctx)
	back := func() {
		err := e.transition(bg, ent.id, state, job.Downloaded, func(j *job.Job) { j.Damaged = true })
		if err != nil && !errors.Is(err, store.ErrStateChanged) {
			ent.log.Error("back to downloaded", "err", err)
		}
	}
	fail := func(r job.Reason) {
		ent.log.Warn("post-processing failed", "reason", r, "err", err)
		if err := e.transition(bg, ent.id, state, job.Failed, func(j *job.Job) { j.Reason = r }); err != nil {
			ent.log.Error("fail job", "err", err)
			return
		}
		e.removeWork(ent)
	}
	var re *job.ReasonError
	switch {
	case errors.Is(err, store.ErrStateChanged), errors.Is(err, ErrNotFound):
	case ctx.Err() != nil:
		if state != job.Moving {
			back()
		}
	case state != job.Moving && e.layout.Probe() != nil:
		ent.log.Warn("storage failing; post-processing paused", "err", err)
		e.setPause(PauseStorageError, true)
		back()
	case errors.As(err, &re):
		fail(re.Reason)
	case state == job.Moving, errors.Is(err, errPublish):
		fail(job.ReasonPublishFailed)
	default:
		fail(job.ReasonToolFailed)
	}
}
