// Package postproc runs one job's post-processing: skip or verify, repair,
// check and unpack archives into staging, restore real names, and list the
// final files. It never moves or deletes a downloaded file.
package postproc

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"

	"github.com/srliao/snzbd/internal/core/job"
	"github.com/srliao/snzbd/internal/core/pathsafe"
	"github.com/srliao/snzbd/internal/metrics"
)

// Tools runs the par2 and archive CLIs. *tools.Runner satisfies it. A known
// failure is a *job.ReasonError.
type Tools interface {
	Verify(ctx context.Context, par2 string, extra ...string) (damaged bool, run job.ToolRun, err error)
	Repair(ctx context.Context, par2 string, extra ...string) (job.ToolRun, error)
	Unpack(ctx context.Context, archive, dest string, check func(entry string) error) (job.ToolRun, error)
}

type Input struct {
	Log *slog.Logger
	// Dir is the job's incomplete/<job> folder.
	Dir string
	// Stage is the job's staging/<job> folder, where unpacked files go.
	Stage string
	// Damaged is the tally's verdict: an article was missing or failed its CRC.
	Damaged bool
	// ForceVerify runs par2 verify on a clean tally, as after an interrupted
	// post-processing whose repair may have changed files.
	ForceVerify bool
	// Enter is called before the job moves to job.Repairing or job.Extracting.
	// An error stops the run and becomes Outcome.Err.
	Enter func(job.State) error
}

// File is one final file. Name is its path relative to Stage. When From is
// set, the file is still the downloaded file From in Dir, and the caller
// adopts it into Stage as Name.
type File struct {
	Name string
	From string
}

type Outcome struct {
	Files []File
	Runs  []job.ToolRun
	// Err is a *job.ReasonError when the job failed, or another error, such
	// as a storage error or a cancelled ctx, when it did not finish.
	Err error
}

type Processor struct {
	tools   Tools
	metrics *metrics.Set
}

func New(t Tools, m *metrics.Set) *Processor {
	return &Processor{tools: t, metrics: m}
}

var (
	toolLabels  = map[string]metrics.Tool{"par2": metrics.ToolPar2, "unrar": metrics.ToolUnrar, "7zz": metrics.Tool7zz}
	stageLabels = map[job.State]metrics.Stage{job.Repairing: metrics.StageRepairing, job.Extracting: metrics.StageExtracting}
)

func (p *Processor) Run(ctx context.Context, in Input) Outcome {
	defer p.metrics.PostprocSlot(metrics.StageIdle)
	p.metrics.PostprocSlot(metrics.StageVerifying)
	var out Outcome
	out.Files, out.Err = p.run(ctx, in, &out.Runs)
	return out
}

func (p *Processor) run(ctx context.Context, in Input, runs *[]job.ToolRun) ([]File, error) {
	record := func(run job.ToolRun) {
		*runs = append(*runs, run)
		if t, ok := toolLabels[run.Tool]; ok {
			p.metrics.ToolRun(t, run.ExitCode, run.Duration)
		}
	}

	dl, err := scan(in.Dir)
	if err != nil {
		return nil, err
	}
	sets, err := par2Sets(in.Dir, dl)
	if err != nil {
		return nil, err
	}
	names, unmatched, err := restoreNames(in.Log, in.Dir, dl, sets)
	if err != nil {
		return nil, err
	}

	if in.Damaged || in.ForceVerify {
		var extra []string
		for _, n := range unmatched {
			extra = append(extra, filepath.Join(in.Dir, n))
		}
		repairing := false
		for _, s := range sets {
			index, err := s.link(in.Dir)
			if err != nil {
				return nil, err
			}
			damaged, run, err := p.tools.Verify(ctx, index, extra...)
			record(run)
			if err != nil {
				return nil, err
			}
			if !damaged {
				continue
			}
			if !repairing {
				if err := p.enter(in, job.Repairing); err != nil {
					return nil, err
				}
				repairing = true
			}
			run, err = p.tools.Repair(ctx, index, extra...)
			record(run)
			if err != nil {
				return nil, err
			}
		}
		copies, err := damagedCopies(in.Log, in.Dir, sets, unmatched)
		if err != nil {
			return nil, err
		}
		names = slices.DeleteFunc(names, func(n string) bool { return slices.Contains(copies, n) })
	} else {
		in.Log.InfoContext(ctx, "par2 skipped: tally clean")
	}

	if err := p.enter(in, job.Extracting); err != nil {
		return nil, err
	}
	var archives, adopt []string
	for _, n := range names {
		d, err := readFile(in.Dir, n)
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			return nil, err
		}
		switch {
		case isJunk(n, d.head):
		case laterVolume.MatchString(n):
		case isArchive(d.head):
			archives = append(archives, n)
		default:
			adopt = append(adopt, n)
		}
	}
	check := func(entry string) error {
		if !pathsafe.Within(in.Stage, entry) {
			return fmt.Errorf("archive entry %q leaves the staging folder", entry)
		}
		return nil
	}
	for _, a := range archives {
		run, err := p.tools.Unpack(ctx, filepath.Join(in.Dir, a), in.Stage, check)
		record(run)
		if err != nil {
			return nil, err
		}
	}
	return finalFiles(in.Stage, adopt)
}

func (p *Processor) enter(in Input, s job.State) error {
	if err := in.Enter(s); err != nil {
		return err
	}
	p.metrics.PostprocSlot(stageLabels[s])
	return nil
}

// finalFiles lists what unpack wrote to stage, then gives each downloaded
// file in adopt a name that no staged entry uses.
func finalFiles(stage string, adopt []string) ([]File, error) {
	var files []File
	taken := map[string]bool{}
	err := filepath.WalkDir(stage, func(path string, d fs.DirEntry, err error) error {
		if err != nil || path == stage {
			return err
		}
		rel, err := filepath.Rel(stage, path)
		if err != nil {
			return err
		}
		taken[strings.SplitN(rel, string(filepath.Separator), 2)[0]] = true
		if d.Type().IsRegular() {
			files = append(files, File{Name: rel})
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	for _, n := range adopt {
		name := pathsafe.Unique(n, func(s string) bool { return taken[s] })
		taken[name] = true
		files = append(files, File{Name: name, From: n})
	}
	slices.SortFunc(files, func(a, b File) int { return strings.Compare(a.Name, b.Name) })
	return files, nil
}
