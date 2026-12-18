package par2

import "crypto/md5"

// Candidate is a file to identify: its current name and, when known, its first bytes.
type Candidate struct {
	Name string
	// Head holds at least the first 16 KiB, or the whole file when it is shorter.
	Head []byte
}

// MatchNames maps candidates to entries of ix.Files: first by exact name, then by the
// MD5 of the first 16 KiB, which survives obfuscated names. Each entry matches at most
// one candidate; a head that fits several entries stays unmatched.
func MatchNames(ix Index, cs []Candidate) map[int]int {
	out := map[int]int{}
	taken := make([]bool, len(ix.Files))
	byName := map[string]int{}
	for e, entry := range ix.Files {
		byName[entry.Name] = e
	}
	for c, cand := range cs {
		if e, ok := byName[cand.Name]; ok && !taken[e] {
			out[c], taken[e] = e, true
		}
	}
	for c, cand := range cs {
		if _, done := out[c]; done || cand.Head == nil {
			continue
		}
		match := -1
		for e, entry := range ix.Files {
			n := min(entry.Size, hash16k)
			if taken[e] || int64(len(cand.Head)) < n || md5.Sum(cand.Head[:n]) != entry.Hash16k {
				continue
			}
			if match >= 0 {
				match = -2
				break
			}
			match = e
		}
		if match >= 0 {
			out[c], taken[match] = match, true
		}
	}
	return out
}
