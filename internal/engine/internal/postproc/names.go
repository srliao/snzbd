package postproc

import (
	"bytes"
	"cmp"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/srliao/snzbd/internal/core/par2"
	"github.com/srliao/snzbd/internal/core/pathsafe"
)

// headLen covers the 16 KiB par2.MatchNames hashes.
const headLen = 16 << 10

type download struct {
	name string
	info fs.FileInfo
	head []byte
}

func readFile(dir, name string) (download, error) {
	f, err := os.Open(filepath.Join(dir, name))
	if err != nil {
		return download{}, err
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return download{}, err
	}
	head := make([]byte, headLen)
	n, err := io.ReadFull(f, head)
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
		return download{}, err
	}
	return download{name: name, info: info, head: head[:n]}, nil
}

func scan(dir string) ([]download, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var out []download
	for _, e := range entries {
		if !e.Type().IsRegular() || strings.HasPrefix(e.Name(), linkPrefix) {
			continue
		}
		d, err := readFile(dir, e.Name())
		if err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, nil
}

// linkPrefix marks the par2 links this package makes, so a second run
// rebuilds them from the downloaded files instead of reading them back.
const linkPrefix = "snzbd-par2-"

// par2Set is one recovery set's par2 files, smallest first; index is parsed
// from the smallest file that parses.
type par2Set struct {
	id    [16]byte
	index par2.Index
	files []download
}

func par2Sets(dir string, dl []download) ([]*par2Set, error) {
	byID := map[[16]byte]*par2Set{}
	var sets []*par2Set
	for _, d := range dl {
		if !par2.IsPar2(d.head) || len(d.head) < 48 {
			continue
		}
		id := [16]byte(d.head[32:48])
		if byID[id] == nil {
			byID[id] = &par2Set{id: id}
			sets = append(sets, byID[id])
		}
		byID[id].files = append(byID[id].files, d)
	}
	var parsed []*par2Set
	for _, s := range sets {
		slices.SortFunc(s.files, func(a, b download) int {
			return cmp.Or(cmp.Compare(a.info.Size(), b.info.Size()), strings.Compare(a.name, b.name))
		})
		for _, f := range s.files {
			ix, err := parseIndex(dir, f)
			if errors.Is(err, par2.ErrInvalid) {
				continue
			}
			if err != nil {
				return nil, err
			}
			s.index = ix
			parsed = append(parsed, s)
			break
		}
	}
	return parsed, nil
}

func parseIndex(dir string, d download) (par2.Index, error) {
	f, err := os.Open(filepath.Join(dir, d.name))
	if err != nil {
		return par2.Index{}, err
	}
	defer func() { _ = f.Close() }()
	return par2.ParseIndex(f, d.info.Size())
}

// link hard-links the set's files to <base>.par2 and <base>.volNN.par2,
// because par2 verify finds volumes only by that pattern and skips symlinks.
// It returns the index link's path.
func (s *par2Set) link(dir string) (string, error) {
	base := filepath.Join(dir, linkPrefix+hex.EncodeToString(s.id[:8]))
	for i, f := range s.files {
		name := base + ".par2"
		if i > 0 {
			name = fmt.Sprintf("%s.vol%02d.par2", base, i)
		}
		if err := link(filepath.Join(dir, f.name), name); err != nil {
			return "", err
		}
	}
	return base + ".par2", nil
}

var errNameTaken = errors.New("name taken by another file")

// link makes newname a hard link to oldname. A link left by an earlier run
// is kept.
func link(oldname, newname string) error {
	err := os.Link(oldname, newname)
	if !errors.Is(err, fs.ErrExist) {
		return err
	}
	a, err := os.Stat(oldname)
	if err != nil {
		return err
	}
	b, err := os.Stat(newname)
	if err != nil {
		return err
	}
	if !os.SameFile(a, b) {
		return fmt.Errorf("link %s: %w", newname, errNameTaken)
	}
	return nil
}

// restoreNames gives each data file its real name from the par2 index, by
// a hard link beside it, and returns the names of the data files in dir.
// Names the index lists but no file matched are included, because repair
// may create them. unmatched holds the data files no set identifies, which
// par2 scans for data blocks.
func restoreNames(log *slog.Logger, dir string, dl []download, sets []*par2Set) (names, unmatched []string, err error) {
	var data []download
	var cands []par2.Candidate
	for _, d := range dl {
		if !par2.IsPar2(d.head) {
			data = append(data, d)
			cands = append(cands, par2.Candidate{Name: d.name, Head: d.head})
		}
	}
	real := map[int]string{}
	copies := map[int]bool{}
	listed := map[string]bool{}
	for _, s := range sets {
		for c, e := range par2.MatchNames(s.index, cands) {
			real[c] = pathsafe.Clean(s.index.Files[e].Name)
		}
		for _, e := range s.index.Files {
			listed[pathsafe.Clean(e.Name)] = true
		}
	}
	// A second pass by head and size finds copies of files that already have
	// their real name: the posted name beside a link from an earlier run, or
	// the damaged original that repair replaced.
	var rest []int
	var heads []par2.Candidate
	for c, cand := range cands {
		if _, ok := real[c]; !ok {
			rest = append(rest, c)
			heads = append(heads, par2.Candidate{Head: cand.Head})
		}
	}
	for _, s := range sets {
		for h, head := range heads {
			// One candidate per call, so a same-head file of another size
			// can't take the entry from the copy.
			for _, e := range par2.MatchNames(s.index, []par2.Candidate{head}) {
				if data[rest[h]].info.Size() == s.index.Files[e].Size {
					copies[rest[h]] = true
				}
			}
		}
	}

	seen := map[string]bool{}
	add := func(n string) {
		if !seen[n] {
			seen[n] = true
			names = append(names, n)
		}
	}
	for c, d := range data {
		r, ok := real[c]
		if !ok {
			continue
		}
		if r != d.name {
			err := link(filepath.Join(dir, d.name), filepath.Join(dir, r))
			if errors.Is(err, errNameTaken) {
				log.Warn("par2 real name taken, keeping the posted name", "file", d.name, "real", r)
				r = d.name
			} else if err != nil {
				return nil, nil, err
			} else {
				log.Info("restored name from par2", "file", d.name, "real", r)
			}
		}
		add(r)
	}
	for _, c := range rest {
		if !copies[c] {
			add(data[c].name)
			unmatched = append(unmatched, data[c].name)
		}
	}
	for n := range listed {
		add(n)
	}
	slices.Sort(names)
	return names, unmatched, nil
}

const (
	probes      = 16
	probeSize   = 4 << 10
	minCompared = 4
)

// damagedCopies returns the unmatched files that are damaged copies of a
// par2-listed file. Call it once par2 has verified or repaired the sets:
// damage in a copy's first 16 KiB hides it from MatchNames, and the
// real-named file repair rebuilt supersedes it.
func damagedCopies(log *slog.Logger, dir string, sets []*par2Set, unmatched []string) ([]string, error) {
	var copies []string
	for _, n := range unmatched {
		for _, s := range sets {
			real, err := copyOf(dir, n, s.index)
			if err != nil {
				return nil, err
			}
			if real != "" {
				log.Info("dropped damaged copy of a par2 file", "file", n, "real", real)
				copies = append(copies, n)
				break
			}
		}
	}
	return copies, nil
}

// copyOf returns the file listed in ix that the file name is a damaged copy
// of, or "" when there is none. A download writes each article at its offset
// into a full-size file, so a copy has the listed size exactly, and outside
// the damaged articles it holds the listed file's bytes at the same offsets.
// Damage zeroes or garbles whole articles, so only the copy's non-zero probe
// windows are compared, and at least 3/4 of them, and minCompared, must match.
func copyOf(dir, name string, ix par2.Index) (string, error) {
	f, err := os.Open(filepath.Join(dir, name))
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return "", err
	}
	for _, e := range ix.Files {
		real := pathsafe.Clean(e.Name)
		if real == name || e.Size != info.Size() {
			continue
		}
		same, err := sameAtProbes(f, filepath.Join(dir, real), e.Size)
		if err != nil {
			return "", err
		}
		if same {
			return real, nil
		}
	}
	return "", nil
}

func sameAtProbes(f *os.File, path string, size int64) (bool, error) {
	r, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer func() { _ = r.Close() }()
	a, b := make([]byte, probeSize), make([]byte, probeSize)
	compared, matched := 0, 0
	for i := range int64(probes) {
		off := size * i / probes
		w := a[:min(probeSize, size-off)]
		if _, err := f.ReadAt(w, off); err != nil {
			return false, err
		}
		if !slices.ContainsFunc(w, func(c byte) bool { return c != 0 }) {
			continue
		}
		compared++
		n, err := r.ReadAt(b[:len(w)], off)
		if err != nil && !errors.Is(err, io.EOF) {
			return false, err
		}
		if n == len(w) && bytes.Equal(b[:n], w) {
			matched++
		}
	}
	return compared >= minCompared && 4*matched >= 3*compared, nil
}

var (
	rarMagic    = []byte("Rar!\x1a\x07")
	sevenZMagic = []byte("7z\xbc\xaf\x27\x1c")
	// laterVolume matches archive volumes after the first, which the tools
	// read through the first volume.
	laterVolume = regexp.MustCompile(`(?i)\.(part0*([2-9]|[1-9]\d+)\.rar|r\d{2,3}|7z\.0*([2-9]|[1-9]\d+))$`)
)

func isArchive(head []byte) bool {
	return bytes.HasPrefix(head, rarMagic) || bytes.HasPrefix(head, sevenZMagic)
}

// isJunk reports a downloaded file that is never a final file: par2 files,
// NZBs, and the .1 backups par2 repair leaves.
func isJunk(name string, head []byte) bool {
	lower := strings.ToLower(name)
	return par2.IsPar2(head) || strings.HasSuffix(lower, ".par2") || strings.HasSuffix(lower, ".nzb") || strings.HasSuffix(lower, ".1")
}
