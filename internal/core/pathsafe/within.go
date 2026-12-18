package pathsafe

import (
	"path/filepath"
	"strings"
)

// Within reports whether p, taken relative to root unless it is absolute,
// stays inside root. It treats '\' as a separator too, because unrar turns
// Windows separators into '/' on extract. The check is lexical: it does not
// follow symlinks.
func Within(root, p string) bool {
	if strings.ContainsRune(p, 0) || strings.ContainsRune(root, 0) {
		return false
	}
	p = strings.ReplaceAll(p, `\`, "/")
	if !filepath.IsAbs(p) {
		p = filepath.Join(root, p)
	}
	rel, err := filepath.Rel(filepath.Clean(root), filepath.Clean(p))
	if err != nil {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, "../")
}
