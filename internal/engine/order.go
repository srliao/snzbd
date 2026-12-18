package engine

import (
	"cmp"

	"github.com/srliao/snzbd/internal/core/job"
)

// queueOrder is the queue's order: arrival order. Priority is stored but
// does not reorder jobs yet.
func queueOrder(a, b job.Job) int { return cmp.Compare(a.Position, b.Position) }
