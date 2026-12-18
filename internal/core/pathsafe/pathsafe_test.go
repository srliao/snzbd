package pathsafe

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestClean(t *testing.T) {
	long := strings.Repeat("a", 300)
	tests := []struct {
		name, in, want string
	}{
		{"plain", "abc.part01.rar", "abc.part01.rar"},
		{"dotdot", "..", "_"},
		{"dot", ".", "_"},
		{"empty", "", "_"},
		{"spaces only", "   ", "_"},
		{"slash", "../../etc/passwd", ".._.._etc_passwd"},
		{"absolute", "/etc/passwd", "_etc_passwd"},
		{"NUL", "a\x00b.rar", "a_b.rar"},
		{"control 0x1A", "illegal\x1achar.rar", "illegal_char.rar"},
		{"newline", "a\nb", "a_b"},
		{"invalid utf8", "a\xffb", "a_b"},
		{"unicode kept", "你好世界 Ümlaut.mkv", "你好世界 Ümlaut.mkv"},
		{"backslash is legal on Linux", `a\b`, `a\b`},
		{"hidden file", ".nfo", ".nfo"},
		{"255 bytes kept", long[:255], long[:255]},
		{"256 bytes cut", long[:256], long[:255]},
		{"long keeps extension", long + ".mkv", long[:251] + ".mkv"},
		{"long with long extension cut at end", "a." + long, ("a." + long)[:255]},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := Clean(tt.in); got != tt.want {
				t.Errorf("Clean(%q) = %q, want %q", tt.in, got, tt.want)
			}
		})
	}
}

func TestCleanUnicodeCut(t *testing.T) {
	in := strings.Repeat("世", 100) + ".rar" // 300 + 4 bytes
	got := Clean(in)
	if len(got) > MaxName || !utf8.ValidString(got) || !strings.HasSuffix(got, ".rar") {
		t.Fatalf("Clean cut %q to %d bytes, valid utf8 %v", in, len(got), utf8.ValidString(got))
	}
	if want := strings.Repeat("世", 83) + ".rar"; got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestUnique(t *testing.T) {
	long := strings.Repeat("b", 255)
	tests := []struct {
		name  string
		in    string
		taken []string
		want  string
	}{
		{"free", "Show.S01E01", nil, "Show.S01E01"},
		{"first suffix", "Show.S01E01", []string{"Show.S01E01"}, "Show.S01E01.1"},
		{"suffix collisions", "Show.S01E01", []string{"Show.S01E01", "Show.S01E01.1", "Show.S01E01.2"}, "Show.S01E01.3"},
		{"name that looks suffixed", "a.1", []string{"a.1"}, "a.1.1"},
		{"suffix at 255 bytes", long, []string{long}, long[:253] + ".1"},
		{"suffix at 255 bytes, collision", long, []string{long, long[:253] + ".1"}, long[:253] + ".2"},
		{"long with extension", long[:251] + ".mkv", []string{long[:251] + ".mkv"}, long[:249] + ".mkv.1"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			taken := map[string]bool{}
			for _, n := range tt.taken {
				taken[n] = true
			}
			got := Unique(tt.in, func(n string) bool { return taken[n] })
			if got != tt.want {
				t.Errorf("Unique(%q) = %q, want %q", tt.in, got, tt.want)
			}
			if len(got) > MaxName {
				t.Errorf("Unique returned %d bytes", len(got))
			}
		})
	}
}

func TestWithin(t *testing.T) {
	const root = "/data/staging/job1"
	tests := []struct {
		p    string
		want bool
	}{
		{"movie.mkv", true},
		{"sub/dir/movie.mkv", true},
		{".", true},
		{"", true},
		{"a/../b", true},
		{"..", false},
		{"../job2/x", false},
		{"a/../../x", false},
		{"sub/../../../etc/passwd", false},
		{`..\..\x`, false},
		{`sub\..\..\x`, false},
		{"/etc/passwd", false},
		{"/data/staging/job1/ok", true},
		{"/data/staging/job10/x", false},
		{"/data/staging/job1", true},
		{"a\x00b", false},
		{"..foo", true},
		{"世界/電影.mkv", true},
	}
	for _, tt := range tests {
		if got := Within(root, tt.p); got != tt.want {
			t.Errorf("Within(%q, %q) = %v, want %v", root, tt.p, got, tt.want)
		}
	}
	if Within("rel/root", "/abs") {
		t.Error("absolute path inside a relative root")
	}
}
