package job

import "time"

// Report is the per-job report, saved at each stage end and kept 14 days
// after delete.
type Report struct {
	JobID             ID                      `json:"job_id"`
	Added             time.Time               `json:"added"`
	Source            Source                  `json:"source"`
	Key               string                  `json:"key"`
	Precheck          *Precheck               `json:"precheck,omitempty"`
	MissingByProvider map[string]int          `json:"missing_by_provider,omitempty"`
	Par2              *Par2Blocks             `json:"par2,omitempty"`
	ToolRuns          []ToolRun               `json:"tool_runs,omitempty"`
	PublishFixes      int                     `json:"publish_fixes"`
	Reason            Reason                  `json:"reason,omitempty"`
	Stages            map[State]time.Duration `json:"stages,omitempty"`
}

type Precheck struct {
	Checked int `json:"checked"`
	Missing int `json:"missing"`
}

type Par2Blocks struct {
	Needed    int `json:"needed"`
	Available int `json:"available"`
}

// ToolRun records one par2, unrar or 7zz run. Args never hold a password.
type ToolRun struct {
	Tool       string        `json:"tool"`
	Args       []string      `json:"args"`
	ExitCode   int           `json:"exit_code"`
	Duration   time.Duration `json:"duration"`
	OutputTail string        `json:"output_tail"`
}
