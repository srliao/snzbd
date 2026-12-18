package sched

import (
	"cmp"
	"context"
	"errors"
	"io"
	"log/slog"
	"maps"
	"slices"
	"sync"

	"github.com/srliao/snzbd/internal/core/article"
	"github.com/srliao/snzbd/internal/core/job"
	"github.com/srliao/snzbd/internal/core/nzb"
	"github.com/srliao/snzbd/internal/core/par2"
	"github.com/srliao/snzbd/internal/metrics"
)

// run is one active download.
type run struct {
	w       Work
	files   []nzb.File
	offsets [][]int64
	log     *slog.Logger
	ctx     context.Context // cancelled by fail fast
	cancel  context.CancelFunc
	wg      sync.WaitGroup
	wake    chan struct{}

	// Guarded by Sched.mu.
	queue     []ref
	inflight  int
	events    []event
	stop      error
	failed    bool
	wantHeads bool
	open      []bool
	state     [][]segState
	left      []int // per file: requested segments not yet done or lost
	size      []int64
	lost      map[int][]int
	tries     map[ref]int
	missing   map[string]int
	progress  Progress

	// Owned by the Download goroutine.
	plan plan
	par2 *job.Par2Blocks
}

type role uint8

const (
	roleData role = iota
	roleIndex
	roleVolume
)

// plan is what the job knows about its par2 sets.
type plan struct {
	// probing is true while obfuscated names hide the par2 files, until the
	// first article of every file has been checked for the par2 magic.
	probing   bool
	probeLeft int
	magic     []int
	sets      []par2.Set
	index     []*par2.Index
	// known marks sets whose Data maps every index entry: fail fast is on.
	known []bool
	setOf []int
	role  []role
}

func (p *plan) setSets(sets []par2.Set) {
	p.sets = sets
	p.index = make([]*par2.Index, len(sets))
	p.known = make([]bool, len(sets))
	for k, s := range sets {
		for _, v := range s.Volumes {
			p.role[v.File], p.setOf[v.File] = roleVolume, k
		}
	}
	for k, s := range sets {
		p.role[s.IndexFile], p.setOf[s.IndexFile] = roleIndex, k
	}
}

func (p *plan) indexSet(f int) int {
	if p.role[f] != roleIndex {
		return -1
	}
	return p.setOf[f]
}

func newRun(ctx context.Context, w Work) *run {
	n := len(w.NZB.Files)
	r := &run{
		w:        w,
		files:    w.NZB.Files,
		offsets:  make([][]int64, n),
		log:      w.Log,
		wake:     make(chan struct{}, 1),
		open:     make([]bool, n),
		state:    make([][]segState, n),
		left:     make([]int, n),
		size:     make([]int64, n),
		lost:     map[int][]int{},
		tries:    map[ref]int{},
		missing:  map[string]int{},
		progress: Progress{Done: map[int][]byte{}, Damaged: w.Progress.Damaged},
		plan:     plan{setOf: make([]int, n), role: make([]role, n)},
	}
	if r.log == nil {
		r.log = slog.New(slog.DiscardHandler)
	}
	r.ctx, r.cancel = context.WithCancel(ctx)
	for f, file := range r.files {
		r.state[f] = make([]segState, len(file.Segments))
		r.offsets[f] = make([]int64, len(file.Segments))
		var off int64
		for k, seg := range file.Segments {
			r.offsets[f][k] = off
			off += seg.Bytes
		}
		r.plan.setOf[f] = -1
		b := w.Progress.Done[f]
		if len(b) != bitmapLen(len(file.Segments)) {
			continue
		}
		r.progress.Done[f] = slices.Clone(b)
		for k := range file.Segments {
			if bitSet(b, k) {
				r.state[f][k] = segDone
			}
		}
	}

	sets := par2.Sets(r.files, nil)
	r.plan.probing = len(sets) == 0 && n > 1
	if r.plan.probing {
		r.wantHeads = true
		r.plan.probeLeft = n
		bySize := make([]int, n)
		for f := range bySize {
			bySize[f] = f
		}
		slices.SortStableFunc(bySize, func(a, b int) int { return cmp.Compare(r.nzbSize(a), r.nzbSize(b)) })
		for _, f := range bySize {
			r.request(f, 0, 1)
		}
	} else {
		r.plan.setSets(sets)
		r.requestPlan()
	}

	for f := range r.files {
		if r.wantHeads && r.state[f][0] == segDone {
			r.events = append(r.events, event{kind: evHead, file: f})
		}
		if r.left[f] == 0 && r.requested(f) {
			r.events = append(r.events, event{kind: evComplete, file: f})
		}
	}
	return r
}

// request queues file f's held segments in [from, to) and reports whether it
// queued any. Before registration it needs no lock; after, Sched.mu.
func (r *run) request(f, from, to int) bool {
	queued := false
	for k := from; k < to; k++ {
		if r.state[f][k] == segHeld {
			r.state[f][k] = segQueued
			r.queue = append(r.queue, ref{f, k})
			r.left[f]++
			queued = true
		}
	}
	return queued
}

// nzbSize is file f's size by the NZB, which counts encoded bytes.
func (r *run) nzbSize(f int) int64 {
	last := len(r.offsets[f]) - 1
	return r.offsets[f][last] + r.files[f].Segments[last].Bytes
}

// requestPlan queues the par2 index files, then the data files. Recovery
// volumes stay held until the damage needs them.
func (r *run) requestPlan() {
	for _, s := range r.plan.sets {
		r.request(s.IndexFile, 0, len(r.files[s.IndexFile].Segments))
	}
	for f, ro := range r.plan.role {
		if ro == roleData {
			r.request(f, 0, len(r.files[f].Segments))
		}
	}
}

func (r *run) requested(f int) bool { return !slices.Contains(r.state[f], segHeld) }

func (r *run) article(a ref) article.Article {
	seg := r.files[a.file].Segments[a.seg]
	return article.Article{MessageID: seg.MessageID, File: a.file, Offset: r.offsets[a.file][a.seg], Size: seg.Bytes}
}

func (r *run) signal() {
	select {
	case r.wake <- struct{}{}:
	default:
	}
}

// Download fetches w's articles within the shared budget until every
// requested article is done or lost, fail fast fires, or it is interrupted.
// It returns only after every Fetch it started has returned.
func (s *Sched) Download(ctx context.Context, w Work) Outcome {
	r := newRun(ctx, w)
	defer r.cancel()
	s.mu.Lock()
	s.active = append(s.active, r)
	s.reserved = false
	s.changedLocked()
	s.mu.Unlock()

	for {
		evs, settled, halted := s.await(ctx, r)
		if halted {
			if settled {
				break
			}
			continue
		}
		for _, ev := range evs {
			s.handle(r, ev)
		}
		if settled && len(evs) == 0 && !s.decide(r) {
			break
		}
	}
	return s.finish(r)
}

func (s *Sched) await(ctx context.Context, r *run) (evs []event, settled, halted bool) {
	done := ctx.Done()
	for {
		s.mu.Lock()
		evs, r.events = r.events, nil
		halted = r.failed || r.stop != nil
		settled = r.inflight == 0 && (len(r.queue) == 0 || halted)
		s.mu.Unlock()
		if len(evs) > 0 || settled {
			return evs, settled, halted
		}
		select {
		case <-r.wake:
		case <-done:
			done = nil
			s.mu.Lock()
			if r.stop == nil && !r.failed {
				r.stop = context.Cause(ctx)
			}
			s.mu.Unlock()
		}
	}
}

func (s *Sched) handle(r *run, ev event) {
	switch ev.kind {
	case evHead:
		s.probe(r, ev.file, true)
	case evLost:
		if ev.seg == 0 {
			s.probe(r, ev.file, false)
		}
		s.assess(r, r.plan.setOf[ev.file])
	case evComplete:
		// The probe may have requested more of the file since the event.
		if s.pending(r, ev.file) {
			return
		}
		if k := r.plan.indexSet(ev.file); k >= 0 && r.plan.index[k] == nil {
			s.parseIndex(r, k)
		}
		s.closeFile(r, ev.file)
	}
}

// probe checks a file's first article for the par2 magic while obfuscated
// names may hide the par2 files. Only first articles are fetched until every
// file is probed, so no recovery volume is fetched past its first article.
func (s *Sched) probe(r *run, f int, onDisk bool) {
	p := &r.plan
	if !p.probing {
		return
	}
	if onDisk {
		var head [8]byte
		if err := s.read(r, f, func(ra io.ReaderAt) { _, _ = ra.ReadAt(head[:], 0) }); err != nil {
			s.storageFailed(r, f, err)
			return
		}
		if par2.IsPar2(head[:]) {
			p.magic = append(p.magic, f)
		}
	}
	p.probeLeft--
	if p.probeLeft > 0 {
		return
	}
	p.probing = false
	sets := par2.Sets(r.files, p.magic)
	r.log.Debug("par2 probe done", "par2_files", len(p.magic), "sets", len(sets))
	s.mu.Lock()
	r.wantHeads = false
	p.setSets(sets)
	r.requestPlan()
	var ready []int
	for k, set := range sets {
		if r.left[set.IndexFile] == 0 {
			ready = append(ready, k)
		}
	}
	s.changedLocked()
	s.mu.Unlock()
	for _, k := range ready {
		s.parseIndex(r, k)
	}
}

func (s *Sched) parseIndex(r *run, k int) {
	f := r.plan.sets[k].IndexFile
	s.mu.Lock()
	size := r.size[f]
	s.mu.Unlock()
	if size == 0 {
		size = r.nzbSize(f)
	}
	var (
		ix  par2.Index
		bad error
	)
	err := s.read(r, f, func(ra io.ReaderAt) { ix, bad = par2.ParseIndex(ra, size) })
	switch {
	case err != nil:
		s.storageFailed(r, f, err)
		return
	case bad != nil:
		r.log.Warn("par2 index unreadable; fail fast stays off for its set", "file", r.files[f].Name, "err", bad)
		return
	}
	r.plan.index[k] = &ix
	s.match(r, k)
	s.assess(r, k)
}

// match fills set k's Data: by name, then by the hash of the first 16 KiB of
// files whose first article is on disk.
func (s *Sched) match(r *run, k int) {
	p := &r.plan
	ix := p.index[k]
	var files []int
	for f, ro := range p.role {
		if ro == roleData {
			files = append(files, f)
		}
	}
	cs := make([]par2.Candidate, len(files))
	for c, f := range files {
		cs[c].Name = r.files[f].Name
	}
	got := par2.MatchNames(*ix, cs)
	if len(got) < len(ix.Files) {
		for c, f := range files {
			if _, ok := got[c]; ok || !s.segDone(r, f, 0) {
				continue
			}
			head := make([]byte, 16<<10)
			if err := s.read(r, f, func(ra io.ReaderAt) { _, _ = ra.ReadAt(head, 0) }); err != nil {
				s.storageFailed(r, f, err)
				return
			}
			cs[c].Head = head
		}
		got = par2.MatchNames(*ix, cs)
	}
	data := make(map[int]int, len(got))
	for c, e := range got {
		data[files[c]] = e
		if p.setOf[files[c]] < 0 {
			p.setOf[files[c]] = k
		}
	}
	p.sets[k].Data = data
	p.known[k] = len(got) == len(ix.Files)
}

func (s *Sched) pending(r *run, f int) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return r.left[f] > 0
}

func (s *Sched) segDone(r *run, f, seg int) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return r.state[f][seg] == segDone
}

// assess fails the job fast when set k can no longer be repaired.
func (s *Sched) assess(r *run, k int) {
	if k < 0 || !r.plan.known[k] {
		return
	}
	b := par2.Assess(r.plan.sets[k], *r.plan.index[k], r.files, s.lostCopy(r))
	if b.Repairable() {
		return
	}
	r.par2 = &job.Par2Blocks{Needed: b.Needed, Available: b.Available}
	r.log.Info("fail fast: par2 cannot repair the missing articles", "set", r.plan.sets[k].Name, "needed", b.Needed, "available", b.Available)
	s.mu.Lock()
	r.failed = true
	r.queue = nil
	s.changedLocked()
	s.mu.Unlock()
	r.cancel()
}

// decide runs when every requested article is done or lost. It queues the
// recovery volumes the damage needs and reports whether it queued any.
func (s *Sched) decide(r *run) bool {
	p := &r.plan
	for k := range p.sets {
		if p.index[k] != nil && !p.known[k] {
			s.match(r, k)
		}
	}
	lost := s.lostCopy(r)
	unknownLoss := false
	damaged := make([]bool, len(p.sets))
	for f := range lost {
		if k := p.setOf[f]; k >= 0 && p.known[k] {
			damaged[k] = true
		} else {
			unknownLoss = true
		}
	}
	var more []int
	var sum job.Par2Blocks
	for k, set := range p.sets {
		var requested, held []par2.Volume
		for _, v := range set.Volumes {
			if s.isRequested(r, v.File) {
				requested = append(requested, v)
			} else {
				held = append(held, v)
			}
		}
		if !p.known[k] {
			if unknownLoss {
				for _, v := range held {
					more = append(more, v.File)
				}
			}
			continue
		}
		if !damaged[k] {
			continue
		}
		b := par2.Assess(set, *p.index[k], r.files, lost)
		sum.Needed += b.Needed
		sum.Available += b.Available
		if !b.Repairable() {
			r.par2 = &job.Par2Blocks{Needed: b.Needed, Available: b.Available}
			s.mu.Lock()
			r.failed = true
			s.mu.Unlock()
			return false
		}
		have := par2.Assess(par2.Set{Data: set.Data, Volumes: requested}, *p.index[k], r.files, lost).Available
		if need := b.Needed - have; need > 0 {
			more = append(more, par2.VolumesNeeded(par2.Set{Volumes: held}, need)...)
		}
	}
	if sum != (job.Par2Blocks{}) {
		r.par2 = &sum
	}
	if len(more) == 0 {
		return false
	}
	r.log.Info("fetching recovery volumes", "files", len(more))
	s.mu.Lock()
	defer s.mu.Unlock()
	queued := false
	for _, f := range more {
		queued = r.request(f, 0, len(r.files[f].Segments)) || queued
	}
	s.changedLocked()
	return queued
}

func (s *Sched) isRequested(r *run, f int) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return r.requested(f)
}

func (s *Sched) lostCopy(r *run) map[int][]int {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make(map[int][]int, len(r.lost))
	for f, segs := range r.lost {
		out[f] = slices.Clip(segs)
	}
	return out
}

// read opens file f for fn and returns the first storage error from opening,
// reading or, when read had to reopen it, closing it.
func (s *Sched) read(r *run, f int, fn func(io.ReaderAt)) error {
	s.mu.Lock()
	reopened := !r.open[f]
	r.open[f] = true
	s.mu.Unlock()
	h, err := r.w.Files.Open(f)
	if err == nil {
		rd := &reader{r: h}
		fn(rd)
		err = rd.err
	}
	if reopened {
		s.mu.Lock()
		r.open[f] = false
		s.mu.Unlock()
		err = errors.Join(err, r.w.Files.Done(f))
	}
	return err
}

// closeFile calls Files.Done on file f when it is open.
func (s *Sched) closeFile(r *run, f int) {
	s.mu.Lock()
	open := r.open[f]
	r.open[f] = false
	s.mu.Unlock()
	if !open {
		return
	}
	if err := r.w.Files.Done(f); err != nil {
		s.m.StorageError(metrics.OpSync, err)
		s.storageFailed(r, f, err)
	}
}

// storageFailed stops the job and clears file f's bits: its data may not
// have reached the disk.
func (s *Sched) storageFailed(r *run, f int, err error) {
	r.log.Warn("storage error; download interrupted", "file", r.files[f].Name, "err", err)
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(r.progress.Done, f)
	if r.stop == nil {
		r.stop = err
	}
}

func (s *Sched) finish(r *run) Outcome {
	s.mu.Lock()
	s.active = slices.DeleteFunc(s.active, func(x *run) bool { return x == r })
	s.changedLocked()
	s.mu.Unlock()
	r.wg.Wait()
	for f := range r.files {
		s.closeFile(r, f)
	}
	out := Outcome{Progress: r.progress.clone(), Par2: r.par2}
	if len(r.missing) > 0 {
		out.MissingByProvider = maps.Clone(r.missing)
	}
	switch {
	case r.failed:
		out.Reason = job.ReasonMissingArticles
	case r.stop != nil:
		out.Interrupted = r.stop
	}
	return out
}

func (s *Sched) fetch(r *run, a ref) {
	defer r.wg.Done()
	f := r.fetch(s.f, a)
	s.mu.Lock()
	s.inflight--
	r.inflight--
	gaveUp := r.apply(a, f)
	if len(r.events) > 0 || r.inflight == 0 {
		r.signal()
	}
	s.idle.note(f.res)
	s.changedLocked()
	s.mu.Unlock()
	s.observe(f)
	if gaveUp {
		r.log.Warn("article given up", "message_id", r.files[a.file].Segments[a.seg].MessageID, "tries", maxTries, "err", f.err)
	}
}
