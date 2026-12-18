package janitor

import "github.com/srliao/snzbd/internal/core/job"

// Output is what a probe found at a job's recorded output path.
type Output int

const (
	// OutputUnknown is the zero value: the path was not probed, so no rule
	// acts on it.
	OutputUnknown Output = iota
	OutputMissing
	OutputEmpty
	OutputPresent
)

// Facts is what engine converts from a jobdir scan for the janitor.
// Incomplete and Staging hold folder names, which are job IDs for folders
// the app made. Complete holds every entry of each complete/<category>/
// folder, in the same form as job.OutputPath. When CompleteReadable is
// false, Complete and Outputs cannot be trusted and no rule acts.
type Facts struct {
	Incomplete       []string
	Staging          []string
	Complete         []string
	CompleteReadable bool
	Outputs          map[job.ID]Output
}
