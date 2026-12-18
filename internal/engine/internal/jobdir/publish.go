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

// Adopt puts incomplete/<id>/src into staging/<id>/dst, for a downloaded
// file that is final as it is. It hard-links, or copies when the two folders
// are on different filesystems, and leaves src in place for Remove, so
// clearing staging after a crash never loses the download. dst appears
// whole or not at all. Adopt does nothing when dst already is src, and
// replaces dst when src changed since.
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
	si, err := os.Stat(src)
	if err != nil {
		return wrap(OpStat, err)
	}
	if di, err := os.Stat(dst); err == nil && os.SameFile(si, di) {
		return nil
	}
	tmp := dst + ".adopt"
	if err := os.Remove(tmp); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return wrap(OpRemove, err)
	}
	err = wrap(OpCopy, l.link(src, tmp))
	if errors.Is(err, ErrCrossDevice) {
		err = l.copyFile(src, tmp)
	}
	if err != nil {
		return err
	}
	return wrap(OpRename, os.Rename(tmp, dst))
}

// copyFile copies src to tmp and fsyncs it.
func (l *Layout) copyFile(src, tmp string) error {
	in, err := os.Open(src)
	if err != nil {
		return wrap(OpCopy, err)
	}
	defer func() { _ = in.Close() }()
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
	return nil
}
