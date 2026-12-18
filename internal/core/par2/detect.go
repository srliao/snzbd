// Package par2 reads par2 packets and does the block arithmetic that decides whether
// damage can be repaired, per par2 set.
package par2

import "bytes"

var magic = []byte("PAR2\x00PKT")

// IsPar2 reports whether b, the start of a file, begins with a par2 packet.
func IsPar2(b []byte) bool { return bytes.HasPrefix(b, magic) }
