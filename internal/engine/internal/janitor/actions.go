package janitor

import (
	"fmt"
	"slices"

	"github.com/srliao/snzbd/internal/core/job"
)

// Kind is one cleanup step. engine applies it only while the job is still
// in the action's ExpectedState.
type Kind int

const (
	// Requeue moves a downloading job back to queued; its bitmap is kept.
	Requeue Kind = iota + 1
	// RestartPostProc clears staging/<job> and moves the job back to
	// downloaded, with a forced verify on the next run.
	RestartPostProc
	// FinishMove moves a moving job whose output folder exists to completed.
	FinishMove
	// RedoPublish publishes staging/<job> again.
	RedoPublish
	// FailPublish fails a moving job with neither output nor staging folder.
	FailPublish
	// FinishPurge finishes the removal of a deleted job with purge pending.
	FinishPurge
	// RemoveWork deletes incomplete/<job> and staging/<job> of a final job.
	RemoveWork
	// DropHistory deletes the row of a completed job whose output folder is
	// gone or empty, along with the empty folder.
	DropHistory
	// FlagStale marks an *arr job that has sat in complete/ past N days.
	FlagStale
	// DeleteStale deletes such a job with its files, when the opt-in is on.
	DeleteStale
	// ExpireReport deletes the hidden row and report of a deleted job.
	ExpireReport
	// RemoveUnknownIncomplete deletes Entry from incomplete/.
	RemoveUnknownIncomplete
	// RemoveUnknownStaging deletes Entry from staging/.
	RemoveUnknownStaging
	// ReportUnknownComplete logs Entry from complete/ and shows it in
	// diagnostics. Nothing in complete/ that no job owns is ever deleted.
	ReportUnknownComplete
)

var kindNames = [...]string{
	Requeue:                 "requeue",
	RestartPostProc:         "restart_postproc",
	FinishMove:              "finish_move",
	RedoPublish:             "redo_publish",
	FailPublish:             "fail_publish",
	FinishPurge:             "finish_purge",
	RemoveWork:              "remove_work",
	DropHistory:             "drop_history",
	FlagStale:               "flag_stale",
	DeleteStale:             "delete_stale",
	ExpireReport:            "expire_report",
	RemoveUnknownIncomplete: "remove_unknown_incomplete",
	RemoveUnknownStaging:    "remove_unknown_staging",
	ReportUnknownComplete:   "report_unknown_complete",
}

func (k Kind) String() string {
	if k > 0 && int(k) < len(kindNames) {
		return kindNames[k]
	}
	return fmt.Sprintf("kind(%d)", int(k))
}

// Action is one step for engine to apply. Job and ExpectedState are set for
// job actions; Entry is set for the unknown-item kinds, which name no job.
type Action struct {
	Job           job.ID
	ExpectedState job.State
	Kind          Kind
	Entry         string
}

func jobAction(j job.Job, k Kind) Action {
	return Action{Job: j.ID, ExpectedState: j.State, Kind: k}
}

// leftover is the RemoveWork rule, shared by Reconcile and Sweep. A job with
// purge pending is excluded: its delete is still running or is
// FinishPurge's to finish.
func leftover(f Facts, j job.Job) []Action {
	switch j.State {
	case job.Completed, job.Failed, job.Deleted:
	default:
		return nil
	}
	if j.PurgePending {
		return nil
	}
	id := string(j.ID)
	if slices.Contains(f.Incomplete, id) || slices.Contains(f.Staging, id) {
		return []Action{jobAction(j, RemoveWork)}
	}
	return nil
}
