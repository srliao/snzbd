package main

import (
	"fmt"
	"log/slog"
	"os"

	"github.com/srliao/snzbd/internal/engine"
)

type config struct {
	Listen     string
	SeedAPIKey string
	ConfigDir  string
	Folders    engine.Folders
	LogLevel   slog.Level
}

// loadConfig reads only the seven SNZBD_* variables below. Kubernetes
// service links inject SNZBD_PORT and SNZBD_SERVICE_*, so no other name
// may ever be read.
func loadConfig() (config, error) {
	env := func(name, def string) string {
		if v := os.Getenv(name); v != "" {
			return v
		}
		return def
	}
	c := config{
		Listen:     env("SNZBD_LISTEN", ":8080"),
		SeedAPIKey: os.Getenv("SNZBD_SEED_API_KEY"),
		ConfigDir:  env("SNZBD_CONFIG_DIR", "/config"),
		Folders: engine.Folders{
			Incomplete: env("SNZBD_INCOMPLETE_DIR", "/data/incomplete"),
			Staging:    env("SNZBD_STAGING_DIR", "/data/staging"),
			Complete:   env("SNZBD_COMPLETE_DIR", "/data/complete"),
		},
	}
	if err := c.LogLevel.UnmarshalText([]byte(env("SNZBD_LOG_LEVEL", "info"))); err != nil {
		return config{}, fmt.Errorf("SNZBD_LOG_LEVEL: %w", err)
	}
	return c, nil
}
