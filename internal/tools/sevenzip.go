package tools

import "strings"

var sevenZip = archiver{
	name: "7zz",
	// An empty -p never asks for a password: encrypted headers fail the
	// list, encrypted data shows as "Encrypted = +".
	list: func(archive string) []string { return []string{"l", "-ba", "-slt", "-p", archive} },
	extract: func(archive, dest string) []string {
		return []string{"x", "-bd", "-y", "-aoa", "-p", "-o" + dest, archive}
	},
	entries: func(out string) (names []string, encrypted bool) {
		for line := range strings.Lines(out) {
			line = strings.TrimRight(line, "\r\n")
			if n, ok := strings.CutPrefix(line, "Path = "); ok {
				names = append(names, n)
			}
			if line == "Encrypted = +" {
				encrypted = true
			}
		}
		return names, encrypted
	},
	exits: map[int]string{
		1:   "warning",
		2:   "fatal error",
		7:   "bad command line",
		8:   "out of memory",
		255: "interrupted",
	},
}
