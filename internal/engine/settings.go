package engine

import (
	"context"
	"slices"

	"github.com/srliao/snzbd/internal/core/settings"
	"github.com/srliao/snzbd/internal/engine/internal/jobdir"
)

// ErrCrossDevice is what UpdateSettings returns when a category folder is
// not on complete/'s filesystem.
var ErrCrossDevice = jobdir.ErrCrossDevice

// Settings returns the current settings from memory.
func (e *Engine) Settings() settings.Settings {
	e.mu.Lock()
	defer e.mu.Unlock()
	return cloneSettings(e.set)
}

// UpdateSettings validates s, checks that every category folder shares
// complete/'s filesystem, then saves it. Category and cleanup changes apply
// at once; provider changes apply at the next restart.
func (e *Engine) UpdateSettings(ctx context.Context, s settings.Settings) error {
	if err := settings.Validate(s); err != nil {
		return err
	}
	folders := make([]string, len(s.Categories))
	for i, c := range s.Categories {
		folders[i] = c.Folder
	}
	if err := e.layout.CheckDevice(folders...); err != nil {
		return err
	}
	if err := e.st.SaveSettings(ctx, s); err != nil {
		return err
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	e.set = cloneSettings(s)
	return nil
}

func cloneSettings(s settings.Settings) settings.Settings {
	s.Providers = slices.Clone(s.Providers)
	s.Categories = slices.Clone(s.Categories)
	return s
}
