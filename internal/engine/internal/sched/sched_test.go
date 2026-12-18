package sched

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	dto "github.com/prometheus/client_model/go"

	"github.com/srliao/snzbd/internal/core/article"
	"github.com/srliao/snzbd/internal/core/job"
	"github.com/srliao/snzbd/internal/core/nzb"
	"github.com/srliao/snzbd/internal/core/par2"
	"github.com/srliao/snzbd/internal/metrics"
)

const (
	mkv = iota
	nfo
	index
	vol00p1
	vol01p2
	vol03p4
	vol07p8
)

func TestNextJobStartsOnlyWhileTheFirstJobsTailDrains(t *testing.T) {
	f := newFetcher(3)
	f.hold = make(chan *call)
	s, _ := newSched(t, f)
	a, b := f.synth("a", 1, 5), f.synth("b", 1, 2)
	wait := engine(t.Context(), t, s, work("a", a, newFiles()), work("b", b, newFiles()))

	var held []*call
	for range 3 {
		held = append(held, next(t, f.hold))
	}
	for i, want := range []string{msgID("a-0.bin", 3), msgID("a-0.bin", 4)} {
		close(held[i].release)
		if c := next(t, f.hold); c.a.MessageID != want {
			t.Fatalf("after releasing %s got %s, want %s", held[i].a.MessageID, c.a.MessageID, want)
		} else {
			held = append(held, c)
		}
	}
	noCall(t, f.hold)
	close(held[2].release)
	c := next(t, f.hold)
	if c.a.MessageID != msgID("b-0.bin", 0) {
		t.Fatalf("first grant after a's last article was sent: %s, want b's first", c.a.MessageID)
	}
	for _, h := range append(held[3:], c) {
		close(h.release)
	}
	close(next(t, f.hold).release)
	for _, o := range wait() {
		if o.Reason != "" || o.Interrupted != nil {
			t.Fatalf("outcome %+v", o)
		}
	}
}

func TestCleanDownloadFetchesIndexFirstAndNoVolumes(t *testing.T) {
	f := newFetcher(1)
	n, src := f.dir(t, "set1", 4096)
	fs := newFiles()
	s, _ := newSched(t, f)
	o := s.Download(t.Context(), work("j", n, fs))

	if o.Reason != "" || o.Interrupted != nil || o.Progress.Damaged || o.Par2 != nil {
		t.Fatalf("outcome %+v", o)
	}
	starts := f.started()
	if starts[0] != msgID(n.Files[index].Name, 0) {
		t.Errorf("first fetch %s, want the par2 index", starts[0])
	}
	for _, id := range starts {
		if strings.Contains(id, ".vol") {
			t.Errorf("clean download fetched recovery volume article %s", id)
		}
	}
	for _, i := range []int{mkv, nfo, index} {
		if !bytes.Equal(fs.bytes(i), src[n.Files[i].Name]) {
			t.Errorf("%s differs from the source", n.Files[i].Name)
		}
		for k := range n.Files[i].Segments {
			if !isSet(o.Progress, i, k) {
				t.Errorf("%s segment %d not marked done", n.Files[i].Name, k)
			}
		}
	}
	if open := fs.stillOpen(); len(open) > 0 {
		t.Errorf("files left open: %v", open)
	}
}

func set1Oracle(t *testing.T, n nzb.NZB) (par2.Set, par2.Index) {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(par2Data, "set1", n.Files[index].Name))
	if err != nil {
		t.Fatal(err)
	}
	ix, err := par2.ParseIndex(bytes.NewReader(b), int64(len(b)))
	if err != nil {
		t.Fatal(err)
	}
	set := par2.Sets(n.Files, nil)[0]
	set.Data = map[int]int{}
	for e, entry := range ix.Files {
		set.Data[slices.IndexFunc(n.Files, func(f nzb.File) bool { return f.Name == entry.Name })] = e
	}
	return set, ix
}

func TestFailFastFiresExactlyWhenAssessSaysSo(t *testing.T) {
	for _, missing := range []int{3, 15, 16, 20} {
		t.Run("", func(t *testing.T) {
			f := newFetcher(1)
			f.hold = make(chan *call)
			n, _ := f.dir(t, "set1", 4096)
			set, ix := set1Oracle(t, n)
			fatal := -1
			for k := range missing {
				f.missing[msgID(n.Files[mkv].Name, k)] = true
				lost := map[int][]int{mkv: make([]int, k+1)}
				for i := range k + 1 {
					lost[mkv][i] = i
				}
				if fatal < 0 && !par2.Assess(set, ix, n.Files, lost).Repairable() {
					fatal = k
				}
			}
			s, _ := newSched(t, f)
			done := make(chan Outcome)
			go func() { done <- s.Download(t.Context(), work("j", n, newFiles())) }()

			var cancelled []string
			lostReleased := 0
			for {
				select {
				case o := <-done:
					if fatal < 0 {
						if o.Reason != "" || o.Interrupted != nil {
							t.Fatalf("missing %d: outcome %+v, want downloaded", missing, o)
						}
						return
					}
					if o.Reason != job.ReasonMissingArticles {
						t.Fatalf("missing %d: reason %q, want %q", missing, o.Reason, job.ReasonMissingArticles)
					}
					if o.Par2 == nil || o.Par2.Needed != fatal+1 || o.Par2.Available != 15 {
						t.Errorf("par2 %+v, want needed %d of 15 at the fatal article", o.Par2, fatal+1)
					}
					if len(cancelled) > 1 {
						t.Errorf("articles after the fatal one: %v", cancelled)
					}
					for _, id := range f.started() {
						if strings.Contains(id, ".vol") {
							t.Errorf("failed job fetched volume article %s", id)
						}
					}
					return
				case c := <-f.hold:
					if fatal >= 0 && lostReleased > fatal {
						cancelled = append(cancelled, c.a.MessageID)
						continue
					}
					if f.missing[c.a.MessageID] {
						lostReleased++
					}
					close(c.release)
				}
			}
		})
	}
}

func TestOnlyTheVolumesTheDamageNeeds(t *testing.T) {
	for _, tc := range []struct {
		missing int
		want    []int
	}{
		{3, []int{vol03p4}},
		{9, []int{vol00p1, vol07p8}},
		{15, []int{vol00p1, vol01p2, vol03p4, vol07p8}},
	} {
		f := newFetcher(4)
		n, _ := f.dir(t, "set1", 4096)
		for k := range tc.missing {
			f.missing[msgID(n.Files[mkv].Name, k)] = true
		}
		s, _ := newSched(t, f)
		o := s.Download(t.Context(), work("j", n, newFiles()))
		if o.Reason != "" || o.Interrupted != nil || !o.Progress.Damaged {
			t.Fatalf("missing %d: outcome %+v", tc.missing, o)
		}
		var got []int
		for i := vol00p1; i <= vol07p8; i++ {
			if slices.Contains(f.started(), msgID(n.Files[i].Name, 0)) {
				got = append(got, i)
			}
		}
		if !slices.Equal(got, tc.want) {
			t.Errorf("missing %d: fetched volumes %v, want %v", tc.missing, got, tc.want)
		}
		if o.Par2 == nil || o.Par2.Needed != tc.missing {
			t.Errorf("missing %d: par2 %+v", tc.missing, o.Par2)
		}
		if o.MissingByProvider["p1"] != tc.missing || o.MissingByProvider["p2"] != tc.missing {
			t.Errorf("missing by provider %v", o.MissingByProvider)
		}
	}
}

func TestLostVolumeArticlesFetchMoreVolumes(t *testing.T) {
	f := newFetcher(4)
	n, _ := f.dir(t, "set1", 4096)
	for _, k := range []int{0, 2, 4} {
		f.missing[msgID(n.Files[mkv].Name, k)] = true
	}
	for k := range 3 {
		f.missing[msgID(n.Files[vol03p4].Name, k)] = true
	}
	s, _ := newSched(t, f)
	o := s.Download(t.Context(), work("j", n, newFiles()))
	if o.Reason != "" || o.Interrupted != nil {
		t.Fatalf("outcome %+v", o)
	}
	got := f.started()
	if !slices.Contains(got, msgID(n.Files[vol00p1].Name, 0)) || slices.Contains(got, msgID(n.Files[vol07p8].Name, 0)) {
		t.Errorf("want vol00+1 and not vol07+8 after vol03+4 lost two blocks: %v", got)
	}
}

func TestLossNoPar2SetCoversFails(t *testing.T) {
	for _, tc := range []struct {
		name string
		post func(f *fakeFetcher) nzb.NZB
	}{
		{"one file, all missing", func(f *fakeFetcher) nzb.NZB {
			n := f.synth("j", 1, 4)
			for k := range 4 {
				f.missing[msgID("j-0.bin", k)] = true
			}
			return n
		}},
		{"no par2, payload and sidecar all missing", func(f *fakeFetcher) nzb.NZB {
			n := nzb.NZB{Files: []nzb.File{
				f.add("a.mkv", bytes.Repeat([]byte("mkv|"), 600), 1000),
				f.add("a.nfo", bytes.Repeat([]byte("nfo|"), 100), 1000),
			}}
			for _, file := range n.Files {
				for _, seg := range file.Segments {
					f.missing[seg.MessageID] = true
				}
			}
			return n
		}},
		{"unknown sets, one missing", func(f *fakeFetcher) nzb.NZB {
			n := f.synth("j", 3, 4)
			f.missing[msgID("j-1.bin", 2)] = true
			return n
		}},
		{"one missing outside the par2 set", func(f *fakeFetcher) nzb.NZB {
			n, _ := f.dir(t, "set1", 4096)
			n.Files = append(n.Files, f.add("show.s01e01.srt", bytes.Repeat([]byte("srt|"), 750), 1000))
			f.missing[msgID("show.s01e01.srt", 1)] = true
			return n
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFetcher(2)
			n := tc.post(f)
			s, _ := newSched(t, f)
			fs := newFiles()
			o := s.Download(t.Context(), work("j", n, fs))
			if o.Reason != job.ReasonMissingArticles || o.Interrupted != nil {
				t.Fatalf("outcome %+v, want reason %q", o, job.ReasonMissingArticles)
			}
			if open := fs.stillOpen(); len(open) > 0 {
				t.Errorf("files left open: %v", open)
			}
		})
	}
}

func TestLossParCouldRepairOrSidecarDoesNotFail(t *testing.T) {
	const (
		index  = "5d41402abc4b2a76"
		volume = "77007aeb4fcf8b74"
		data   = "7d793037a0760186"
	)
	obfuscated := func(lose map[string][]int) func(f *fakeFetcher) nzb.NZB {
		return func(f *fakeFetcher) nzb.NZB {
			n, _ := f.dir(t, "obfuscated", 4096)
			for name, segs := range lose {
				for _, k := range segs {
					f.missing[msgID(name, k)] = true
				}
			}
			return n
		}
	}
	for _, tc := range []struct {
		name string
		post func(f *fakeFetcher) nzb.NZB
	}{
		{"obfuscated volume loses its first article", obfuscated(map[string][]int{volume: {0}})},
		{"obfuscated volume first article and data lost", obfuscated(map[string][]int{volume: {0}, data: {4}})},
		{"obfuscated index loses its first article", obfuscated(map[string][]int{index: {0}})},
		{"obfuscated index first article and data lost", obfuscated(map[string][]int{index: {0}, data: {4}})},
		{"payload outside the set while a file is unidentified", func(f *fakeFetcher) nzb.NZB {
			n := obfuscated(map[string][]int{volume: {0}})(f)
			n.Files = append(n.Files, f.add("extra.mkv", bytes.Repeat([]byte("mkv|"), 750), 1000))
			f.missing[msgID("extra.mkv", 1)] = true
			return n
		}},
		{"second file with a par2-listed name", func(f *fakeFetcher) nzb.NZB {
			n, _ := f.dir(t, "set1", 4096)
			dup := f.add("dup", bytes.Repeat([]byte("dup|"), 750), 1000)
			dup.Name = n.Files[mkv].Name
			n.Files = append(n.Files, dup)
			f.missing[msgID("dup", 1)] = true
			return n
		}},
		{"sidecar outside the par2 set", func(f *fakeFetcher) nzb.NZB {
			n, _ := f.dir(t, "set1", 4096)
			n.Files = append(n.Files, f.add("cover.jpg", bytes.Repeat([]byte("jpg|"), 750), 1000))
			f.missing[msgID("cover.jpg", 1)] = true
			return n
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFetcher(2)
			n := tc.post(f)
			s, _ := newSched(t, f)
			fs := newFiles()
			o := s.Download(t.Context(), work("j", n, fs))
			if o.Reason != "" || o.Interrupted != nil || !o.Progress.Damaged {
				t.Fatalf("outcome %+v, want damaged and not failed", o)
			}
			for i, file := range n.Files {
				if f.missing[msgID(file.Name, 0)] && !slices.Contains(f.started(), msgID(file.Name, len(file.Segments)-1)) {
					t.Errorf("file %d %s lost its first article and was not fetched in full", i, file.Name)
				}
			}
			if open := fs.stillOpen(); len(open) > 0 {
				t.Errorf("files left open: %v", open)
			}
		})
	}
}

func TestObfuscatedNamesProbeForPar2(t *testing.T) {
	for _, tc := range []struct {
		name        string
		missing     []int
		wantVolumes bool
	}{
		{"clean", nil, false},
		{"damaged", []int{3, 7}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFetcher(2)
			n, src := f.dir(t, "obfuscated", 4096)
			data := slices.IndexFunc(n.Files, func(f nzb.File) bool { return f.Name == "7d793037a0760186" })
			for _, k := range tc.missing {
				f.missing[msgID(n.Files[data].Name, k)] = true
			}
			fs := newFiles()
			s, _ := newSched(t, f)
			o := s.Download(t.Context(), work("j", n, fs))
			if o.Reason != "" || o.Interrupted != nil {
				t.Fatalf("outcome %+v", o)
			}
			volumes := []string{"77007aeb4fcf8b74", "e21b3d1c06e8d657", "f371d3e1a78f1d38"}
			for _, v := range volumes {
				fi := slices.IndexFunc(n.Files, func(f nzb.File) bool { return f.Name == v })
				if !slices.Contains(f.started(), msgID(v, 0)) {
					t.Errorf("volume %s first article not probed", v)
				}
				if got := slices.Contains(f.started(), msgID(v, 1)); got != tc.wantVolumes {
					t.Errorf("volume %s fetched past the probe: %v, want %v", v, got, tc.wantVolumes)
				}
				if tc.wantVolumes && !bytes.Equal(fs.bytes(fi), src[v]) {
					t.Errorf("volume %s differs from the source", v)
				}
			}
			if open := fs.stillOpen(); len(open) > 0 {
				t.Errorf("files left open: %v", open)
			}
		})
	}
}

func TestStorageErrorInterruptsWithBitUnset(t *testing.T) {
	for _, errno := range []syscall.Errno{syscall.EIO, syscall.ESTALE, syscall.ENOSPC} {
		t.Run(errno.Error(), func(t *testing.T) {
			f := newFetcher(1)
			n := f.synth("j", 1, 6)
			fs := newFiles()
			fs.failWrite = func(_ int, off int64) error {
				if off == 200 {
					return &os.PathError{Op: "write", Path: "x", Err: errno}
				}
				return nil
			}
			s, _ := newSched(t, f)
			o := s.Download(t.Context(), work("j", n, fs))
			if o.Reason != "" {
				t.Fatalf("reason %q: a storage error must not fail the job", o.Reason)
			}
			if !errors.Is(o.Interrupted, errno) {
				t.Fatalf("interrupted %v, want %v", o.Interrupted, errno)
			}
			for k, want := range []bool{true, true, false, false, false, false} {
				if isSet(o.Progress, 0, k) != want {
					t.Errorf("segment %d bit %v, want %v", k, !want, want)
				}
			}
			if got := f.started(); len(got) != 3 {
				t.Errorf("fetches %v: want none after the failed write", got)
			}
			if open := fs.stillOpen(); len(open) > 0 {
				t.Errorf("files left open: %v", open)
			}
		})
	}
}

func TestDoneErrorClearsTheFilesBits(t *testing.T) {
	f := newFetcher(1)
	n := f.synth("j", 1, 3)
	fs := newFiles()
	fs.failDone = func(i int) error {
		if i == 0 {
			return syscall.EIO
		}
		return nil
	}
	s, _ := newSched(t, f)
	o := s.Download(t.Context(), work("j", n, fs))
	if !errors.Is(o.Interrupted, syscall.EIO) || o.Reason != "" {
		t.Fatalf("outcome %+v, want interrupted by EIO", o)
	}
	if _, ok := o.Progress.Done[0]; ok {
		t.Errorf("file 0's bits kept after its fsync failed: %v", o.Progress.Done[0])
	}
}

func TestNoProviderInterrupts(t *testing.T) {
	f := newFetcher(1)
	n := f.synth("j", 1, 4)
	f.errs[msgID("j-0.bin", 1)] = []error{article.ErrNoProvider}
	s, _ := newSched(t, f)
	o := s.Download(t.Context(), work("j", n, newFiles()))
	if !errors.Is(o.Interrupted, article.ErrNoProvider) || o.Reason != "" {
		t.Fatalf("outcome %+v", o)
	}
	if isSet(o.Progress, 0, 1) || !isSet(o.Progress, 0, 0) {
		t.Errorf("bits %v", o.Progress.Done[0])
	}
	if len(f.started()) != 2 {
		t.Errorf("fetches after no provider: %v", f.started())
	}
}

func TestOtherErrorsRetryThenCountAsLost(t *testing.T) {
	f := newFetcher(1)
	n, _ := f.dir(t, "set1", 4096)
	f.errs[msgID(n.Files[mkv].Name, 0)] = []error{errTimeout, errTimeout}
	f.errs[msgID(n.Files[mkv].Name, 1)] = []error{errTimeout, errTimeout, errTimeout}
	s, _ := newSched(t, f)
	o := s.Download(t.Context(), work("j", n, newFiles()))
	if o.Reason != "" || o.Interrupted != nil || !o.Progress.Damaged {
		t.Fatalf("outcome %+v", o)
	}
	if !isSet(o.Progress, mkv, 0) || isSet(o.Progress, mkv, 1) || !isSet(o.Progress, mkv, 2) {
		t.Errorf("bits %08b, want segments 0 and 2", o.Progress.Done[mkv])
	}
}

func TestCRC(t *testing.T) {
	for _, tc := range []struct {
		name        string
		res         article.Result
		wantBit     bool
		wantVolumes bool
	}{
		{"mismatch is lost", article.Result{CRCOK: false, ExpectedCRC: 1}, false, true},
		{"absent only damages", article.Result{CRCOK: false}, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFetcher(2)
			n, _ := f.dir(t, "set1", 4096)
			f.crc[msgID(n.Files[mkv].Name, 5)] = tc.res
			s, _ := newSched(t, f)
			o := s.Download(t.Context(), work("j", n, newFiles()))
			if o.Reason != "" || o.Interrupted != nil || !o.Progress.Damaged {
				t.Fatalf("outcome %+v", o)
			}
			if got := isSet(o.Progress, mkv, 5); got != tc.wantBit {
				t.Errorf("bit %v, want %v", got, tc.wantBit)
			}
			if got := slices.ContainsFunc(f.started(), func(id string) bool { return strings.Contains(id, ".vol") }); got != tc.wantVolumes {
				t.Errorf("fetched volumes %v, want %v", got, tc.wantVolumes)
			}
		})
	}
}

func TestClosedGateStopsGrantsWhileInFlightFinish(t *testing.T) {
	f := newFetcher(3)
	f.hold = make(chan *call)
	s, _ := newSched(t, f)
	n := f.synth("j", 1, 10)
	wait := engine(t.Context(), t, s, work("j", n, newFiles()))
	held := []*call{next(t, f.hold), next(t, f.hold), next(t, f.hold)}

	s.SetGate(false)
	for _, c := range held {
		close(c.release)
	}
	eventually(t, "in-flight articles to count", func() bool {
		p, _ := s.Progress("j")
		return isSet(p, 0, 0) && isSet(p, 0, 1) && isSet(p, 0, 2)
	})
	noCall(t, f.hold)
	if r := s.Idle(); r != metrics.IdlePaused {
		t.Errorf("idle reason %v, want paused", r)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	if err := s.WaitForWork(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("WaitForWork with the gate closed: %v", err)
	}

	s.SetGate(true)
	for range 7 {
		close(next(t, f.hold).release)
	}
	if o := wait()[0]; o.Reason != "" || o.Interrupted != nil {
		t.Fatalf("outcome %+v", o)
	}
}

func TestBudgetIsRereadOnEachGrant(t *testing.T) {
	f := newFetcher(2)
	f.hold = make(chan *call)
	s, _ := newSched(t, f)
	n := f.synth("j", 1, 8)
	wait := engine(t.Context(), t, s, work("j", n, newFiles()))
	held := []*call{next(t, f.hold), next(t, f.hold)}
	noCall(t, f.hold)

	f.capacity.Store(4)
	close(held[0].release)
	held = append(held[1:], next(t, f.hold), next(t, f.hold), next(t, f.hold))
	noCall(t, f.hold)

	f.capacity.Store(1)
	for _, c := range held {
		close(c.release)
	}
	for range 3 {
		close(next(t, f.hold).release)
	}
	wait()
}

func TestCancelReturnsAfterEveryFetch(t *testing.T) {
	f := newFetcher(4)
	f.hold = make(chan *call)
	s, _ := newSched(t, f)
	n := f.synth("j", 1, 10)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan Outcome)
	go func() { done <- s.Download(ctx, work("j", n, newFiles())) }()
	first := next(t, f.hold)
	close(first.release)
	for range 4 {
		next(t, f.hold)
	}
	cancel()
	o := <-done
	if !errors.Is(o.Interrupted, context.Canceled) || o.Reason != "" {
		t.Fatalf("outcome %+v", o)
	}
	for k := range 10 {
		if want := msgID("j-0.bin", k) == first.a.MessageID; isSet(o.Progress, 0, k) != want {
			t.Errorf("segment %d bit %v, want %v", k, !want, want)
		}
	}
	if _, ok := s.Progress("j"); ok {
		t.Errorf("Progress still reports the job after Download returned")
	}
}

func TestResumeSkipsDoneArticles(t *testing.T) {
	f := newFetcher(4)
	n, src := f.dir(t, "set1", 4096)
	done := make([]byte, bitmapLen(len(n.Files[mkv].Segments)))
	for k := range 20 {
		done[k/8] |= 1 << (k % 8)
	}
	fs := newFiles()
	h, _ := fs.Open(mkv)
	if _, err := h.WriteAt(src[n.Files[mkv].Name][:20*4096], 0); err != nil {
		t.Fatal(err)
	}
	_ = fs.Done(mkv)
	s, _ := newSched(t, f)
	w := work("j", n, fs)
	w.Progress = Progress{Done: map[int][]byte{mkv: done}}
	o := s.Download(t.Context(), w)

	if o.Reason != "" || o.Interrupted != nil {
		t.Fatalf("outcome %+v", o)
	}
	for k := range 20 {
		if slices.Contains(f.started(), msgID(n.Files[mkv].Name, k)) {
			t.Errorf("refetched done segment %d", k)
		}
	}
	if !bytes.Equal(fs.bytes(mkv), src[n.Files[mkv].Name]) {
		t.Errorf("resumed file differs from the source")
	}
	if done[0] != 0xff || len(o.Progress.Done[mkv]) != len(done) {
		t.Errorf("caller's bitmap changed or result has the wrong length")
	}
}

func TestProgressIsACopy(t *testing.T) {
	f := newFetcher(1)
	f.hold = make(chan *call)
	s, _ := newSched(t, f)
	n := f.synth("j", 1, 3)
	wait := engine(t.Context(), t, s, work("j", n, newFiles()))
	close(next(t, f.hold).release)
	c := next(t, f.hold)
	p, ok := s.Progress("j")
	if !ok || !isSet(p, 0, 0) {
		t.Fatalf("progress %+v %v", p, ok)
	}
	p.Done[0][0] = 0
	p.Damaged = true
	if q, _ := s.Progress("j"); !isSet(q, 0, 0) || q.Damaged {
		t.Errorf("changing a returned Progress changed the job's: %+v", q)
	}
	close(c.release)
	close(next(t, f.hold).release)
	wait()
}

func TestPrecheck(t *testing.T) {
	for _, tc := range []struct {
		missing    int
		wantReason job.Reason
	}{
		{0, ""},
		{15, ""},
		{16, job.ReasonMissingArticles},
	} {
		f := newFetcher(4)
		n, _ := f.dir(t, "set1", 4096)
		for k := range tc.missing {
			f.missing[msgID(n.Files[mkv].Name, k)] = true
		}
		s, _ := newSched(t, f)
		fs := newFiles()
		v := s.Precheck(t.Context(), work("j", n, fs))
		total := 0
		for _, file := range n.Files {
			total += len(file.Segments)
		}
		if v.Err != nil || v.Checked != total || v.Missing != tc.missing || v.Reason != tc.wantReason {
			t.Errorf("missing %d: verdict %+v, want checked %d reason %q", tc.missing, v, total, tc.wantReason)
		}
		if got := f.started(); tc.missing == 0 && len(got) > 0 {
			t.Errorf("clean pre-check fetched %v", got)
		}
		if len(fs.files) > 0 {
			t.Errorf("pre-check wrote job files")
		}
	}
}

type noProviderStat struct{ *fakeFetcher }

func (noProviderStat) Stat(context.Context, article.Article) error { return article.ErrNoProvider }

func TestPrecheckStopsWithoutProvider(t *testing.T) {
	f := newFetcher(4)
	n := f.synth("j", 2, 50)
	s, _ := newSched(t, noProviderStat{f})
	if v := s.Precheck(t.Context(), work("j", n, newFiles())); !errors.Is(v.Err, article.ErrNoProvider) || v.Reason != "" {
		t.Errorf("verdict %+v", v)
	}
}

func TestIdleReasons(t *testing.T) {
	f := newFetcher(2)
	f.hold = make(chan *call)
	s, reg := newSched(t, f)
	if r := s.Idle(); r != metrics.IdleNoWork {
		t.Errorf("idle before any job: %v", r)
	}
	s.SetGate(false)
	time.Sleep(20 * time.Millisecond)
	if r := s.Idle(); r != metrics.IdlePaused {
		t.Errorf("idle with the gate closed: %v", r)
	}
	if got := idleSeconds(t, reg, "paused"); got < 0.02 {
		t.Errorf("paused seconds %v, want at least 0.02", got)
	}
	s.SetGate(true)

	n := f.synth("j", 1, 4)
	wait := engine(t.Context(), t, s, work("j", n, newFiles()))
	held := []*call{next(t, f.hold), next(t, f.hold)}
	if r := s.Idle(); r != metrics.IdleConnsSaturated {
		t.Errorf("idle with the budget full: %v", r)
	}
	f.capacity.Store(1)
	if r := s.Idle(); r != metrics.IdleProviderBackoff {
		t.Errorf("idle after capacity dropped: %v", r)
	}
	f.capacity.Store(2)
	for _, c := range held {
		close(c.release)
	}
	close(next(t, f.hold).release)
	close(next(t, f.hold).release)
	wait()
	if r := s.Idle(); r != metrics.IdleNoWork {
		t.Errorf("idle after the job: %v", r)
	}
}

// TestProvidersChangedResetsPeak: a provider change that lowers capacity is
// the new full link, not a backoff.
func TestProvidersChangedResetsPeak(t *testing.T) {
	f := newFetcher(2)
	f.hold = make(chan *call)
	s, _ := newSched(t, f)
	wait := engine(t.Context(), t, s, work("j", f.synth("j", 1, 3), newFiles()))
	held := []*call{next(t, f.hold), next(t, f.hold)}
	f.capacity.Store(1)
	s.ProvidersChanged()
	if r := s.Idle(); r != metrics.IdleConnsSaturated {
		t.Errorf("idle after a provider change lowered capacity: %v", r)
	}
	f.capacity.Store(2)
	for _, c := range held {
		close(c.release)
	}
	close(next(t, f.hold).release)
	wait()
}

// laneFetcher holds one slot for its STAT lane while a Stat runs, as
// usenet.Pool does, and reads the budget mid-Stat as engine's Idle timer may.
type laneFetcher struct {
	*fakeFetcher
	s *Sched
}

func (f *laneFetcher) Stat(ctx context.Context, a article.Article) error {
	c := f.capacity.Add(-1)
	defer f.capacity.Store(c + 1)
	f.s.Idle()
	return f.fakeFetcher.Stat(ctx, a)
}

func TestPrecheckEndIsNotBackoff(t *testing.T) {
	f := newFetcher(2)
	f.hold = make(chan *call)
	lf := &laneFetcher{fakeFetcher: f}
	s, reg := newSched(t, lf)
	lf.s = s
	wait := engine(t.Context(), t, s, work("j", f.synth("j", 1, 2), newFiles()))
	held := []*call{next(t, f.hold), next(t, f.hold)}
	if v := s.Precheck(t.Context(), work("p", f.synth("p", 1, 1), newFiles())); v.Err != nil {
		t.Fatalf("pre-check: %+v", v)
	}
	time.Sleep(20 * time.Millisecond)
	if r := s.Idle(); r != metrics.IdleConnsSaturated {
		t.Errorf("idle after the pre-check: %v", r)
	}
	if got := idleSeconds(t, reg, "provider_backoff"); got != 0 {
		t.Errorf("provider_backoff seconds %v with no backoff", got)
	}
	for _, c := range held {
		close(c.release)
	}
	wait()
}

func idleSeconds(t *testing.T, reg interface {
	Gather() ([]*dto.MetricFamily, error)
}, reason string) float64 {
	t.Helper()
	mfs, err := reg.Gather()
	if err != nil {
		t.Fatal(err)
	}
	for _, mf := range mfs {
		if mf.GetName() != "snzbd_idle_seconds_total" {
			continue
		}
		for _, m := range mf.GetMetric() {
			for _, l := range m.GetLabel() {
				if l.GetName() == "reason" && l.GetValue() == reason {
					return m.GetCounter().GetValue()
				}
			}
		}
	}
	t.Fatalf("no idle series for %s", reason)
	return 0
}
