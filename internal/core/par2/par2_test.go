package par2

import (
	"bytes"
	"crypto/md5"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"testing"

	"github.com/srliao/snzbd/internal/core/nzb"
)

func read(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func parse(t *testing.T, b []byte) (Index, error) {
	t.Helper()
	return ParseIndex(bytes.NewReader(b), int64(len(b)))
}

func mustParse(t *testing.T, path string) Index {
	t.Helper()
	ix, err := parse(t, read(t, path))
	if err != nil {
		t.Fatal(err)
	}
	return ix
}

func entry(t *testing.T, ix Index, name string) Entry {
	t.Helper()
	for _, e := range ix.Files {
		if e.Name == name {
			return e
		}
	}
	t.Fatalf("no entry %q in %+v", name, ix.Files)
	return Entry{}
}

func TestParseIndexReal(t *testing.T) {
	ix := mustParse(t, "testdata/set1/show.s01e01.par2")
	if ix.SliceSize != 4096 || len(ix.Files) != 2 || ix.RecoveryBlocks != 0 || ix.DataBlocks() != 26 {
		t.Fatalf("index = slice %d, %d files, %d recovery, %d data blocks", ix.SliceSize, len(ix.Files), ix.RecoveryBlocks, ix.DataBlocks())
	}
	for _, name := range []string{"show.s01e01.mkv", "show.s01e01.nfo"} {
		data := read(t, filepath.Join("testdata/set1", name))
		e := entry(t, ix, name)
		if e.Size != int64(len(data)) || e.Hash != md5.Sum(data) || e.Hash16k != md5.Sum(data[:min(len(data), 16<<10)]) {
			t.Errorf("%s: entry does not describe the file", name)
		}
	}
	if e := entry(t, ix, "show.s01e01.mkv"); e.Blocks != 25 {
		t.Errorf("mkv blocks = %d, want 25", e.Blocks)
	}
}

var volName = regexp.MustCompile(`\.vol\d+\+(\d+)\.par2$`)

func TestParseIndexCountsRecoveryPackets(t *testing.T) {
	vols, _ := filepath.Glob("testdata/set*/*.vol*.par2")
	if len(vols) != 7 {
		t.Fatalf("found %d volumes, want 7", len(vols))
	}
	for _, v := range vols {
		want, _ := strconv.Atoi(volName.FindStringSubmatch(v)[1])
		ix := mustParse(t, v)
		if ix.RecoveryBlocks != want {
			t.Errorf("%s: %d recovery blocks, want %d", v, ix.RecoveryBlocks, want)
		}
		index := map[string]string{"set1": "show.s01e01.par2", "set2": "show.s01e02.par2"}[filepath.Base(filepath.Dir(v))]
		if ix.SetID != mustParse(t, filepath.Join(filepath.Dir(v), index)).SetID {
			t.Errorf("%s: set id differs from its index", v)
		}
	}
}

func TestParseIndexSurvivesDamage(t *testing.T) {
	b := read(t, "testdata/set1/show.s01e01.vol07+8.par2")
	// A missing article leaves zeros; wipe the middle of the volume.
	mid := len(b) / 2
	clear(b[mid : mid+100])
	ix, err := parse(t, b)
	if err != nil {
		t.Fatal(err)
	}
	if ix.RecoveryBlocks != 7 || len(ix.Files) != 2 {
		t.Errorf("damaged volume: %d recovery blocks, %d files; want 7, 2", ix.RecoveryBlocks, len(ix.Files))
	}
}

func TestParseIndexRejects(t *testing.T) {
	index := read(t, "testdata/set1/show.s01e01.par2")
	noMain := bytes.Clone(index)
	i := bytes.Index(noMain, []byte("PAR 2.0\x00Main"))
	noMain[i+20] ^= 0xff
	cases := map[string][]byte{
		"empty":     nil,
		"data file": read(t, "testdata/set1/show.s01e01.mkv"),
		"no main":   noMain,
		"truncated": index[:200],
	}
	for name, b := range cases {
		if _, err := parse(t, b); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: err = %v, want ErrInvalid", name, err)
		}
	}
}

func TestIsPar2ByMagic(t *testing.T) {
	ents, err := os.ReadDir("testdata/obfuscated")
	if err != nil {
		t.Fatal(err)
	}
	got := 0
	for _, e := range ents {
		b := read(t, filepath.Join("testdata/obfuscated", e.Name()))
		if IsPar2(b) {
			got++
		}
	}
	if got != 4 || len(ents) != 5 {
		t.Errorf("IsPar2 true for %d of %d files, want 4 of 5", got, len(ents))
	}
}

// segmented posts a file of size bytes as articles of seg bytes each.
func segmented(name string, size, seg int64) nzb.File {
	f := nzb.File{Name: name, Subject: fmt.Sprintf("%q yEnc", name)}
	for n, off := 1, int64(0); off < size; n, off = n+1, off+seg {
		f.Segments = append(f.Segments, nzb.Segment{Number: n, Bytes: min(seg, size-off), MessageID: fmt.Sprintf("%s.%d@x", name, n)})
	}
	return f
}

// post turns fixture directories into NZB files, one article per seg bytes.
func post(t *testing.T, seg int64, dirs ...string) []nzb.File {
	t.Helper()
	var files []nzb.File
	for _, d := range dirs {
		ents, err := os.ReadDir(d)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range ents {
			if e.Name() == "gen.sh" {
				continue
			}
			info, _ := e.Info()
			files = append(files, segmented(e.Name(), info.Size(), seg))
		}
	}
	return files
}

func fileIndex(t *testing.T, files []nzb.File, name string) int {
	t.Helper()
	i := slices.IndexFunc(files, func(f nzb.File) bool { return f.Name == name })
	if i < 0 {
		t.Fatalf("no file %q", name)
	}
	return i
}

func TestSets(t *testing.T) {
	files := post(t, 4096, "testdata/set1", "testdata/set2", "testdata/obfuscated")
	var magic []int
	for i, f := range files {
		if b, err := os.ReadFile(filepath.Join("testdata/obfuscated", f.Name)); err == nil && IsPar2(b) {
			magic = append(magic, i)
		}
	}
	sets := Sets(files, magic)
	if len(sets) != 3 {
		t.Fatalf("%d sets, want 3: %+v", len(sets), sets)
	}
	blocks := func(s Set) (out []int) {
		for _, v := range s.Volumes {
			out = append(out, v.Blocks)
		}
		slices.Sort(out)
		return out
	}
	if s := sets[0]; s.Name != "show.s01e01" || files[s.IndexFile].Name != "show.s01e01.par2" || !slices.Equal(blocks(s), []int{1, 2, 4, 8}) {
		t.Errorf("set 0 = %+v", s)
	}
	if s := sets[1]; s.Name != "show.s01e02" || !slices.Equal(blocks(s), []int{1, 2, 2}) {
		t.Errorf("set 1 = %+v", s)
	}
	u := UnknownBlocks
	if s := sets[2]; files[s.IndexFile].Name != "5d41402abc4b2a76" || !slices.Equal(blocks(s), []int{u, u, u}) {
		t.Errorf("obfuscated set = %+v (index %s)", s, files[s.IndexFile].Name)
	}
}

func TestSetsWithoutIndexUsesSmallestVolume(t *testing.T) {
	files := []nzb.File{segmented("a.vol03+04.par2", 400, 100), segmented("a.vol00+01.par2", 100, 100), segmented("A.vol01+02.PAR2", 200, 100)}
	sets := Sets(files, nil)
	if len(sets) != 1 || sets[0].IndexFile != 1 || len(sets[0].Volumes) != 3 {
		t.Errorf("sets = %+v", sets)
	}
}

// set1 posts the first fixture set with one 4096-byte article per par2 block, so a lost
// data article is exactly one lost block.
func set1(t *testing.T) ([]nzb.File, Set, Index) {
	t.Helper()
	files := post(t, 4096, "testdata/set1")
	sets := Sets(files, nil)
	if len(sets) != 1 {
		t.Fatalf("sets = %+v", sets)
	}
	ix := mustParse(t, "testdata/set1/show.s01e01.par2")
	s := sets[0]
	cs := make([]Candidate, len(files))
	for i, f := range files {
		cs[i] = Candidate{Name: f.Name}
	}
	s.Data = MatchNames(ix, cs)
	return files, s, ix
}

func lose(n int) []int {
	out := make([]int, n)
	for i := range out {
		out[i] = i
	}
	return out
}

func TestAssessBoundary(t *testing.T) {
	files, s, ix := set1(t)
	mkv := fileIndex(t, files, "show.s01e01.mkv")
	nfo := fileIndex(t, files, "show.s01e01.nfo")
	vol8 := fileIndex(t, files, "show.s01e01.vol07+8.par2")
	cases := []struct {
		name string
		lost map[int][]int
		want Budget
	}{
		{"clean", nil, Budget{Needed: 0, Available: 15}},
		{"one below", map[int][]int{mkv: lose(14)}, Budget{Needed: 14, Available: 15}},
		{"equal", map[int][]int{mkv: lose(15)}, Budget{Needed: 15, Available: 15}},
		{"one above", map[int][]int{mkv: lose(16)}, Budget{Needed: 16, Available: 15}},
		{"short file", map[int][]int{mkv: lose(14), nfo: {0}}, Budget{Needed: 15, Available: 15}},
		{"lost recovery", map[int][]int{mkv: lose(14), vol8: lose(len(files[vol8].Segments))}, Budget{Needed: 14, Available: 7}},
	}
	for _, c := range cases {
		got := Assess(s, ix, files, c.lost)
		if got != c.want || got.Repairable() != (c.want.Needed <= c.want.Available) {
			t.Errorf("%s: %+v (repairable %v), want %+v", c.name, got, got.Repairable(), c.want)
		}
	}
}

func TestAssessCountsUnmatchedEntriesAsMissing(t *testing.T) {
	files, s, ix := set1(t)
	delete(s.Data, fileIndex(t, files, "show.s01e01.mkv"))
	if b := Assess(s, ix, files, nil); b.Needed != 25 || b.Repairable() {
		t.Errorf("budget = %+v", b)
	}
}

func TestAssessUnknownVolumesKeepItRepairable(t *testing.T) {
	files, s, ix := set1(t)
	s.Volumes = append(s.Volumes, Volume{File: 0, Blocks: UnknownBlocks})
	b := Assess(s, ix, files, map[int][]int{fileIndex(t, files, "show.s01e01.mkv"): lose(20)})
	if b.Unknown != 1 || !b.Repairable() {
		t.Errorf("budget = %+v", b)
	}
}

func TestAssessSplitsArticlesAcrossBlocks(t *testing.T) {
	files, s, ix := set1(t)
	mkv := fileIndex(t, files, "show.s01e01.mkv")
	files[mkv] = segmented("show.s01e01.mkv", 100000, 6000)
	// Article 1 covers bytes 6000-11999: blocks 1 and 2.
	if b := Assess(s, ix, files, map[int][]int{mkv: {1}}); b.Needed != 2 {
		t.Errorf("needed = %d, want 2", b.Needed)
	}
	// Articles 0 and 1 cover bytes 0-11999: blocks 0, 1 and 2.
	if b := Assess(s, ix, files, map[int][]int{mkv: {0, 1}}); b.Needed != 3 {
		t.Errorf("needed = %d, want 3", b.Needed)
	}
}

func TestAssessCountsABlockOnceForSeparateRuns(t *testing.T) {
	files, s, ix := set1(t)
	mkv := fileIndex(t, files, "show.s01e01.mkv")
	files[mkv] = segmented("show.s01e01.mkv", 100000, 1000)
	// Articles 0 and 2 both sit in block 0.
	if b := Assess(s, ix, files, map[int][]int{mkv: {2, 0}}); b.Needed != 1 {
		t.Errorf("needed = %d, want 1", b.Needed)
	}
}

// Losing one article of a volume must never cost more recovery blocks in the estimate
// than par2 itself finds missing in the damaged file.
func TestAssessVolumeLossNeverOverstates(t *testing.T) {
	const art = 6000
	files, s, ix := set1(t)
	for _, v := range s.Volumes {
		path := filepath.Join("testdata/set1", files[v.File].Name)
		orig := read(t, path)
		posted := slices.Clone(files)
		posted[v.File] = segmented(files[v.File].Name, int64(len(orig)), art)
		for k := range posted[v.File].Segments {
			b := bytes.Clone(orig)
			clear(b[k*art : min((k+1)*art, len(b))])
			damaged, err := parse(t, b)
			if err != nil && !errors.Is(err, ErrInvalid) {
				t.Fatalf("%s article %d: %v", path, k, err)
			}
			estimate := Assess(s, ix, posted, map[int][]int{v.File: {k}})
			if real := 15 - v.Blocks + damaged.RecoveryBlocks; estimate.Available < real {
				t.Errorf("%s article %d: estimate %d available, par2 packets show %d", path, k, estimate.Available, real)
			}
		}
	}
}

func TestVolumesNeeded(t *testing.T) {
	files, s, _ := set1(t)
	name := func(n int) int {
		return fileIndex(t, files, fmt.Sprintf("show.s01e01.%s.par2", map[int]string{1: "vol00+1", 2: "vol01+2", 4: "vol03+4", 8: "vol07+8"}[n]))
	}
	cases := []struct {
		need int
		want []int
	}{
		{0, nil},
		{1, []int{1}},
		{3, []int{4}},
		{5, []int{8}},
		{9, []int{8, 1}},
		{11, []int{8, 4}},
		{14, []int{8, 4, 2}},
		{15, []int{8, 4, 2, 1}},
		{16, []int{8, 4, 2, 1}},
	}
	for _, c := range cases {
		var want []int
		for _, n := range c.want {
			want = append(want, name(n))
		}
		if got := VolumesNeeded(s, c.need); !slices.Equal(got, want) {
			t.Errorf("need %d: %v, want %v", c.need, got, want)
		}
	}
	s.Volumes = append(s.Volumes, Volume{File: 99, Blocks: UnknownBlocks})
	if got := VolumesNeeded(s, 16); len(got) != 5 || got[4] != 99 {
		t.Errorf("short of known blocks: %v, want every volume", got)
	}
	if got := VolumesNeeded(s, 3); !slices.Equal(got, []int{name(4)}) {
		t.Errorf("unknown volume picked while known ones cover: %v", got)
	}
}

func TestMatchNamesByHeadForObfuscatedFiles(t *testing.T) {
	ix := mustParse(t, "testdata/obfuscated/5d41402abc4b2a76")
	ents, _ := os.ReadDir("testdata/obfuscated")
	var cs []Candidate
	for _, e := range ents {
		b := read(t, filepath.Join("testdata/obfuscated", e.Name()))
		cs = append(cs, Candidate{Name: e.Name(), Head: b[:min(len(b), 16<<10)]})
	}
	got := MatchNames(ix, cs)
	if len(got) != 1 {
		t.Fatalf("matches = %v, want only the data file", got)
	}
	for c, e := range got {
		if cs[c].Name != "7d793037a0760186" || ix.Files[e].Name != "show.s01e02.mkv" {
			t.Errorf("%s matched %s", cs[c].Name, ix.Files[e].Name)
		}
	}
	// Without its head the obfuscated file cannot be identified.
	cs = []Candidate{{Name: "7d793037a0760186"}}
	if got := MatchNames(ix, cs); len(got) != 0 {
		t.Errorf("matched without a head: %v", got)
	}
}

func TestMatchNamesLeavesAmbiguousHeads(t *testing.T) {
	head := bytes.Repeat([]byte{0}, 16<<10)
	h := md5.Sum(head)
	ix := Index{Files: []Entry{{Name: "a", Size: 1 << 20, Hash16k: h}, {Name: "b", Size: 1 << 20, Hash16k: h}}}
	if got := MatchNames(ix, []Candidate{{Name: "x", Head: head}}); len(got) != 0 {
		t.Errorf("ambiguous head matched: %v", got)
	}
	if got := MatchNames(ix, []Candidate{{Name: "b", Head: head}, {Name: "x", Head: head}}); len(got) != 2 || got[0] != 1 || got[1] != 0 {
		t.Errorf("name first, then the one free entry: %v", got)
	}
}
