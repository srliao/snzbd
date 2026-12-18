package main

import (
	"log/slog"
	"testing"

	"github.com/srliao/snzbd/internal/engine"
)

func TestLoadConfig(t *testing.T) {
	defaults := config{
		Listen:    ":8080",
		ConfigDir: "/config",
		Folders:   engine.Folders{Incomplete: "/data/incomplete", Staging: "/data/staging", Complete: "/data/complete"},
		LogLevel:  slog.LevelInfo,
	}
	tests := []struct {
		name    string
		env     map[string]string
		want    config
		wantErr bool
	}{
		{name: "defaults", want: defaults},
		{
			name: "every variable",
			env: map[string]string{
				"SNZBD_LISTEN":         "127.0.0.1:9000",
				"SNZBD_SEED_API_KEY":   "seed",
				"SNZBD_CONFIG_DIR":     "/c",
				"SNZBD_INCOMPLETE_DIR": "/i",
				"SNZBD_STAGING_DIR":    "/s",
				"SNZBD_COMPLETE_DIR":   "/done",
				"SNZBD_LOG_LEVEL":      "debug",
			},
			want: config{
				Listen:     "127.0.0.1:9000",
				SeedAPIKey: "seed",
				ConfigDir:  "/c",
				Folders:    engine.Folders{Incomplete: "/i", Staging: "/s", Complete: "/done"},
				LogLevel:   slog.LevelDebug,
			},
		},
		{
			name: "kubernetes service links are ignored",
			env: map[string]string{
				"SNZBD_PORT":                  "tcp://10.43.0.12:8080",
				"SNZBD_PORT_8080_TCP":         "tcp://10.43.0.12:8080",
				"SNZBD_PORT_8080_TCP_PORT":    "8080",
				"SNZBD_SERVICE_HOST":          "10.43.0.12",
				"SNZBD_SERVICE_PORT":          "8080",
				"SNZBD_SERVICE_PORT_HTTP":     "8080",
				"SNZBD_PORT_8080_TCP_ADDR":    "10.43.0.12",
				"SNZBD_PORT_8080_TCP_PROTO":   "tcp",
				"SNZBD_SERVICE_PORT_METRICS":  "9090",
				"SNZBD_PORT_9090_TCP_ADDRESS": "10.43.0.12",
			},
			want: defaults,
		},
		{name: "log level is case-insensitive", env: map[string]string{"SNZBD_LOG_LEVEL": "WARN"}, want: config{
			Listen: ":8080", ConfigDir: "/config", Folders: defaults.Folders, LogLevel: slog.LevelWarn,
		}},
		{name: "bad log level", env: map[string]string{"SNZBD_LOG_LEVEL": "loud"}, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			for _, name := range []string{"SNZBD_LISTEN", "SNZBD_SEED_API_KEY", "SNZBD_CONFIG_DIR", "SNZBD_INCOMPLETE_DIR", "SNZBD_STAGING_DIR", "SNZBD_COMPLETE_DIR", "SNZBD_LOG_LEVEL"} {
				t.Setenv(name, "")
			}
			for k, v := range tt.env {
				t.Setenv(k, v)
			}
			got, err := loadConfig()
			if (err != nil) != tt.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, tt.wantErr)
			}
			if !tt.wantErr && got != tt.want {
				t.Errorf("got %+v\nwant %+v", got, tt.want)
			}
		})
	}
}
