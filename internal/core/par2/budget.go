package par2

import (
	"math/bits"
	"slices"

	"github.com/srliao/snzbd/internal/core/nzb"
)

// Budget compares the data blocks a set needs back with the recovery blocks it has.
type Budget struct {
	Needed    int
	Available int
	// Unknown counts volumes whose recovery blocks are not known, so Available is a floor.
	Unknown int
}

// Repairable is false only when the known numbers prove the damage too large.
func (b Budget) Repairable() bool { return b.Unknown > 0 || b.Needed <= b.Available }

// Assess counts the set's damage. lost maps an NZB file to the indexes, in its
// Segments, of the articles that could not be fetched. Index entries that no NZB file
// maps to in s.Data count as wholly missing, so call Assess only once s.Data is filled.
//
// A missing article has no yEnc header to give its offset, so its byte range is
// estimated from segment sizes. A data block counts as needed when a lost range touches
// it. A recovery block counts as lost only when a lost range covers its whole share of
// the volume, so the estimate errs toward repairable: failing a release that par2 could
// repair costs the user the release, while failing late costs only time. Once a volume
// is on disk, ParseIndex counts what survived exactly; put that in Volume.Blocks and
// drop the volume from lost.
func Assess(s Set, ix Index, files []nzb.File, lost map[int][]int) Budget {
	var b Budget
	present := make([]bool, len(ix.Files))
	for f, e := range s.Data {
		present[e] = true
		next := int64(0)
		for _, r := range lostRanges(files[f], lost[f], ix.Files[e].Size) {
			end := (r.to + ix.SliceSize - 1) / ix.SliceSize
			b.Needed += int(max(0, end-max(next, r.from/ix.SliceSize)))
			next = max(next, end)
		}
	}
	for e, ok := range present {
		if !ok {
			b.Needed += ix.Files[e].Blocks
		}
	}
	for _, v := range s.Volumes {
		if v.Blocks == UnknownBlocks {
			b.Unknown++
			continue
		}
		b.Available += v.Blocks
		for _, r := range lostRanges(files[v.File], lost[v.File], int64(v.Blocks)) {
			// Here size is v.Blocks, so the range is already in blocks; take the whole ones.
			b.Available -= int(max(0, r.toFloor-r.fromCeil))
		}
	}
	return b
}

type span struct{ from, to, fromCeil, toFloor int64 }

// lostRanges merges runs of adjacent lost segments and maps each run onto [0, size) in
// proportion to segment bytes. from and to round outward, fromCeil and toFloor inward.
func lostRanges(f nzb.File, lost []int, size int64) []span {
	if len(lost) == 0 || size == 0 {
		return nil
	}
	starts := make([]uint64, len(f.Segments)+1)
	for i, s := range f.Segments {
		starts[i+1] = starts[i] + uint64(s.Bytes)
	}
	total := starts[len(f.Segments)]
	if total == 0 {
		return []span{{0, size, 0, size}}
	}
	scale := func(x uint64) (floor, ceil int64) {
		hi, lo := bits.Mul64(uint64(size), x)
		q, r := bits.Div64(hi, lo, total)
		if r > 0 {
			return int64(q), int64(q) + 1
		}
		return int64(q), int64(q)
	}
	ks := slices.Clone(lost)
	slices.Sort(ks)
	ks = slices.Compact(ks)
	var out []span
	for i := 0; i < len(ks); {
		j := i
		for j+1 < len(ks) && ks[j+1] == ks[j]+1 {
			j++
		}
		fromFloor, fromCeil := scale(starts[ks[i]])
		toFloor, toCeil := scale(starts[ks[j]+1])
		out = append(out, span{fromFloor, toCeil, fromCeil, toFloor})
		i = j + 1
	}
	return out
}

// VolumesNeeded picks the fewest volumes of s whose known blocks cover need, taking
// the largest first and, for the last pick, the smallest volume that still covers the
// rest. When the known volumes fall short it adds every volume of unknown size.
// It returns NZB file indexes.
func VolumesNeeded(s Set, need int) []int {
	if need <= 0 {
		return nil
	}
	var known, unknown []Volume
	for _, v := range s.Volumes {
		switch {
		case v.Blocks == UnknownBlocks:
			unknown = append(unknown, v)
		case v.Blocks > 0:
			known = append(known, v)
		}
	}
	slices.SortStableFunc(known, func(a, b Volume) int { return b.Blocks - a.Blocks })
	var picked []int
	for need > 0 && len(known) > 0 {
		i := 0
		for j := len(known) - 1; j >= 0; j-- {
			if known[j].Blocks >= need {
				i = j
				break
			}
		}
		picked = append(picked, known[i].File)
		need -= known[i].Blocks
		known = slices.Delete(known, i, i+1)
	}
	if need > 0 {
		for _, v := range unknown {
			picked = append(picked, v.File)
		}
	}
	return picked
}
