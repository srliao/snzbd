package settings

import (
	"fmt"
	"path/filepath"
	"strings"
)

const (
	maxConnections   = 500
	maxPipelineDepth = 64
	maxCleanupDays   = 3650
)

// FieldError is one invalid field. Field is a path such as
// "providers[0].port".
type FieldError struct {
	Field string
	Msg   string
}

type ValidationError struct {
	Fields []FieldError
}

func (e *ValidationError) Error() string {
	parts := make([]string, len(e.Fields))
	for i, f := range e.Fields {
		parts[i] = f.Field + ": " + f.Msg
	}
	return "invalid settings: " + strings.Join(parts, "; ")
}

// Validate returns a *ValidationError listing every invalid field, or nil.
func Validate(s Settings) error {
	var v ValidationError
	bad := func(field, format string, args ...any) {
		v.Fields = append(v.Fields, FieldError{Field: field, Msg: fmt.Sprintf(format, args...)})
	}

	if strings.TrimSpace(string(s.APIKey)) == "" {
		bad("api_key", "must not be empty")
	} else if strings.ContainsAny(string(s.APIKey), " \t\r\n") {
		bad("api_key", "must not contain whitespace")
	}

	for i, p := range s.Providers {
		f := func(name string) string { return fmt.Sprintf("providers[%d].%s", i, name) }
		if strings.TrimSpace(p.Host) == "" || strings.ContainsAny(p.Host, " /\t\r\n") {
			bad(f("host"), "must be a host name or IP address")
		}
		if p.Port < 1 || p.Port > 65535 {
			bad(f("port"), "must be 1 to 65535")
		}
		if p.Connections < 1 || p.Connections > maxConnections {
			bad(f("connections"), "must be 1 to %d", maxConnections)
		}
		if p.Group < 0 {
			bad(f("group"), "must not be negative")
		}
		if p.PipelineDepth < 1 || p.PipelineDepth > maxPipelineDepth {
			bad(f("pipeline_depth"), "must be 1 to %d", maxPipelineDepth)
		}
	}

	if len(s.Categories) == 0 {
		bad("categories", "need at least one category")
	}
	names, defaults := map[string]bool{}, 0
	for i, c := range s.Categories {
		f := func(name string) string { return fmt.Sprintf("categories[%d].%s", i, name) }
		name := strings.ToLower(strings.TrimSpace(c.Name))
		switch {
		case name == "":
			bad(f("name"), "must not be empty")
		case names[name]:
			bad(f("name"), "duplicate category %q", c.Name)
		}
		names[name] = true
		if !validFolder(c.Folder) {
			bad(f("folder"), "must be a relative folder inside complete/, not complete/ itself")
		}
		if c.Default {
			defaults++
		}
	}
	if len(s.Categories) > 0 && defaults != 1 {
		bad("categories", "need exactly one default category, have %d", defaults)
	}

	if s.Cleanup.Days < 1 || s.Cleanup.Days > maxCleanupDays {
		bad("cleanup.days", "must be 1 to %d", maxCleanupDays)
	}

	if len(v.Fields) > 0 {
		return &v
	}
	return nil
}

func validFolder(folder string) bool {
	if strings.TrimSpace(folder) == "" || strings.ContainsRune(folder, 0) || filepath.IsAbs(folder) {
		return false
	}
	c := filepath.Clean(folder)
	return c != "." && c != ".." && !strings.HasPrefix(c, "../")
}
