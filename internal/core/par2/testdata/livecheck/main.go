// Command livecheck damages copies of the par2 fixtures by zeroing whole articles, then
// checks that par2.Assess gives the same verdict as `par2 verify` on the same files.
// It assesses twice, as engine/sched does: first from the lost articles alone, then
// with each volume's recovery blocks counted from its packets once it is on disk. The
// second must match par2; the first may only err toward repairable.
//
//	go run ./internal/core/par2/testdata/livecheck -par2 /path/to/par2
package main

import (
	"bytes"
	"errors"
	"flag"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/srliao/snzbd/internal/core/nzb"
	"github.com/srliao/snzbd/internal/core/par2"
)

const article = 6000

type scenario struct {
	name string
	dir  string
	// obfuscated finds par2 files by magic and counts volume blocks from their packets.
	obfuscated bool
	lose       map[string][]int
}

func span(from, to int) []int {
	var out []int
	for i := from; i <= to; i++ {
		out = append(out, i)
	}
	return out
}

var scenarios = []scenario{
	{name: "clean", dir: "set1"},
	{name: "one block short of the budget", dir: "set1", lose: map[string][]int{"show.s01e01.mkv": span(0, 8)}},
	{name: "exactly the budget", dir: "set1", lose: map[string][]int{"show.s01e01.mkv": span(0, 9)}},
	{name: "one block over the budget", dir: "set1", lose: map[string][]int{"show.s01e01.mkv": span(0, 9), "show.s01e01.nfo": {0}}},
	{name: "damaged volume, under", dir: "set1", lose: map[string][]int{"show.s01e01.mkv": {2, 3, 4}, "show.s01e01.vol07+8.par2": {3}}},
	{name: "damaged volume, over", dir: "set1", lose: map[string][]int{"show.s01e01.mkv": span(0, 8), "show.s01e01.vol07+8.par2": {3}}},
	{name: "obfuscated, exactly the budget", dir: "obfuscated", obfuscated: true, lose: map[string][]int{"7d793037a0760186": span(3, 5)}},
	{name: "obfuscated, over", dir: "obfuscated", obfuscated: true, lose: map[string][]int{"7d793037a0760186": span(4, 6)}},
	{name: "obfuscated, head lost", dir: "obfuscated", obfuscated: true, lose: map[string][]int{"7d793037a0760186": {0}}},
}

func main() {
	bin := flag.String("par2", "par2", "par2cmdline-turbo binary")
	fixtures := flag.String("fixtures", "internal/core/par2/testdata", "fixture directory")
	flag.Parse()
	failed := false
	for _, sc := range scenarios {
		r, err := run(sc, *bin, *fixtures)
		if err != nil {
			fmt.Fprintf(os.Stderr, "%s: %v\n", sc.name, err)
			os.Exit(2)
		}
		mark := "ok"
		if r.exact.Repairable() != r.par2 || (!r.estimate.Repairable() && r.par2) {
			mark, failed = "MISMATCH", true
		}
		fmt.Printf("%-31s par2=%-5v exact=%-5v (needed %2d, available %2d, unknown %d)  estimate=%-5v (available %2d)  %-8s par2 says: %s\n",
			sc.name, r.par2, r.exact.Repairable(), r.exact.Needed, r.exact.Available, r.exact.Unknown, r.estimate.Repairable(), r.estimate.Available, mark, r.detail)
	}
	if failed {
		os.Exit(1)
	}
}

type result struct {
	estimate, exact par2.Budget
	par2            bool
	detail          string
}

func run(sc scenario, bin, fixtures string) (result, error) {
	tmp, err := os.MkdirTemp("", "livecheck-")
	if err != nil {
		return result{}, err
	}
	defer os.RemoveAll(tmp)

	ents, err := os.ReadDir(filepath.Join(fixtures, sc.dir))
	if err != nil {
		return result{}, err
	}
	var files []nzb.File
	lost := map[int][]int{}
	for _, e := range ents {
		b, err := os.ReadFile(filepath.Join(fixtures, sc.dir, e.Name()))
		if err != nil {
			return result{}, err
		}
		f := nzb.File{Name: e.Name()}
		for n, off := 1, 0; off < len(b); n, off = n+1, off+article {
			f.Segments = append(f.Segments, nzb.Segment{Number: n, Bytes: int64(min(article, len(b)-off)), MessageID: fmt.Sprintf("%s.%d@x", e.Name(), n)})
		}
		for _, k := range sc.lose[e.Name()] {
			clear(b[k*article : min((k+1)*article, len(b))])
		}
		if ks := sc.lose[e.Name()]; ks != nil {
			lost[len(files)] = ks
		}
		if err := os.WriteFile(filepath.Join(tmp, e.Name()), b, 0o644); err != nil {
			return result{}, err
		}
		files = append(files, f)
	}

	var r result
	var index string
	r.estimate, r.exact, index, err = assess(sc, tmp, files, lost)
	if err != nil {
		return result{}, err
	}
	args := []string{"verify", filepath.Join(tmp, index)}
	if sc.obfuscated {
		// par2 accepts only a main file named *.par2 and loads volumes only by its base
		// name, so every par2 file gets an alias; the data files go on the command line.
		args = []string{"verify", filepath.Join(tmp, "alias.par2")}
		for _, f := range files {
			b, err := os.ReadFile(filepath.Join(tmp, f.Name))
			if err != nil {
				return result{}, err
			}
			alias := "alias." + f.Name + ".par2"
			switch {
			case f.Name == index:
				alias = "alias.par2"
			case !par2.IsPar2(b):
				args = append(args, filepath.Join(tmp, f.Name))
				continue
			}
			if err := os.Link(filepath.Join(tmp, f.Name), filepath.Join(tmp, alias)); err != nil {
				return result{}, err
			}
		}
	}
	out, err := exec.Command(bin, args...).CombinedOutput()
	var exit *exec.ExitError
	switch {
	case err == nil, errors.As(err, &exit) && exit.ExitCode() == 1:
		r.par2 = true
	case errors.As(err, &exit) && exit.ExitCode() == 2:
		r.par2 = false
	default:
		return result{}, fmt.Errorf("par2 verify: %v\n%s", err, out)
	}
	r.detail = summary(out)
	return r, nil
}

func assess(sc scenario, dir string, files []nzb.File, lost map[int][]int) (estimate, exact par2.Budget, index string, err error) {
	var magic []int
	heads := make([]par2.Candidate, len(files))
	for i, f := range files {
		b, err := os.ReadFile(filepath.Join(dir, f.Name))
		if err != nil {
			return estimate, exact, "", err
		}
		heads[i] = par2.Candidate{Name: f.Name, Head: b[:min(len(b), 16<<10)]}
		if sc.obfuscated && par2.IsPar2(b) {
			magic = append(magic, i)
		}
	}
	sets := par2.Sets(files, magic)
	if len(sets) != 1 {
		return estimate, exact, "", fmt.Errorf("%d sets, want 1", len(sets))
	}
	s := sets[0]
	index = files[s.IndexFile].Name
	ix, err := parseFile(filepath.Join(dir, index))
	if err != nil {
		return estimate, exact, "", err
	}
	par2Files := map[int]bool{s.IndexFile: true}
	for _, v := range s.Volumes {
		par2Files[v.File] = true
	}
	s.Data = par2.MatchNames(ix, heads)
	maps.DeleteFunc(s.Data, func(f, _ int) bool { return par2Files[f] })
	if len(s.Data) < len(ix.Files) && len(s.Data)+len(par2Files) < len(files) {
		// A data file stays unidentified, so the set is unknown and fail fast stays off.
		unknown := par2.Budget{Unknown: 1}
		return unknown, unknown, index, nil
	}
	estimate = par2.Assess(s, ix, files, lost)

	onDisk := maps.Clone(lost)
	for i, v := range s.Volumes {
		vix, err := parseFile(filepath.Join(dir, files[v.File].Name))
		if errors.Is(err, par2.ErrInvalid) {
			vix, err = par2.Index{}, nil
		}
		if err != nil {
			return estimate, exact, "", err
		}
		s.Volumes[i].Blocks = vix.RecoveryBlocks
		delete(onDisk, v.File)
	}
	return estimate, par2.Assess(s, ix, files, onDisk), index, nil
}

func parseFile(path string) (par2.Index, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return par2.Index{}, err
	}
	return par2.ParseIndex(bytes.NewReader(b), int64(len(b)))
}

func summary(out []byte) string {
	var keep []string
	for _, l := range strings.Split(string(out), "\n") {
		l = strings.TrimSpace(l)
		if strings.Contains(l, "Loading") {
			continue
		}
		if strings.Contains(l, "recovery block") || strings.Contains(l, "Repair") || strings.Contains(l, "All files are correct") {
			keep = append(keep, l)
		}
	}
	return strings.Join(keep, "; ")
}
