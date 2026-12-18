package jobdir

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"syscall"

	"github.com/srliao/snzbd/internal/core/job"
	"github.com/srliao/snzbd/internal/core/pathsafe"
)

// ErrBadID is returned for a job ID that is not one safe path component.
var ErrBadID = errors.New("jobdir: job ID is not a safe folder name")

// Layout owns the three roots: incomplete/<job> while downloading,
// staging/<job> while post-processing, complete/<folder>/<name> once
// published.
type Layout struct {
	incomplete, staging, complete string
	gid                           int

	freeSpace func(dir string) (uint64, error)
	device    func(path string) (uint64, error)
	fsync     func(*os.File) error
	rename    func(src, dst string) error
	link      func(src, dst string) error
	removeAll func(path string) error

	mu   sync.Mutex
	dirs map[job.ID]*Dir
}

type Option func(*Layout)

// WithFreeSpace replaces the statfs lookup behind FreeSpace.
func WithFreeSpace(f func(dir string) (uint64, error)) Option {
	return func(l *Layout) { l.freeSpace = f }
}

// WithDevice replaces the stat lookup of a path's device ID behind CheckDevice.
func WithDevice(f func(path string) (uint64, error)) Option {
	return func(l *Layout) { l.device = f }
}

// New reads the group of complete/, which every folder jobdir creates gets
// along with the setgid bit, and creates the incomplete/ and staging/ roots
// when they are missing.
func New(incomplete, staging, complete string, opts ...Option) (*Layout, error) {
	l := &Layout{
		incomplete: filepath.Clean(incomplete),
		staging:    filepath.Clean(staging),
		complete:   filepath.Clean(complete),
		freeSpace:  statfsFree,
		device:     statDevice,
		fsync:      (*os.File).Sync,
		rename:     os.Rename,
		link:       os.Link,
		removeAll:  os.RemoveAll,
		dirs:       map[job.ID]*Dir{},
	}
	for _, o := range opts {
		o(l)
	}
	fi, err := os.Stat(l.complete)
	if err != nil {
		return nil, wrap(OpStat, err)
	}
	l.gid = int(fi.Sys().(*syscall.Stat_t).Gid)
	for _, root := range []string{l.incomplete, l.staging} {
		if err := l.mkdirAll(root); err != nil {
			return nil, err
		}
	}
	return l, nil
}

// Create makes incomplete/<id> when it is missing and returns the job's Dir.
// names[i] is the NZB name of file i; each is made safe and unique within
// the job, the same way on every call, so a resumed job finds its files.
func (l *Layout) Create(id job.ID, names []string) (*Dir, error) {
	path, err := jobPath(l.incomplete, id)
	if err != nil {
		return nil, err
	}
	if err := l.mkdir(path); err != nil {
		return nil, err
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if d, ok := l.dirs[id]; ok {
		return d, nil
	}
	d := newDir(l, path, safeNames(names))
	l.dirs[id] = d
	return d, nil
}

// Stage makes staging/<id> when it is missing and returns its path, where
// the tools write their output.
func (l *Layout) Stage(id job.ID) (string, error) {
	path, err := jobPath(l.staging, id)
	if err != nil {
		return "", err
	}
	return path, l.mkdir(path)
}

func safeNames(names []string) []string {
	taken := make(map[string]bool, len(names))
	out := make([]string, len(names))
	for i, n := range names {
		out[i] = pathsafe.Unique(pathsafe.Clean(n), func(s string) bool { return taken[s] })
		taken[out[i]] = true
	}
	return out
}

func jobPath(root string, id job.ID) (string, error) {
	s := string(id)
	if s == "" || pathsafe.Clean(s) != s {
		return "", fmt.Errorf("%w: %q", ErrBadID, s)
	}
	return filepath.Join(root, s), nil
}

// inside resolves p, relative to root unless absolute, and refuses a result
// outside root.
func inside(root, p string) (string, error) {
	if !pathsafe.Within(root, p) {
		return "", fmt.Errorf("jobdir: %q is not inside %s", p, root)
	}
	if filepath.IsAbs(p) {
		return filepath.Clean(p), nil
	}
	return filepath.Join(root, p), nil
}
