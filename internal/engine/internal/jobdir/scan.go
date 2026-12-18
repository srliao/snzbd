package jobdir

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
)

const probeName = ".snzbd-probe"

// Listing is what Scan found. Incomplete and Staging hold folder names,
// which are job IDs for folders jobdir made. Complete holds paths relative
// to complete/, such as "tv/Show.S01E01".
type Listing struct {
	Incomplete       []string
	Staging          []string
	Complete         []string
	CompleteReadable bool
}

// Scan lists incomplete/, staging/ and each category folder in complete/.
// A category folder that does not exist yet is empty. When complete/ or a
// category folder cannot be read, CompleteReadable is false, so cleanup
// acts on nothing it cannot see.
func (l *Layout) Scan(folders ...string) (Listing, error) {
	var out Listing
	var err error
	if out.Incomplete, err = names(l.incomplete); err != nil {
		return Listing{}, err
	}
	if out.Staging, err = names(l.staging); err != nil {
		return Listing{}, err
	}
	out.Complete, out.CompleteReadable = l.scanComplete(folders)
	return out, nil
}

func (l *Layout) scanComplete(folders []string) ([]string, bool) {
	if _, err := os.ReadDir(l.complete); err != nil {
		return nil, false
	}
	cats := make([]string, 0, len(folders))
	for _, f := range folders {
		cats = append(cats, filepath.Clean(f))
	}
	var out []string
	for _, cat := range cats {
		dir, err := inside(l.complete, cat)
		if err != nil {
			return nil, false
		}
		entries, err := os.ReadDir(dir)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, false
		}
		for _, e := range entries {
			rel := filepath.Join(cat, e.Name())
			if !slices.Contains(cats, rel) {
				out = append(out, rel)
			}
		}
	}
	return out, true
}

func names(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, wrap(OpScan, err)
	}
	out := make([]string, 0, len(entries))
	for _, e := range entries {
		if e.Name() != probeName {
			out = append(out, e.Name())
		}
	}
	return out, nil
}
