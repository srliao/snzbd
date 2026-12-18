//go:build realtools

package jobdir

import (
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// A RAR or 7z stores each file's unix mode and the tools restore it, so a
// release packed as 0644 or 0666 must still publish as 0664.
func TestPublishArchiveModes(t *testing.T) {
	for _, tc := range []struct {
		tool, archive string
		pack          []string
		extract       func(archive, dest string) []string
	}{
		{
			tool:    "unrar",
			archive: "set.rar",
			pack:    []string{"rar", "a", "-inul"},
			extract: func(archive, dest string) []string {
				return []string{"unrar", "x", "-idcdp", "-y", "-p-", "-o+", archive, dest + "/"}
			},
		},
		{
			tool:    "7zz",
			archive: "set.7z",
			pack:    []string{"7zz", "a", "-bd"},
			extract: func(archive, dest string) []string {
				return []string{"7zz", "x", "-bd", "-y", "-aoa", "-p", "-o" + dest, archive}
			},
		},
	} {
		t.Run(tc.tool, func(t *testing.T) {
			for _, bin := range []string{tc.pack[0], tc.tool} {
				if _, err := exec.LookPath(bin); err != nil {
					t.Skipf("%s not on PATH (run just tools)", bin)
				}
			}
			src := t.TempDir()
			for name, m := range map[string]fs.FileMode{"movie.mkv": 0o644, "movie.nfo": 0o666, "run.sh": 0o755} {
				writeFile(t, filepath.Join(src, name), "x")
				if err := os.Chmod(filepath.Join(src, name), m); err != nil {
					t.Fatal(err)
				}
			}
			archive := filepath.Join(t.TempDir(), tc.archive)
			run(t, src, append(tc.pack, archive, "."))

			l, _ := newLayout(t)
			stg, err := l.Stage("j1")
			if err != nil {
				t.Fatal(err)
			}
			run(t, stg, tc.extract(archive, stg))

			got := publishedModes(t, l)
			for name, want := range map[string]fs.FileMode{"movie.mkv": 0o664, "movie.nfo": 0o664, "run.sh": 0o775} {
				if got[name] != want {
					t.Errorf("%s mode %v, want %v", name, got[name], want)
				}
			}
		})
	}
}

func run(t *testing.T, dir string, argv []string) {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), argv[0], argv[1:]...)
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v: %v\n%s", argv, err, out)
	}
}
