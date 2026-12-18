package tools

import (
	"path/filepath"
	"strings"
)

var unrar = archiver{
	name: "unrar",
	// -v lists every volume of a set, -p- never asks for a password.
	list: func(archive string) []string { return []string{"lb", "-v", "-p-", archive} },
	extract: func(archive, dest string) []string {
		return []string{"x", "-idcdp", "-y", "-p-", "-o+", archive, filepath.Clean(dest) + string(filepath.Separator)}
	},
	// unrar's bare list shows no encryption flag; a data-encrypted RAR fails at
	// extract with exit 11 and "Incorrect password".
	entries: func(out string) ([]string, bool) {
		return strings.FieldsFunc(out, func(r rune) bool { return r == '\n' || r == '\r' }), false
	},
	exits: map[int]string{
		1:   "non-fatal errors",
		2:   "fatal error",
		3:   "checksum error",
		4:   "locked archive",
		5:   "write error",
		6:   "open error",
		7:   "bad command line",
		8:   "out of memory",
		9:   "create error",
		10:  "no files to extract",
		11:  "wrong password",
		255: "interrupted",
	},
}
