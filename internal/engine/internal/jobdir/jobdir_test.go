package jobdir

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"syscall"
	"testing"

	"github.com/srliao/snzbd/internal/core/job"
)

type roots struct{ incomplete, staging, complete string }

func newLayout(t *testing.T, opts ...Option) (*Layout, roots) {
	t.Helper()
	base := t.TempDir()
	r := roots{filepath.Join(base, "incomplete"), filepath.Join(base, "staging"), filepath.Join(base, "complete")}
	if err := os.Mkdir(r.complete, 0o775); err != nil {
		t.Fatal(err)
	}
	l, err := New(r.incomplete, r.staging, r.complete, opts...)
	if err != nil {
		t.Fatal(err)
	}
	return l, r
}

// otherGroup returns a supplementary group of this process that differs from
// the primary one, so tests can see that jobdir copies a group it did not
// get by default.
func otherGroup(t *testing.T) int {
	t.Helper()
	gids, err := os.Getgroups()
	if err != nil {
		t.Fatal(err)
	}
	for _, g := range gids {
		if g != os.Getgid() {
			return g
		}
	}
	t.Skip("process has no supplementary group")
	return 0
}

func gidOf(t *testing.T, path string) int {
	t.Helper()
	fi, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	return int(fi.Sys().(*syscall.Stat_t).Gid)
}

func writeFile(t *testing.T, path, data string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o775); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(data), 0o664); err != nil {
		t.Fatal(err)
	}
}

func TestCreateOpenWriteRead(t *testing.T) {
	l, r := newLayout(t)
	d, err := l.Create("j1", []string{"a.rar", "../../evil", "a.rar"})
	if err != nil {
		t.Fatal(err)
	}
	for i, data := range []string{"one", "two", "three"} {
		f, err := d.Open(i)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.WriteAt([]byte(data), 2); err != nil {
			t.Fatal(err)
		}
		buf := make([]byte, len(data))
		if _, err := f.ReadAt(buf, 2); err != nil || string(buf) != data {
			t.Fatalf("ReadAt = %q, %v", buf, err)
		}
		if err := d.Done(i); err != nil {
			t.Fatal(err)
		}
	}
	got, _ := os.ReadDir(filepath.Join(r.incomplete, "j1"))
	var names []string
	for _, e := range got {
		names = append(names, e.Name())
	}
	if want := []string{".._.._evil", "a.rar", "a.rar.1"}; !slices.Equal(names, want) {
		t.Fatalf("files = %q, want %q", names, want)
	}
	if _, err := d.Open(3); err == nil {
		t.Fatal("Open out of range succeeded")
	}
}

func TestCreateIsIdempotent(t *testing.T) {
	l, _ := newLayout(t)
	d1, err := l.Create("j1", []string{"x"})
	if err != nil {
		t.Fatal(err)
	}
	f, _ := d1.Open(0)
	if _, err := f.WriteAt([]byte("keep"), 0); err != nil {
		t.Fatal(err)
	}
	if err := d1.Done(0); err != nil {
		t.Fatal(err)
	}
	d2, err := l.Create("j1", []string{"x"})
	if err != nil {
		t.Fatal(err)
	}
	f, _ = d2.Open(0)
	buf := make([]byte, 4)
	if _, err := f.ReadAt(buf, 0); err != nil || string(buf) != "keep" {
		t.Fatalf("resumed file = %q, %v", buf, err)
	}
}

func TestBadID(t *testing.T) {
	l, _ := newLayout(t)
	for _, id := range []job.ID{"", "..", ".", "a/b"} {
		if _, err := l.Create(id, nil); !errors.Is(err, ErrBadID) {
			t.Errorf("Create(%q) = %v, want ErrBadID", id, err)
		}
		if err := l.Remove(id, ""); !errors.Is(err, ErrBadID) {
			t.Errorf("Remove(%q) = %v, want ErrBadID", id, err)
		}
	}
}

func TestSyncOnlyWrittenFiles(t *testing.T) {
	l, _ := newLayout(t)
	var synced []string
	l.fsync = func(f *os.File) error {
		synced = append(synced, filepath.Base(f.Name()))
		return f.Sync()
	}
	d, _ := l.Create("j1", []string{"w", "r"})
	w, _ := d.Open(0)
	r, _ := d.Open(1)
	if _, err := r.ReadAt(make([]byte, 1), 0); err == nil {
		t.Fatal("read of empty file succeeded")
	}
	if _, err := w.WriteAt([]byte("x"), 0); err != nil {
		t.Fatal(err)
	}
	if err := d.Sync(); err != nil {
		t.Fatal(err)
	}
	if err := d.Sync(); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(synced, []string{"w"}) {
		t.Fatalf("synced %q after write+Sync+Sync, want [w]", synced)
	}
	if _, err := w.WriteAt([]byte("y"), 1); err != nil {
		t.Fatal(err)
	}
	if err := d.Done(0); err != nil {
		t.Fatal(err)
	}
	if err := d.Done(1); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(synced, []string{"w", "w"}) {
		t.Fatalf("synced %q, want Done to sync the written file only", synced)
	}
}

func TestSyncFailureRetries(t *testing.T) {
	l, _ := newLayout(t)
	fail := true
	l.fsync = func(f *os.File) error {
		if fail {
			return &os.PathError{Op: "fsync", Path: f.Name(), Err: syscall.EIO}
		}
		return f.Sync()
	}
	d, _ := l.Create("j1", []string{"w"})
	w, _ := d.Open(0)
	if _, err := w.WriteAt([]byte("x"), 0); err != nil {
		t.Fatal(err)
	}
	err := d.Sync()
	var oe *OpError
	if !IsStorageError(err) || !errors.As(err, &oe) || oe.Op != OpSync || oe.Code() != "EIO" {
		t.Fatalf("Sync = %v, want a sync EIO OpError", err)
	}
	fail = false
	calls := 0
	l.fsync = func(f *os.File) error { calls++; return f.Sync() }
	if err := d.Sync(); err != nil || calls != 1 {
		t.Fatalf("retry Sync = %v with %d fsyncs, want 1", err, calls)
	}
}

func TestRemoveClosesBeforeUnlink(t *testing.T) {
	l, r := newLayout(t)
	d, _ := l.Create("j1", []string{"a", "b"})
	a, _ := d.Open(0)
	if _, err := d.Open(1); err != nil {
		t.Fatal(err)
	}
	if _, err := l.Stage("j1"); err != nil {
		t.Fatal(err)
	}
	var openAtUnlink []int
	l.removeAll = func(p string) error {
		openAtUnlink = append(openAtUnlink, len(d.open))
		return os.RemoveAll(p)
	}
	if err := l.Remove("j1", ""); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(openAtUnlink, []int{0, 0}) {
		t.Fatalf("open files at each unlink = %v, want all closed", openAtUnlink)
	}
	if _, err := a.WriteAt([]byte("x"), 0); !errors.Is(err, os.ErrClosed) {
		t.Fatalf("write after Remove = %v, want ErrClosed", err)
	}
	for _, p := range []string{filepath.Join(r.incomplete, "j1"), filepath.Join(r.staging, "j1")} {
		if _, err := os.Stat(p); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("%s still there: %v", p, err)
		}
	}
	if _, err := d.Open(0); !errors.Is(err, ErrRemoved) {
		t.Fatalf("Open after Remove = %v, want ErrRemoved", err)
	}
	if err := d.Sync(); err != nil {
		t.Fatalf("Sync after Remove = %v", err)
	}
	if err := l.Remove("j1", ""); err != nil {
		t.Fatalf("second Remove = %v", err)
	}
}

func TestRemovePublished(t *testing.T) {
	l, r := newLayout(t)
	pub := filepath.Join(r.complete, "tv", "Show")
	writeFile(t, filepath.Join(pub, "e.mkv"), "x")
	for _, bad := range []string{"../outside", r.complete, r.complete + "/tv/.."} {
		if err := l.Remove("j1", bad); err == nil {
			t.Fatalf("Remove(%q) succeeded", bad)
		}
	}
	if err := l.Remove("j1", pub); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(pub); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("published folder still there: %v", err)
	}
	if _, err := os.Stat(filepath.Join(r.complete, "tv")); err != nil {
		t.Fatalf("category folder removed: %v", err)
	}
}

func TestPublishUniqueName(t *testing.T) {
	l, r := newLayout(t)
	writeFile(t, filepath.Join(r.complete, "tv", "Show.S01E01", "old.mkv"), "old")
	stg, err := l.Stage("j1")
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(stg, "new.mkv"), "new")
	var recorded string
	dst, _, err := l.Publish("j1", "tv", "Show.S01E01", func(p string) error {
		recorded = p
		if _, err := os.Stat(p); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("target exists when recorded: %v", err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(r.complete, "tv", "Show.S01E01.1")
	if dst != want || recorded != want {
		t.Fatalf("Publish = %q, recorded %q, want %q", dst, recorded, want)
	}
	if b, err := os.ReadFile(filepath.Join(want, "new.mkv")); err != nil || string(b) != "new" {
		t.Fatalf("published file = %q, %v", b, err)
	}
	if b, _ := os.ReadFile(filepath.Join(r.complete, "tv", "Show.S01E01", "old.mkv")); string(b) != "old" {
		t.Fatal("existing folder changed")
	}
	if _, err := os.Stat(stg); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("staging still there: %v", err)
	}
}

func TestPublishRecordErrorStops(t *testing.T) {
	l, r := newLayout(t)
	stg, _ := l.Stage("j1")
	boom := errors.New("db down")
	if _, _, err := l.Publish("j1", "tv", "Show", func(string) error { return boom }); !errors.Is(err, boom) {
		t.Fatalf("Publish = %v, want record error", err)
	}
	if _, err := os.Stat(stg); err != nil {
		t.Fatalf("staging moved despite record error: %v", err)
	}
	if _, err := os.Stat(filepath.Join(r.complete, "tv", "Show")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatal("target created despite record error")
	}
}

func TestPublishedTreeGroupAndMode(t *testing.T) {
	gid := otherGroup(t)
	base := t.TempDir()
	complete := filepath.Join(base, "complete")
	if err := os.Mkdir(complete, 0o775); err != nil {
		t.Fatal(err)
	}
	if err := os.Chown(complete, -1, gid); err != nil {
		t.Fatal(err)
	}
	l, err := New(filepath.Join(base, "incomplete"), filepath.Join(base, "staging"), complete)
	if err != nil {
		t.Fatal(err)
	}
	stg, err := l.Stage("j1")
	if err != nil {
		t.Fatal(err)
	}
	// A tool that writes a subfolder with the creator's group and no setgid,
	// as on a filesystem where setgid inheritance did not happen.
	writeFile(t, filepath.Join(stg, "sub", "deep", "e.mkv"), "x")
	writeFile(t, filepath.Join(stg, "e.nfo"), "x")
	for _, p := range []string{"sub", "sub/deep", "sub/deep/e.mkv", "e.nfo"} {
		if err := os.Lchown(filepath.Join(stg, p), -1, os.Getgid()); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chmod(filepath.Join(stg, "sub"), 0o775); err != nil {
		t.Fatal(err)
	}

	dst, fixed, err := l.Publish("j1", "tv/hd", "Show", func(string) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	if fixed != 4 {
		t.Errorf("fixed %d entries, want 4", fixed)
	}
	var seen int
	check := func(p string) {
		fi, err := os.Lstat(p)
		if err != nil {
			t.Fatal(err)
		}
		seen++
		if g := gidOf(t, p); g != gid {
			t.Errorf("%s group %d, want %d", p, g, gid)
		}
		if fi.IsDir() && fi.Mode()&fs.ModeSetgid == 0 {
			t.Errorf("%s mode %v, want setgid", p, fi.Mode())
		}
	}
	check(filepath.Join(complete, "tv"))
	check(filepath.Join(complete, "tv", "hd"))
	_ = filepath.WalkDir(dst, func(p string, _ fs.DirEntry, err error) error {
		if err != nil {
			t.Fatal(err)
		}
		check(p)
		return nil
	})
	if seen != 7 {
		t.Fatalf("checked %d entries, want 7", seen)
	}
	for _, p := range []string{l.incomplete, l.staging} {
		check(p)
	}
}

// publishedModes publishes job j1 and returns the permission and setgid
// bits of every entry in the published tree, by path relative to it.
func publishedModes(t *testing.T, l *Layout) map[string]fs.FileMode {
	t.Helper()
	dst, _, err := l.Publish("j1", "movies", "Film", func(string) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	modes := map[string]fs.FileMode{}
	err = filepath.WalkDir(dst, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		fi, err := d.Info()
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dst, p)
		modes[rel] = fi.Mode() & (fs.ModePerm | fs.ModeSetgid)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return modes
}

// Archive tools restore the mode stored in the archive, whatever the umask,
// so Publish gives every entry the mode snzbd's own files get under umask
// 002: group-writable, never world-writable, executables kept executable.
func TestPublishMakesTreeGroupWritable(t *testing.T) {
	l, _ := newLayout(t)
	stg, err := l.Stage("j1")
	if err != nil {
		t.Fatal(err)
	}
	stored := map[string]fs.FileMode{
		"movie.mkv":    0o644,
		"movie.nfo":    0o666,
		"private.txt":  0o600,
		"run.sh":       0o755,
		"extras":       0o755,
		"extras/a.mkv": 0o444,
	}
	for _, p := range []string{"movie.mkv", "movie.nfo", "private.txt", "run.sh", "extras/a.mkv"} {
		writeFile(t, filepath.Join(stg, p), "x")
	}
	for p, m := range stored {
		if err := os.Chmod(filepath.Join(stg, p), m); err != nil {
			t.Fatal(err)
		}
	}

	got := publishedModes(t, l)
	want := map[string]fs.FileMode{
		".":            0o775 | fs.ModeSetgid,
		"movie.mkv":    0o664,
		"movie.nfo":    0o664,
		"private.txt":  0o664,
		"run.sh":       0o775,
		"extras":       0o775 | fs.ModeSetgid,
		"extras/a.mkv": 0o664,
	}
	for p, w := range want {
		if got[p] != w {
			t.Errorf("%s mode %v, want %v", p, got[p], w)
		}
	}
	if len(got) != len(want) {
		t.Errorf("published %d entries, want %d: %v", len(got), len(want), got)
	}
}

func TestPublishOutsideComplete(t *testing.T) {
	l, _ := newLayout(t)
	if _, err := l.Stage("j1"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := l.Publish("j1", "../x", "Show", func(string) error { return nil }); err == nil {
		t.Fatal("Publish outside complete/ succeeded")
	}
}

func TestPublishCrossDevice(t *testing.T) {
	l, _ := newLayout(t)
	if _, err := l.Stage("j1"); err != nil {
		t.Fatal(err)
	}
	l.rename = func(a, b string) error { return &os.LinkError{Op: "rename", Old: a, New: b, Err: syscall.EXDEV} }
	_, _, err := l.Publish("j1", "tv", "Show", func(string) error { return nil })
	var oe *OpError
	if !errors.Is(err, ErrCrossDevice) || !errors.As(err, &oe) || oe.Op != OpRename || oe.Code() != "EXDEV" {
		t.Fatalf("Publish = %v, want rename EXDEV ErrCrossDevice", err)
	}
}

func crossDevice(l *Layout) {
	l.link = func(a, b string) error { return &os.LinkError{Op: "link", Old: a, New: b, Err: syscall.EXDEV} }
}

func TestAdopt(t *testing.T) {
	for _, xdev := range []bool{false, true} {
		l, r := newLayout(t)
		if xdev {
			crossDevice(l)
		}
		src := filepath.Join(r.incomplete, "j1", "abc123")
		dst := filepath.Join(r.staging, "j1", "Movie.mkv")
		writeFile(t, src, "movie")
		writeFile(t, dst+".adopt", "short")
		check := func(want string) {
			t.Helper()
			for _, p := range []string{src, dst} {
				if b, err := os.ReadFile(p); err != nil || string(b) != want {
					t.Fatalf("xdev=%v: %s = %q, %v, want %q", xdev, p, b, err, want)
				}
			}
			if stg, _ := os.ReadDir(filepath.Dir(dst)); len(stg) != 1 {
				t.Fatalf("xdev=%v: staging has %d entries, want 1", xdev, len(stg))
			}
		}
		for range 2 {
			if err := l.Adopt("j1", "abc123", "Movie.mkv"); err != nil {
				t.Fatalf("xdev=%v: Adopt = %v", xdev, err)
			}
			check("movie")
		}
		if err := os.Remove(src); err != nil {
			t.Fatal(err)
		}
		writeFile(t, src, "repaired")
		if err := l.Adopt("j1", "abc123", "Movie.mkv"); err != nil {
			t.Fatalf("xdev=%v: Adopt after src changed = %v", xdev, err)
		}
		check("repaired")
		if err := l.Adopt("j1", "../../x", "y"); err == nil {
			t.Fatal("Adopt outside the job folder succeeded")
		}
	}
}

// A crash after Adopt and before Publish leaves the job post-processing, and
// startup recovery clears staging/<id>. The downloaded file must survive it.
func TestAdoptThenCrashKeepsDownload(t *testing.T) {
	for _, xdev := range []bool{false, true} {
		l, r := newLayout(t)
		if xdev {
			crossDevice(l)
		}
		src := filepath.Join(r.incomplete, "j1", "abc123")
		writeFile(t, src, "movie")
		if err := l.Adopt("j1", "abc123", "Movie.mkv"); err != nil {
			t.Fatal(err)
		}
		if err := os.RemoveAll(filepath.Join(r.staging, "j1")); err != nil {
			t.Fatal(err)
		}
		if b, err := os.ReadFile(src); err != nil || string(b) != "movie" {
			t.Fatalf("xdev=%v: download after staging was cleared = %q, %v", xdev, b, err)
		}
	}
}

func TestScan(t *testing.T) {
	l, r := newLayout(t)
	if _, err := l.Create("j1", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := l.Stage("j2"); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(r.complete, "tv", "Show.S01E01", "e.mkv"), "x")
	writeFile(t, filepath.Join(r.complete, "tv", "hd", "Show.S01E02", "e.mkv"), "x")
	writeFile(t, filepath.Join(r.complete, "stray.txt"), "x")
	if err := l.Probe(); err != nil {
		t.Fatal(err)
	}
	got, err := l.Scan("tv", "tv/hd", "movies")
	if err != nil {
		t.Fatal(err)
	}
	if !got.CompleteReadable ||
		!slices.Equal(got.Incomplete, []string{"j1"}) ||
		!slices.Equal(got.Staging, []string{"j2"}) ||
		!slices.Equal(got.Complete, []string{"tv/Show.S01E01", "tv/hd/Show.S01E02"}) {
		t.Fatalf("Scan = %+v", got)
	}
}

func TestScanUnreadableComplete(t *testing.T) {
	l, r := newLayout(t)
	if err := os.Chmod(r.complete, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(r.complete, 0o775) })
	got, err := l.Scan("tv")
	if err != nil {
		t.Fatal(err)
	}
	if got.CompleteReadable || got.Complete != nil {
		t.Fatalf("Scan of unreadable complete/ = %+v", got)
	}
}

func TestFreeSpaceStub(t *testing.T) {
	var asked []string
	l, r := newLayout(t, WithFreeSpace(func(dir string) (uint64, error) {
		asked = append(asked, dir)
		if dir == filepath.Clean(dir) && filepath.Base(dir) == "staging" {
			return 10, nil
		}
		return 1 << 40, nil
	}))
	free, err := l.FreeSpace()
	if err != nil || free != 10 {
		t.Fatalf("FreeSpace = %d, %v, want the stub's low 10", free, err)
	}
	if !slices.Equal(asked, []string{r.incomplete, r.staging}) {
		t.Fatalf("asked %q", asked)
	}
	l.freeSpace = func(dir string) (uint64, error) {
		return 0, &os.PathError{Op: "statfs", Path: dir, Err: syscall.ESTALE}
	}
	_, err = l.FreeSpace()
	var oe *OpError
	if !IsStorageError(err) || !errors.As(err, &oe) || oe.Op != OpStatfs {
		t.Fatalf("FreeSpace = %v, want statfs ESTALE", err)
	}
}

func TestFreeSpaceReal(t *testing.T) {
	l, _ := newLayout(t)
	if free, err := l.FreeSpace(); err != nil || free == 0 {
		t.Fatalf("FreeSpace = %d, %v", free, err)
	}
}

func TestCheckDevice(t *testing.T) {
	devs := map[string]uint64{}
	l, r := newLayout(t, WithDevice(func(p string) (uint64, error) {
		if d, ok := devs[p]; ok {
			return d, nil
		}
		return 1, nil
	}))
	if err := os.Mkdir(filepath.Join(r.complete, "tv"), 0o775); err != nil {
		t.Fatal(err)
	}
	if err := l.CheckDevice("tv", "movies/new"); err != nil {
		t.Fatalf("same device: %v", err)
	}
	devs[filepath.Join(r.complete, "tv")] = 2
	if err := l.CheckDevice("tv"); !errors.Is(err, ErrCrossDevice) {
		t.Fatalf("category on another device: %v, want ErrCrossDevice", err)
	}
	delete(devs, filepath.Join(r.complete, "tv"))
	devs[r.staging] = 3
	if err := l.CheckDevice(); !errors.Is(err, ErrCrossDevice) {
		t.Fatalf("staging on another device: %v, want ErrCrossDevice", err)
	}
	delete(devs, r.staging)
	if err := l.CheckDevice("../elsewhere"); err == nil {
		t.Fatal("folder outside complete/ passed")
	}
}

func TestCheckDeviceReal(t *testing.T) {
	l, _ := newLayout(t)
	if err := l.CheckDevice("tv"); err != nil {
		t.Fatal(err)
	}
}

func TestErrorIdentity(t *testing.T) {
	tests := []struct {
		errno            syscall.Errno
		storage, noSpace bool
		code             string
	}{
		{syscall.EIO, true, false, "EIO"},
		{syscall.ESTALE, true, false, "ESTALE"},
		{syscall.ENOSPC, false, true, "ENOSPC"},
		{syscall.EDQUOT, false, true, "EDQUOT"},
		{syscall.EACCES, false, false, "EACCES"},
	}
	for _, tt := range tests {
		err := wrap(OpWrite, &os.PathError{Op: "write", Path: "/x", Err: tt.errno})
		if IsStorageError(err) != tt.storage || errors.Is(err, ErrNoSpace) != tt.noSpace {
			t.Errorf("%v: storage %v, no space %v", tt.errno, IsStorageError(err), errors.Is(err, ErrNoSpace))
		}
		var oe *OpError
		if !errors.As(err, &oe) || oe.Code() != tt.code || oe.Op != OpWrite {
			t.Errorf("%v: OpError %+v", tt.errno, oe)
		}
	}
}

func TestConcurrentWritesSyncAndDone(t *testing.T) {
	l, _ := newLayout(t)
	d, _ := l.Create("j1", []string{"a", "b", "c", "d"})
	var wg sync.WaitGroup
	for i := range 4 {
		wg.Go(func() {
			f, err := d.Open(i)
			if err != nil {
				t.Error(err)
				return
			}
			for off := range int64(64) {
				if _, err := f.WriteAt([]byte{byte(i)}, off); err != nil {
					t.Error(err)
				}
			}
			if err := d.Done(i); err != nil {
				t.Error(err)
			}
		})
	}
	for range 20 {
		if err := d.Sync(); err != nil {
			t.Fatal(err)
		}
	}
	wg.Wait()
	if err := l.Remove("j1", ""); err != nil {
		t.Fatal(err)
	}
}

func TestClearStage(t *testing.T) {
	l, r := newLayout(t)
	writeFile(t, filepath.Join(r.incomplete, "j1", "a.bin"), "keep")
	writeFile(t, filepath.Join(r.staging, "j1", "half.mkv"), "drop")
	for range 2 {
		if err := l.ClearStage("j1"); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := os.Stat(filepath.Join(r.staging, "j1")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("staging/j1 still there: %v", err)
	}
	if _, err := os.Stat(filepath.Join(r.incomplete, "j1", "a.bin")); err != nil {
		t.Fatalf("incomplete/j1 touched: %v", err)
	}
	if err := l.ClearStage("../x"); !errors.Is(err, ErrBadID) {
		t.Fatalf("ClearStage(../x) = %v, want ErrBadID", err)
	}
}

func TestOutputAndRemoveEmpty(t *testing.T) {
	l, r := newLayout(t)
	full := filepath.Join(r.complete, "tv", "Full")
	writeFile(t, filepath.Join(full, "e.mkv"), "x")
	empty := filepath.Join(r.complete, "tv", "Empty")
	if err := os.MkdirAll(empty, 0o775); err != nil {
		t.Fatal(err)
	}
	missing := filepath.Join(r.complete, "tv", "Missing")
	for _, c := range []struct {
		path          string
		exists, empty bool
	}{{full, true, false}, {empty, true, true}, {missing, false, false}} {
		exists, isEmpty, err := l.Output(c.path)
		if err != nil || exists != c.exists || isEmpty != c.empty {
			t.Fatalf("Output(%s) = %v %v %v, want %v %v", c.path, exists, isEmpty, err, c.exists, c.empty)
		}
	}
	for _, bad := range []string{"../outside", r.complete} {
		if _, _, err := l.Output(bad); err == nil {
			t.Fatalf("Output(%q) succeeded", bad)
		}
		if err := l.RemoveEmpty(bad); err == nil {
			t.Fatalf("RemoveEmpty(%q) succeeded", bad)
		}
	}
	if err := l.RemoveEmpty(full); err == nil {
		t.Fatal("RemoveEmpty removed a folder with entries")
	}
	for _, p := range []string{empty, missing} {
		if err := l.RemoveEmpty(p); err != nil {
			t.Fatalf("RemoveEmpty(%s): %v", p, err)
		}
	}
	if _, err := os.Stat(empty); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("empty folder still there: %v", err)
	}
}
