package jobdir

import (
	"errors"
	"fmt"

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
		p, err := inside(l.complete, published)
		if err != nil {
			return err
		}
		if p == l.complete {
			return fmt.Errorf("jobdir: refusing to remove complete/ itself")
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
