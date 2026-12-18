package nzb

import (
	"crypto/sha256"
	"encoding/hex"
	"slices"
)

// Key identifies a release by the sorted, de-duplicated Message-IDs of its segments, so
// whitespace, metadata, file order and segment order do not change it.
func Key(n NZB) string {
	var ids []string
	for _, f := range n.Files {
		for _, s := range f.Segments {
			ids = append(ids, s.MessageID)
		}
	}
	slices.Sort(ids)
	h := sha256.New()
	for _, id := range slices.Compact(ids) {
		h.Write([]byte(id))
		h.Write([]byte{'\n'})
	}
	return hex.EncodeToString(h.Sum(nil))
}
