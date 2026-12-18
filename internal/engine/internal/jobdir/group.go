package jobdir

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
)

// mkdir creates path with the group of complete/ and the setgid bit, so the
// files tools write under it inherit that group. An existing folder is left
// as it is.
func (l *Layout) mkdir(path string) error {
	err := os.Mkdir(path, 0o777)
	if errors.Is(err, fs.ErrExist) {
		return nil
	}
	if err != nil {
		return wrap(OpCreate, err)
	}
	_, err = l.fixGroup(path)
	return err
}

func (l *Layout) mkdirAll(path string) error {
	if fi, err := os.Stat(path); err == nil && fi.IsDir() {
		return nil
	}
	if parent := filepath.Dir(path); parent != path {
		if err := l.mkdirAll(parent); err != nil {
			return err
		}
	}
	return l.mkdir(path)
}

// fixGroup gives path the group of complete/, and the setgid bit when it is
// a folder. It reports whether it had to change anything.
func (l *Layout) fixGroup(path string) (bool, error) {
	fi, err := os.Lstat(path)
	if err != nil {
		return false, wrap(OpGroup, err)
	}
	fixed := false
	if int(fi.Sys().(*syscall.Stat_t).Gid) != l.gid {
		if err := os.Lchown(path, -1, l.gid); err != nil {
			return false, wrap(OpGroup, err)
		}
		fixed = true
	}
	if fi.IsDir() && fi.Mode()&fs.ModeSetgid == 0 {
		if err := os.Chmod(path, fi.Mode().Perm()|fs.ModeSetgid); err != nil {
			return false, wrap(OpGroup, err)
		}
		fixed = true
	}
	return fixed, nil
}

// fixTree runs fixGroup on root and everything below it and counts the
// entries it changed.
func (l *Layout) fixTree(root string) (int, error) {
	n := 0
	err := filepath.WalkDir(root, func(path string, _ fs.DirEntry, err error) error {
		if err != nil {
			return wrap(OpGroup, err)
		}
		fixed, err := l.fixGroup(path)
		if fixed {
			n++
		}
		return err
	})
	return n, err
}
