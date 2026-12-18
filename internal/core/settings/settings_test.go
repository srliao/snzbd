package settings

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"
)

const password = "hunter2-very-secret"

func valid() Settings {
	s := Default()
	s.APIKey = "0123456789abcdef0123456789abcdef"
	p := DefaultProvider()
	p.Host, p.User, p.Password = "news.example.com", "me", password
	s.Providers = []Provider{p}
	return s
}

func TestDefaults(t *testing.T) {
	if err := Validate(valid()); err != nil {
		t.Fatalf("defaults plus a key and a provider: %v", err)
	}
	d := Default()
	if d.Cleanup.ArrDelete {
		t.Error("the N-day *arr delete must be off by default")
	}
	p := DefaultProvider()
	if p.Port != 563 || p.Connections < 1 || p.PipelineDepth < 1 {
		t.Errorf("DefaultProvider() = %+v", p)
	}
}

func TestValidate(t *testing.T) {
	tests := []struct {
		name   string
		edit   func(*Settings)
		fields []string
	}{
		{"no providers is fine", func(s *Settings) { s.Providers = nil }, nil},
		{"nested folder", func(s *Settings) { s.Categories[0].Folder = "tv/hd" }, nil},
		{"empty api key", func(s *Settings) { s.APIKey = "" }, []string{"api_key"}},
		{"api key with space", func(s *Settings) { s.APIKey = "a b" }, []string{"api_key"}},
		{"empty host", func(s *Settings) { s.Providers[0].Host = "" }, []string{"providers[0].host"}},
		{"port 0", func(s *Settings) { s.Providers[0].Port = 0 }, []string{"providers[0].port"}},
		{"port 65536", func(s *Settings) { s.Providers[0].Port = 65536 }, []string{"providers[0].port"}},
		{"no connections", func(s *Settings) { s.Providers[0].Connections = 0 }, []string{"providers[0].connections"}},
		{"negative group", func(s *Settings) { s.Providers[0].Group = -1 }, []string{"providers[0].group"}},
		{"depth 0", func(s *Settings) { s.Providers[0].PipelineDepth = 0 }, []string{"providers[0].pipeline_depth"}},
		{"no categories", func(s *Settings) { s.Categories = nil }, []string{"categories"}},
		{"no default", func(s *Settings) { s.Categories[0].Default = false }, []string{"categories"}},
		{"two defaults", func(s *Settings) {
			s.Categories = append(s.Categories, Category{Name: "tv", Folder: "tv", Default: true})
		}, []string{"categories"}},
		{"duplicate name, any case", func(s *Settings) {
			s.Categories = append(s.Categories, Category{Name: "DEFAULT", Folder: "x"})
		}, []string{"categories[1].name"}},
		{"folder is complete/ itself", func(s *Settings) { s.Categories[0].Folder = "." }, []string{"categories[0].folder"}},
		{"folder escapes", func(s *Settings) { s.Categories[0].Folder = "tv/../../x" }, []string{"categories[0].folder"}},
		{"absolute folder", func(s *Settings) { s.Categories[0].Folder = "/media/tv" }, []string{"categories[0].folder"}},
		{"cleanup days 0", func(s *Settings) { s.Cleanup.Days = 0 }, []string{"cleanup.days"}},
		{"every error at once", func(s *Settings) {
			s.APIKey = ""
			s.Providers[0].Port = 0
			s.Cleanup.Days = 0
		}, []string{"api_key", "providers[0].port", "cleanup.days"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := valid()
			tt.edit(&s)
			err := Validate(s)
			if tt.fields == nil {
				if err != nil {
					t.Fatalf("Validate: %v", err)
				}
				return
			}
			var ve *ValidationError
			if !errors.As(err, &ve) {
				t.Fatalf("Validate = %v, want *ValidationError", err)
			}
			var got []string
			for _, f := range ve.Fields {
				got = append(got, f.Field)
			}
			if fmt.Sprint(got) != fmt.Sprint(tt.fields) {
				t.Fatalf("fields = %v, want %v", got, tt.fields)
			}
		})
	}
}

func TestPasswordNeverLogged(t *testing.T) {
	s := valid()
	p := s.Providers[0]
	var buf bytes.Buffer
	for _, h := range []slog.Handler{slog.NewJSONHandler(&buf, nil), slog.NewTextHandler(&buf, nil)} {
		log := slog.New(h)
		log.Info("provider", "provider", p)
		log.Info("pointer", "provider", &p)
		log.Info("settings", "settings", s)
		log.Info("slice", "providers", s.Providers)
		log.Info("password", "password", p.Password)
		log.Info("fmt", "v", fmt.Sprintf("%v %+v %#v %s %q", p, s, p, p.Password, p.Password))
	}
	raw, _ := json.Marshal(s)
	buf.Write(raw)

	out := buf.String()
	if strings.Contains(out, password) || strings.Contains(out, string(s.APIKey)) {
		t.Fatalf("secret leaked:\n%s", out)
	}
	if !strings.Contains(out, `"password":"[redacted]"`) {
		t.Fatalf("no redacted password in JSON output:\n%s", out)
	}
	if string(p.Password) != password {
		t.Fatal("string(Secret) must give the real value")
	}
}
