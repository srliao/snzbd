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
	_, err = l.fixEntry(path)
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

// fixEntry gives path the group of complete/ and the mode snzbd's own files
// get under umask 002: 0775 plus setgid for a folder, 0775 for an
// executable, 0664 for any other file. unrar and 7zz restore the mode stored
// in an archive, which can be 0644 or 0666, so the umask alone is not enough.
// It reports whether it had to change anything.
func (l *Layout) fixEntry(path string) (bool, error) {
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
	want, ok := publishMode(fi.Mode())
	if ok && fi.Mode()&(fs.ModePerm|fs.ModeSetgid) != want {
		if err := os.Chmod(path, want); err != nil {
			return false, wrap(OpGroup, err)
		}
		fixed = true
	}
	return fixed, nil
}

// publishMode returns the mode for a folder or regular file, and false for
// anything else, such as a symlink, whose mode chmod would not touch.
func publishMode(m fs.FileMode) (fs.FileMode, bool) {
	switch {
	case m.IsDir():
		return 0o775 | fs.ModeSetgid, true
	case !m.IsRegular():
		return 0, false
	case m&0o111 != 0:
		return 0o775, true
	default:
		return 0o664, true
	}
}

// fixTree runs fixEntry on root and everything below it and counts the
// entries it changed.
func (l *Layout) fixTree(root string) (int, error) {
	n := 0
	err := filepath.WalkDir(root, func(path string, _ fs.DirEntry, err error) error {
		if err != nil {
			return wrap(OpGroup, err)
		}
		fixed, err := l.fixEntry(path)
		if fixed {
			n++
		}
		return err
	})
	return n, err
}
