package par2

import (
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/srliao/snzbd/internal/core/nzb"
)

// UnknownBlocks marks a volume whose recovery block count is not known yet: its name
// does not carry one and its packets have not been read.
const UnknownBlocks = -1

// Set is one par2 recovery set in a job. File fields are indexes into the NZB's Files.
type Set struct {
	Name string
	// IndexFile is the set's smallest par2 file: the one to fetch first.
	IndexFile int
	Volumes   []Volume
	// Data maps an NZB file to its entry in Index.Files. The caller fills it from
	// MatchNames once the index is parsed.
	Data map[int]int
}

type Volume struct {
	File   int
	Blocks int
}

var par2Name = regexp.MustCompile(`(?i)^(.*?)(?:\.vol\d+\+(\d+))?\.par2$`)

// Sets groups the NZB's par2 files by name. magic lists files whose first article
// IsPar2 reported as par2 although their names do not say so; they form one extra
// set whose volume block counts are unknown.
func Sets(files []nzb.File, magic []int) []Set {
	var sets []Set
	byName := map[string]int{}
	named := map[int]bool{}
	for i, f := range files {
		m := par2Name.FindStringSubmatch(f.Name)
		if m == nil {
			continue
		}
		named[i] = true
		key := strings.ToLower(m[1])
		si, ok := byName[key]
		if !ok {
			si = len(sets)
			byName[key] = si
			sets = append(sets, Set{Name: m[1], IndexFile: -1})
		}
		if m[2] == "" {
			sets[si].IndexFile = i
			continue
		}
		blocks, err := strconv.Atoi(m[2])
		if err != nil {
			blocks = UnknownBlocks
		}
		sets[si].Volumes = append(sets[si].Volumes, Volume{File: i, Blocks: blocks})
	}
	for i := range sets {
		if sets[i].IndexFile < 0 {
			sets[i].IndexFile = smallest(files, sets[i].Volumes)
		}
	}

	var hidden []Volume
	for _, i := range magic {
		if !named[i] {
			hidden = append(hidden, Volume{File: i, Blocks: UnknownBlocks})
		}
	}
	if len(hidden) > 0 {
		idx := smallest(files, hidden)
		hidden = slices.DeleteFunc(hidden, func(v Volume) bool { return v.File == idx })
		sets = append(sets, Set{IndexFile: idx, Volumes: hidden})
	}
	return sets
}

func smallest(files []nzb.File, vols []Volume) int {
	best, bestSize := -1, int64(0)
	for _, v := range vols {
		if s := fileBytes(files[v.File]); best < 0 || s < bestSize {
			best, bestSize = v.File, s
		}
	}
	return best
}

func fileBytes(f nzb.File) int64 {
	var n int64
	for _, s := range f.Segments {
		n += s.Bytes
	}
	return n
}
