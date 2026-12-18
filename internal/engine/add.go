package engine

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"strings"

	"github.com/srliao/snzbd/internal/core/job"
	"github.com/srliao/snzbd/internal/core/nzb"
	"github.com/srliao/snzbd/internal/core/settings"
)

type AddInput struct {
	// Name names the output folder; empty uses the job ID.
	Name string
	// Category is a category name; empty or unknown uses the default one.
	Category string
	Priority int
	Source   job.Source
}

// Add validates and queues an NZB. Adding the same release again while
// its first job is not failed or deleted returns that job with existed =
// true.
func (e *Engine) Add(ctx context.Context, data []byte, in AddInput) (id job.ID, existed bool, err error) {
	if e.closing.Load() {
		return "", false, ErrShuttingDown
	}
	n, err := nzb.Parse(bytes.NewReader(data))
	if err != nil {
		return "", false, fmt.Errorf("%w: %w", ErrInvalidNZB, err)
	}
	e.mu.Lock()
	cat := category(e.set.Categories, in.Category)
	e.mu.Unlock()
	j := job.Job{
		ID:       newID(),
		Key:      nzb.Key(n),
		Name:     in.Name,
		Folder:   cat.Folder,
		Category: cat.Name,
		Source:   in.Source,
		Priority: in.Priority,
		State:    job.Queued,
		Added:    e.now(),
	}
	if j.Name == "" {
		j.Name = string(j.ID)
	}
	stored, existed, err := e.st.InsertJobIfNew(ctx, j, data)
	if err != nil || existed {
		return stored.ID, existed, err
	}
	ent := e.newEntry(stored)
	ent.size = nzbSize(n)
	rep := newReport(stored)
	ent.report = &rep
	e.mu.Lock()
	defer e.mu.Unlock()
	e.jobs[stored.ID] = ent
	e.saveReportLocked(ctx, ent)
	e.notifyLocked()
	ent.log.Info("job added", "name", stored.Name, "category", stored.Category, "source", stored.Source)
	return stored.ID, false, nil
}

func category(cats []settings.Category, name string) settings.Category {
	var def settings.Category
	for _, c := range cats {
		if strings.EqualFold(c.Name, strings.TrimSpace(name)) {
			return c
		}
		if c.Default || def.Name == "" {
			def = c
		}
	}
	return def
}

func newID() job.ID {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return job.ID(hex.EncodeToString(b))
}
