// Package settings holds which settings exist, their defaults and valid
// values, and how secrets redact.
package settings

const (
	DefaultPort          = 563
	DefaultConnections   = 8
	DefaultPipelineDepth = 4
	DefaultCleanupDays   = 14
	DefaultCategory      = "default"
)

type Settings struct {
	Providers  []Provider
	Categories []Category
	Cleanup    Cleanup
	// APIKey guards the SABnzbd API only.
	APIKey Secret
}

// Provider is one Usenet account. TLS is always on, so there is no switch.
type Provider struct {
	Host     string
	Port     int
	User     string
	Password Secret
	// Connections is the most connections the account allows.
	Connections int
	// Group is the priority group: lower groups are asked first, higher ones
	// backfill missing articles.
	Group         int
	PipelineDepth int
}

// Category maps a category name to a folder under complete/.
type Category struct {
	Name    string
	Folder  string
	Default bool
}

// Cleanup is the N-day rule for *arr jobs in complete/. Days always drives
// the "past N days" flag; ArrDelete also deletes those jobs.
type Cleanup struct {
	ArrDelete bool
	Days      int
}

// Default returns the settings of a fresh install. It has no API key: start
// seeds or generates one.
func Default() Settings {
	return Settings{
		Categories: []Category{{Name: DefaultCategory, Folder: DefaultCategory, Default: true}},
		Cleanup:    Cleanup{Days: DefaultCleanupDays},
	}
}

// DefaultProvider returns a provider with every optional field at its default.
func DefaultProvider() Provider {
	return Provider{Port: DefaultPort, Connections: DefaultConnections, PipelineDepth: DefaultPipelineDepth}
}
