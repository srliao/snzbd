package janitor

import (
	"slices"

	"github.com/srliao/snzbd/internal/core/job"
)

// Reconcile returns the startup actions for the states a crash or a SIGTERM
// leaves behind (design section 7), and the removal of every item in
// incomplete/ and staging/ that no job owns. It returns nothing when
// complete/ is not readable.
func Reconcile(f Facts, jobs []job.Job) []Action {
	if !f.CompleteReadable {
		return nil
	}
	var out []Action
	owned := map[string]bool{}
	for _, j := range jobs {
		owned[string(j.ID)] = true
		out = append(out, crashed(f, j)...)
		out = append(out, leftover(f, j)...)
	}
	for _, name := range f.Incomplete {
		if !owned[name] {
			out = append(out, Action{Kind: RemoveUnknownIncomplete, Entry: name})
		}
	}
	for _, name := range f.Staging {
		if !owned[name] {
			out = append(out, Action{Kind: RemoveUnknownStaging, Entry: name})
		}
	}
	return out
}

func crashed(f Facts, j job.Job) []Action {
	switch j.State {
	case job.Downloading:
		return []Action{jobAction(j, Requeue)}
	case job.Verifying, job.Repairing, job.Extracting:
		return []Action{jobAction(j, RestartPostProc)}
	case job.Moving:
		switch f.Outputs[j.ID] {
		case OutputPresent, OutputEmpty:
			return []Action{jobAction(j, FinishMove)}
		case OutputMissing:
			if slices.Contains(f.Staging, string(j.ID)) {
				return []Action{jobAction(j, RedoPublish)}
			}
			return []Action{jobAction(j, FailPublish)}
		}
	case job.Deleted:
		if j.PurgePending {
			return []Action{jobAction(j, FinishPurge)}
		}
	}
	return nil
}
