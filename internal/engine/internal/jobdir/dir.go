package jobdir

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
)

// ErrRemoved is returned by Open after the job's folders were removed.
var ErrRemoved = errors.New("jobdir: job folder removed")

// Dir is one job's incomplete/<job> folder. Files open on first use and stay
// open until Done, so open handles follow the files being written.
type Dir struct {
	l     *Layout
	path  string
	names []string

	// mu is the per-job lock: Open, Done, Sync and Remove hold it, so a
	// checkpoint's Sync never runs against files that Remove is closing.
	mu      sync.Mutex
	open    map[int]*file
	removed bool
}

type file struct {
	f       *os.File
	written atomic.Bool
}

func newDir(l *Layout, path string, names []string) *Dir {
	return &Dir{l: l, path: path, names: names, open: map[int]*file{}}
}

// Path is the job's incomplete/<job> folder.
func (d *Dir) Path() string { return d.path }

// Open returns NZB file i, creating it on first use.
func (d *Dir) Open(i int) (interface {
	io.ReaderAt
	io.WriterAt
}, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.removed {
		return nil, ErrRemoved
	}
	if f, ok := d.open[i]; ok {
		return f, nil
	}
	if i < 0 || i >= len(d.names) {
		return nil, fmt.Errorf("jobdir: file index %d out of range [0,%d)", i, len(d.names))
	}
	f, err := os.OpenFile(filepath.Join(d.path, d.names[i]), os.O_RDWR|os.O_CREATE, 0o666)
	if err != nil {
		return nil, wrap(OpOpen, err)
	}
	d.open[i] = &file{f: f}
	return d.open[i], nil
}

// Done fsyncs and closes file i. It returns the fsync and close errors,
// because NFS may report a failed write only at close.
func (d *Dir) Done(i int) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	f, ok := d.open[i]
	if !ok {
		return nil
	}
	delete(d.open, i)
	return f.close(d.l.fsync)
}

// Sync fsyncs the open files written since the last Sync. Files closed by
// Done were synced there.
func (d *Dir) Sync() error {
	d.mu.Lock()
	defer d.mu.Unlock()
	var errs []error
	for _, f := range d.open {
		if !f.written.Swap(false) {
			continue
		}
		if err := d.l.fsync(f.f); err != nil {
			f.written.Store(true)
			errs = append(errs, wrap(OpSync, err))
		}
	}
	return errors.Join(errs...)
}

// closeAll closes every open file without fsync, for Remove. The caller
// holds d.mu.
func (d *Dir) closeAll() error {
	var errs []error
	for i, f := range d.open {
		errs = append(errs, wrap(OpClose, f.f.Close()))
		delete(d.open, i)
	}
	d.removed = true
	return errors.Join(errs...)
}

func (f *file) ReadAt(p []byte, off int64) (int, error) {
	n, err := f.f.ReadAt(p, off)
	return n, wrap(OpRead, err)
}

func (f *file) WriteAt(p []byte, off int64) (int, error) {
	n, err := f.f.WriteAt(p, off)
	f.written.Store(true)
	return n, wrap(OpWrite, err)
}

func (f *file) close(fsync func(*os.File) error) error {
	var syncErr error
	if f.written.Load() {
		syncErr = wrap(OpSync, fsync(f.f))
	}
	return errors.Join(syncErr, wrap(OpClose, f.f.Close()))
}
