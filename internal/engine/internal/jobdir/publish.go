package jobdir

import (
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/srliao/snzbd/internal/core/job"
	"github.com/srliao/snzbd/internal/core/pathsafe"
)

// Publish moves staging/<id> to a unique name in complete/<folder>. Before
// the rename it fixes the group and setgid bit of every entry in the tree
// and calls record with the final path, so the path is saved before the
// folder appears. It returns the final path and how many entries it fixed.
func (l *Layout) Publish(id job.ID, folder, name string, record func(path string) error) (string, int, error) {
	src, err := jobPath(l.staging, id)
	if err != nil {
		return "", 0, err
	}
	dir, err := inside(l.complete, folder)
	if err != nil {
		return "", 0, err
	}
	fixed, err := l.fixTree(src)
	if err != nil {
		return "", fixed, err
	}
	if err := l.mkdirAll(dir); err != nil {
		return "", fixed, err
	}
	dst := filepath.Join(dir, pathsafe.Unique(pathsafe.Clean(name), func(n string) bool {
		_, err := os.Lstat(filepath.Join(dir, n))
		return !errors.Is(err, fs.ErrNotExist)
	}))
	if err := record(dst); err != nil {
		return "", fixed, err
	}
	if err := l.rename(src, dst); err != nil {
		return "", fixed, wrap(OpRename, err)
	}
	return dst, fixed, nil
}

// Adopt moves incomplete/<id>/src to staging/<id>/dst, for a downloaded file
// that is final as it is. It copies when the two folders are on different
// filesystems. When src is gone and dst exists, an earlier Adopt finished
// and Adopt does nothing.
func (l *Layout) Adopt(id job.ID, src, dst string) error {
	inc, err := jobPath(l.incomplete, id)
	if err != nil {
		return err
	}
	stg, err := l.Stage(id)
	if err != nil {
		return err
	}
	if src, err = inside(inc, src); err != nil {
		return err
	}
	if dst, err = inside(stg, dst); err != nil {
		return err
	}
	if _, err := os.Lstat(src); errors.Is(err, fs.ErrNotExist) {
		if _, derr := os.Lstat(dst); derr == nil {
			return nil
		}
	}
	if err := wrap(OpRename, l.rename(src, dst)); !errors.Is(err, ErrCrossDevice) {
		return err
	}
	if err := l.copyFile(src, dst); err != nil {
		return err
	}
	return wrap(OpRemove, os.Remove(src))
}

// copyFile copies src to a temporary name beside dst, fsyncs it, then
// renames it into place, so a crash never leaves a short dst.
func (l *Layout) copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return wrap(OpCopy, err)
	}
	defer func() { _ = in.Close() }()
	tmp := dst + ".adopt"
	out, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o666)
	if err != nil {
		return wrap(OpCopy, err)
	}
	_, err = io.Copy(out, in)
	if err == nil {
		err = wrap(OpSync, l.fsync(out))
	}
	if cerr := out.Close(); err == nil {
		err = wrap(OpClose, cerr)
	}
	if err != nil {
		_ = os.Remove(tmp)
		return wrap(OpCopy, err)
	}
	return wrap(OpRename, os.Rename(tmp, dst))
}
