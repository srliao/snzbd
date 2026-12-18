package job

import (
	"errors"
	"fmt"
)

type State string

const (
	Queued      State = "queued"
	Downloading State = "downloading"
	Downloaded  State = "downloaded"
	Verifying   State = "verifying"
	Repairing   State = "repairing"
	Extracting  State = "extracting"
	Moving      State = "moving"
	Completed   State = "completed"
	Failed      State = "failed"
	Deleted     State = "deleted"
)

var States = []State{Queued, Downloading, Downloaded, Verifying, Repairing, Extracting, Moving, Completed, Failed, Deleted}

var ErrIllegalMove = errors.New("job: illegal state move")

var ErrUnknownState = errors.New("job: unknown state")

// postProcessing is the "pp" composite state of design section 7. Its outgoing
// moves apply to each substate.
var postProcessing = []State{Verifying, Repairing, Extracting}

var moves = func() map[State]map[State]bool {
	m := map[State]map[State]bool{}
	add := func(from []State, to ...State) {
		for _, f := range from {
			if m[f] == nil {
				m[f] = map[State]bool{}
			}
			for _, t := range to {
				m[f][t] = true
			}
		}
	}
	one := func(s State) []State { return []State{s} }
	add(one(Queued), Failed, Downloading, Deleted)
	add(one(Downloading), Queued, Failed, Downloaded, Deleted)
	add(one(Downloaded), Verifying, Deleted)
	add(one(Verifying), Repairing, Extracting)
	add(one(Repairing), Extracting)
	add(postProcessing, Downloaded, Failed, Moving, Deleted)
	add(one(Moving), Completed, Failed, Deleted)
	add(one(Completed), Deleted)
	add(one(Failed), Deleted)
	return m
}()

func ParseState(s string) (State, error) {
	for _, st := range States {
		if string(st) == s {
			return st, nil
		}
	}
	return "", fmt.Errorf("%w: %q", ErrUnknownState, s)
}

// ValidateMove reports whether a job may move from one state to another.
func ValidateMove(from, to State) error {
	if !moves[from][to] {
		return fmt.Errorf("%w: %s -> %s", ErrIllegalMove, from, to)
	}
	return nil
}
