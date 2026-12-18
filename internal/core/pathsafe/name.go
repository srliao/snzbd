// Package pathsafe decides what a legal, safe file name and path is.
package pathsafe

import (
	"path/filepath"
	"strconv"
	"strings"
	"unicode/utf8"
)

// MaxName is the Linux NAME_MAX, in bytes.
const MaxName = 255

// maxExt bounds the extension Clean keeps when it shortens a name, so that a
// name with one dot near the start is cut at the end instead.
const maxExt = 32

// Clean turns an untrusted name (from an NZB, a par2 packet or an archive)
// into one Linux path component: valid UTF-8, no '/', NUL or control
// characters, not "." or "..", and at most MaxName bytes with the extension
// kept.
func Clean(name string) string {
	name = strings.ToValidUTF8(name, "_")
	name = strings.Map(func(r rune) rune {
		if r == '/' || r < 0x20 || r == 0x7f {
			return '_'
		}
		return r
	}, name)
	name = strings.TrimSpace(name)
	if name == "" || name == "." || name == ".." {
		return "_"
	}
	return fit(name, "")
}

// Unique returns name, or name with the first free ".N" suffix (N from 1),
// cut so that the result still fits in MaxName bytes. name must be Clean.
func Unique(name string, exists func(string) bool) string {
	if !exists(name) {
		return name
	}
	for n := 1; ; n++ {
		c := fit(name, "."+strconv.Itoa(n))
		if !exists(c) {
			return c
		}
	}
}

// fit returns name+suffix cut to MaxName bytes. The cut falls on a rune
// boundary before the extension, or at the end when the extension is long.
func fit(name, suffix string) string {
	if len(name)+len(suffix) <= MaxName {
		return name + suffix
	}
	ext := filepath.Ext(name)
	if len(ext) > maxExt || len(ext) == len(name) {
		ext = ""
	}
	return cut(name[:len(name)-len(ext)], MaxName-len(ext)-len(suffix)) + ext + suffix
}

func cut(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}
