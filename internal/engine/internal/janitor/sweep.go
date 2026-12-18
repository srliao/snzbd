package janitor

import (
	"time"

	"github.com/srliao/snzbd/internal/core/job"
	"github.com/srliao/snzbd/internal/core/settings"
)

// ReportTTL is how long a deleted job's row and report are kept.
const ReportTTL = 14 * 24 * time.Hour

// Sweep returns the housekeeping actions of the complete/ poll: history rows
// of completed jobs whose output is gone or empty, the N-day *arr rule,
// report expiry, leftover work folders of final jobs, and a report of each
// complete/ entry no job owns. It returns nothing when complete/ is not
// readable, so a dropped mount cannot wipe history.
func Sweep(f Facts, jobs []job.Job, now time.Time, cfg settings.Cleanup) []Action {
	if !f.CompleteReadable {
		return nil
	}
	var out []Action
	owned := map[string]bool{}
	for _, j := range jobs {
		if j.State != job.Deleted && j.OutputPath != "" {
			owned[j.OutputPath] = true
		}
		out = append(out, leftover(f, j)...)
		out = append(out, polled(f, j, now, cfg)...)
	}
	for _, entry := range f.Complete {
		if !owned[entry] {
			out = append(out, Action{Kind: ReportUnknownComplete, Entry: entry})
		}
	}
	return out
}

func polled(f Facts, j job.Job, now time.Time, cfg settings.Cleanup) []Action {
	switch {
	case j.State == job.Completed:
		switch f.Outputs[j.ID] {
		case OutputMissing, OutputEmpty:
			return []Action{jobAction(j, DropHistory)}
		case OutputPresent:
			stale := now.After(j.Finished.Add(time.Duration(cfg.Days) * 24 * time.Hour))
			if j.Source != job.SourceArr || !stale {
				return nil
			}
			if cfg.ArrDelete {
				return []Action{jobAction(j, DeleteStale)}
			}
			return []Action{jobAction(j, FlagStale)}
		}
	case j.State == job.Deleted && !j.PurgePending:
		if !now.Before(j.Deleted.Add(ReportTTL)) {
			return []Action{jobAction(j, ExpireReport)}
		}
	}
	return nil
}
