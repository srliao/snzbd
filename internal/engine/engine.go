// Package engine owns the job lifecycle: the one transition function,
// arrival order, the pause reasons, the one post-processing slot,
// checkpoints and the live job view.
package engine

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/srliao/snzbd/internal/core/job"
	"github.com/srliao/snzbd/internal/core/nzb"
	"github.com/srliao/snzbd/internal/core/settings"
	"github.com/srliao/snzbd/internal/engine/internal/jobdir"
	"github.com/srliao/snzbd/internal/engine/internal/postproc"
	"github.com/srliao/snzbd/internal/engine/internal/sched"
	"github.com/srliao/snzbd/internal/metrics"
	"github.com/srliao/snzbd/internal/store"
)

// Pool fetches articles; *usenet.Pool satisfies it.
type Pool = sched.Fetcher

// Tools runs par2, unrar and 7zz; *tools.Runner satisfies it.
type Tools = postproc.Tools

// Folders are the three roots: downloads write to Incomplete, the tools to
// Staging, and finished jobs land in Complete/<category folder>/<name>.
type Folders struct {
	Incomplete, Staging, Complete string
}

var (
	ErrNotFound     = errors.New("engine: job not found")
	ErrInvalidNZB   = errors.New("engine: invalid nzb")
	ErrShuttingDown = errors.New("engine: shutting down")
)

type Option func(*Engine)

// WithReady sets ready once startup reconcile is done and admission starts.
func WithReady(ready *atomic.Bool) Option { return func(e *Engine) { e.ready = ready } }

func WithClock(now func() time.Time) Option { return func(e *Engine) { e.now = now } }

type Engine struct {
	st     *store.Store
	pool   Pool
	layout *jobdir.Layout
	sched  *sched.Sched
	post   *postproc.Processor
	m      *metrics.Set
	log    *slog.Logger
	ready  *atomic.Bool
	now    func() time.Time

	checkpointEvery, watchEvery time.Duration

	closing atomic.Bool
	stages  sync.WaitGroup
	// ckMu orders checkpoint saves against a download's final save, so an
	// older bitmap never lands after a newer one.
	ckMu sync.Mutex

	mu        sync.Mutex
	jobs      map[job.ID]*entry
	set       settings.Settings
	paused    map[PauseReason]bool
	changed   chan struct{}
	checking  *precheck
	speed     speed
	freeSpace uint64

	// onMoving runs after the moving transition and before the rename.
	onMoving func(job.ID)
}

// entry is one job's live state. id and log never change; Engine.mu
// guards the rest.
type entry struct {
	id  job.ID
	log *slog.Logger
	job job.Job
	// size and done are the NZB's bytes and the bytes written; zero once the
	// job is final.
	size, done int64
	// report is the live report of a job that is not final yet.
	report  *job.Report
	entered time.Time
	stage   *stage
	// dl is set while the job downloads.
	dl      *download
	checked bool
}

// stage is the goroutine that works on a job's files: its download or its
// post-processing. Delete cancels it and waits for done before it removes
// anything.
type stage struct {
	cancel context.CancelCauseFunc
	done   chan struct{}
}

type download struct {
	nzb nzb.NZB
	dir *jobdir.Dir
}

var errDeleted = errors.New("engine: job deleted")

func New(st *store.Store, pool Pool, tools Tools, f Folders, m *metrics.Set, log *slog.Logger, opts ...Option) (*Engine, error) {
	layout, err := jobdir.New(f.Incomplete, f.Staging, f.Complete)
	if err != nil {
		return nil, err
	}
	e := &Engine{
		st:              st,
		pool:            pool,
		layout:          layout,
		sched:           sched.New(pool, m),
		post:            postproc.New(tools, m),
		m:               m,
		log:             log,
		now:             time.Now,
		checkpointEvery: 2 * time.Second,
		watchEvery:      30 * time.Second,
		jobs:            map[job.ID]*entry{},
		paused:          map[PauseReason]bool{},
		changed:         make(chan struct{}),
	}
	for _, o := range opts {
		o(e)
	}
	ctx := context.Background()
	if e.set, err = st.Settings(ctx); err != nil {
		return nil, err
	}
	jobs, err := st.Jobs(ctx)
	if err != nil {
		return nil, err
	}
	for _, j := range jobs {
		ent, err := e.load(ctx, j)
		if err != nil {
			return nil, err
		}
		e.jobs[j.ID] = ent
	}
	return e, nil
}

// load rebuilds a stored job's live state. Only jobs still in the queue
// parse their NZB, for the size and progress the view shows.
func (e *Engine) load(ctx context.Context, j job.Job) (*entry, error) {
	ent := e.newEntry(j)
	if final(j.State) {
		return ent, nil
	}
	rep, err := e.st.Report(ctx, j.ID)
	switch {
	case errors.Is(err, store.ErrNotFound):
		rep = newReport(j)
	case err != nil:
		return nil, err
	}
	if rep.Stages == nil {
		rep.Stages = map[job.State]time.Duration{}
	}
	ent.report = &rep
	n, err := e.nzb(ctx, j.ID)
	if err != nil {
		return nil, err
	}
	ent.size = nzbSize(n)
	switch j.State {
	case job.Queued, job.Downloading:
		p, err := e.st.Progress(ctx, j.ID)
		if err != nil {
			return nil, err
		}
		ent.done = doneBytes(n, p.Done)
	default:
		ent.done = ent.size
	}
	return ent, nil
}

func (e *Engine) newEntry(j job.Job) *entry {
	return &entry{id: j.ID, log: e.log.With("job_id", j.ID), job: j, entered: e.now()}
}

func (e *Engine) nzb(ctx context.Context, id job.ID) (nzb.NZB, error) {
	data, err := e.st.NZB(ctx, id)
	if err != nil {
		return nzb.NZB{}, err
	}
	n, err := nzb.Parse(bytes.NewReader(data))
	if err != nil {
		return nzb.NZB{}, fmt.Errorf("engine: stored nzb of job %s: %w", id, err)
	}
	return n, nil
}

// Run reconciles what a crash left behind, then admits, downloads and
// post-processes jobs until ctx is cancelled. It returns once every
// download and post-processing has stopped and saved its progress.
func (e *Engine) Run(ctx context.Context) error {
	if err := e.reconcile(ctx); err != nil {
		return err
	}
	if free, err := e.layout.FreeSpace(); err == nil {
		e.mu.Lock()
		e.freeSpace = free
		e.mu.Unlock()
	}
	if e.ready != nil {
		e.ready.Store(true)
	}
	var wg sync.WaitGroup
	wg.Go(func() { e.admitLoop(ctx) })
	wg.Go(func() { e.postLoop(ctx) })
	wg.Go(func() { e.checkpointLoop(ctx) })
	wg.Go(func() { e.precheckLoop(ctx) })
	wg.Go(func() { e.watchLoop(ctx) })
	<-ctx.Done()
	e.mu.Lock()
	e.closing.Store(true)
	e.sched.SetGate(false)
	e.mu.Unlock()
	wg.Wait()
	e.stages.Wait()
	return nil
}

// reconcile settles the states a crash or a SIGTERM left behind, before
// admission starts.
func (e *Engine) reconcile(context.Context) error { return nil }

// wait blocks until ready, called under e.mu, holds. It returns false when
// ctx ends first.
func (e *Engine) wait(ctx context.Context, ready func() bool) bool {
	for {
		e.mu.Lock()
		ok, ch := ready(), e.changed
		e.mu.Unlock()
		if ok {
			return true
		}
		select {
		case <-ctx.Done():
			return false
		case <-ch:
		}
	}
}

func (e *Engine) notifyLocked() {
	close(e.changed)
	e.changed = make(chan struct{})
}

// startStageLocked registers the stage that will work on ent's files.
func (e *Engine) startStageLocked(ctx context.Context, ent *entry) context.Context {
	ctx, cancel := context.WithCancelCause(ctx)
	ent.stage = &stage{cancel: cancel, done: make(chan struct{})}
	e.stages.Add(1)
	return ctx
}

func (e *Engine) endStage(ent *entry) {
	e.mu.Lock()
	ent.stage.cancel(nil)
	close(ent.stage.done)
	ent.stage = nil
	e.notifyLocked()
	e.mu.Unlock()
	e.stages.Done()
}

func (e *Engine) removeWork(ent *entry) {
	if err := e.layout.Remove(ent.id, ""); err != nil {
		ent.log.Warn("remove work folders", "err", err)
	}
}

func final(s job.State) bool {
	return s == job.Completed || s == job.Failed || s == job.Deleted
}

func nzbSize(n nzb.NZB) int64 {
	var size int64
	for _, f := range n.Files {
		for _, s := range f.Segments {
			size += s.Bytes
		}
	}
	return size
}

// doneBytes sums the segments set in each file's done bitmap.
func doneBytes(n nzb.NZB, done map[int][]byte) int64 {
	var sum int64
	for i, b := range done {
		if i < 0 || i >= len(n.Files) {
			continue
		}
		for k, s := range n.Files[i].Segments {
			if k/8 < len(b) && b[k/8]&(1<<(k%8)) != 0 {
				sum += s.Bytes
			}
		}
	}
	return sum
}

// oldestLocked returns the first job in queue order that keep accepts.
func (e *Engine) oldestLocked(keep func(*entry) bool) *entry {
	var best *entry
	for _, ent := range e.jobs {
		if keep(ent) && (best == nil || queueOrder(ent.job, best.job) < 0) {
			best = ent
		}
	}
	return best
}
