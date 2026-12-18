package settings

import (
	"encoding/json"
	"log/slog"
)

const redacted = "[redacted]"

// Secret is a string that never prints: fmt, slog and encoding/json all see
// a mask. Use string(s) for the real value.
type Secret string

func (s Secret) mask() string {
	if s == "" {
		return ""
	}
	return redacted
}

func (s Secret) String() string { return s.mask() }

func (s Secret) GoString() string { return `"` + s.mask() + `"` }

func (s Secret) LogValue() slog.Value { return slog.StringValue(s.mask()) }

func (s Secret) MarshalJSON() ([]byte, error) { return json.Marshal(s.mask()) }

func (p Provider) LogValue() slog.Value {
	return slog.GroupValue(
		slog.String("host", p.Host),
		slog.Int("port", p.Port),
		slog.String("user", p.User),
		slog.String("password", p.Password.mask()),
		slog.Int("connections", p.Connections),
		slog.Int("group", p.Group),
		slog.Int("pipeline_depth", p.PipelineDepth),
	)
}
