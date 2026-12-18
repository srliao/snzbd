package jobdir

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"

	"github.com/srliao/snzbd/internal/core/job"
)

// Remove closes the job's open files, then deletes incomplete/<id>,
// staging/<id> and, when published is not empty, the published folder,
// which must be inside complete/. Closing first keeps NFS from leaving
// .nfs* files behind. Missing folders are not an error, so a Remove cut
// short by a crash can run again.
func (l *Layout) Remove(id job.ID, published string) error {
	inc, err := jobPath(l.incomplete, id)
	if err != nil {
		return err
	}
	stg, _ := jobPath(l.staging, id)
	paths := []string{inc, stg}
	if published != "" {
		p, err := l.published(published)
		if err != nil {
			return err
		}
		paths = append(paths, p)
	}

	l.mu.Lock()
	d := l.dirs[id]
	delete(l.dirs, id)
	l.mu.Unlock()

	var errs []error
	if d != nil {
		d.mu.Lock()
		defer d.mu.Unlock()
		errs = append(errs, d.closeAll())
	}
	for _, p := range paths {
		errs = append(errs, wrap(OpRemove, l.removeAll(p)))
	}
	return errors.Join(errs...)
}

// ClearStage deletes staging/<id> only, for a post-processing that restarts
// from the downloaded files. A missing folder is not an error.
func (l *Layout) ClearStage(id job.ID) error {
	stg, err := jobPath(l.staging, id)
	if err != nil {
		return err
	}
	return wrap(OpRemove, l.removeAll(stg))
}

// RemoveEmpty deletes a published folder inside complete/ only while it is
// empty. A missing folder is not an error; a folder that gained entries is.
func (l *Layout) RemoveEmpty(published string) error {
	p, err := l.published(published)
	if err != nil {
		return err
	}
	if err := os.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return wrap(OpRemove, err)
	}
	return nil
}

// Output reports what is at a published path inside complete/: whether it
// exists, and whether it is an empty folder.
func (l *Layout) Output(published string) (exists, empty bool, err error) {
	p, err := l.published(published)
	if err != nil {
		return false, false, err
	}
	fi, err := os.Lstat(p)
	if errors.Is(err, fs.ErrNotExist) {
		return false, false, nil
	}
	if err != nil {
		return false, false, wrap(OpStat, err)
	}
	if !fi.IsDir() {
		return true, false, nil
	}
	d, err := os.Open(p)
	if err != nil {
		return false, false, wrap(OpScan, err)
	}
	defer func() { _ = d.Close() }()
	if _, err := d.Readdirnames(1); errors.Is(err, io.EOF) {
		return true, true, nil
	} else if err != nil {
		return false, false, wrap(OpScan, err)
	}
	return true, false, nil
}

func (l *Layout) published(path string) (string, error) {
	p, err := inside(l.complete, path)
	if err != nil {
		return "", err
	}
	if p == l.complete {
		return "", fmt.Errorf("jobdir: refusing to act on complete/ itself")
	}
	return p, nil
}
