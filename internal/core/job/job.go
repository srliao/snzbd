// Package job holds the job record, its states, the legal moves between them
// and the final reason codes.
package job

import "time"

// ID is a job's stable identifier; the SABnzbd nzo_id is the same value.
type ID string

type Source string

const (
	SourceArr Source = "arr"
	SourceUI  Source = "ui"
)

// Job is one row of the jobs table.
type Job struct {
	ID           ID
	Key          string
	Name         string
	Folder       string
	Category     string
	Source       Source
	Priority     int
	Position     int64
	State        State
	Reason       Reason
	OutputName   string
	OutputPath   string
	Damaged      bool
	PurgePending bool
	Added        time.Time
	Finished     time.Time
	Deleted      time.Time
}
