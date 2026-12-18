package jobdir

import (
	"fmt"
	"os"
	"path/filepath"
	"syscall"
)

// FreeSpace is the smaller of the free bytes under incomplete/ and staging/,
// the two places downloads and tools write.
func (l *Layout) FreeSpace() (uint64, error) {
	a, err := l.freeSpace(l.incomplete)
	if err != nil {
		return 0, wrap(OpStatfs, err)
	}
	b, err := l.freeSpace(l.staging)
	if err != nil {
		return 0, wrap(OpStatfs, err)
	}
	return min(a, b), nil
}

// CheckDevice checks that staging/ and each category folder share the
// filesystem of complete/, so that Publish is one rename. A category folder
// that does not exist yet is checked through its nearest existing parent.
// A mismatch wraps ErrCrossDevice and names both device IDs.
func (l *Layout) CheckDevice(folders ...string) error {
	want, err := l.device(l.complete)
	if err != nil {
		return wrap(OpStat, err)
	}
	paths := []string{l.staging}
	for _, f := range folders {
		p, err := inside(l.complete, f)
		if err != nil {
			return err
		}
		paths = append(paths, existing(p))
	}
	for _, p := range paths {
		got, err := l.device(p)
		if err != nil {
			return wrap(OpStat, err)
		}
		if got != want {
			return fmt.Errorf("%w: %s is on device %d, %s on device %d", ErrCrossDevice, p, got, l.complete, want)
		}
	}
	return nil
}

// Probe writes, fsyncs and removes a small file in incomplete/ and in
// staging/. A nil result means the storage works again.
func (l *Layout) Probe() error {
	for _, root := range []string{l.incomplete, l.staging} {
		if err := l.probe(filepath.Join(root, probeName)); err != nil {
			return err
		}
	}
	return nil
}

func (l *Layout) probe(path string) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o666)
	if err != nil {
		return wrap(OpProbe, err)
	}
	_, err = f.Write([]byte("ok\n"))
	if err == nil {
		err = l.fsync(f)
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Remove(path)
	}
	return wrap(OpProbe, err)
}

func existing(p string) string {
	for {
		if _, err := os.Stat(p); err == nil {
			return p
		}
		parent := filepath.Dir(p)
		if parent == p {
			return p
		}
		p = parent
	}
}

func statfsFree(dir string) (uint64, error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(dir, &st); err != nil {
		return 0, &os.PathError{Op: "statfs", Path: dir, Err: err}
	}
	return st.Bavail * uint64(st.Bsize), nil
}

func statDevice(path string) (uint64, error) {
	fi, err := os.Stat(path)
	if err != nil {
		return 0, err
	}
	return uint64(fi.Sys().(*syscall.Stat_t).Dev), nil //nolint:unconvert // Dev is int32 on darwin
}
