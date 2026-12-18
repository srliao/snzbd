package article

import "time"

// Part is a yEnc part range: 1-based, inclusive file offsets from =ypart, or
// 1..size for a single-part post.
type Part struct {
	Begin, End int64
}

func (p Part) Offset() int64 { return p.Begin - 1 }

func (p Part) Len() int64 { return p.End - p.Begin + 1 }

// Kind is how one provider answered one article.
type Kind string

const (
	KindServed  Kind = "served"
	KindMissing Kind = "missing"
	KindTimeout Kind = "timeout"
	KindAuth    Kind = "auth"
	KindConn    Kind = "conn"
)

type Attempt struct {
	Provider string
	Kind     Kind
}

// Result reports one fetched article.
//
// Decode is interleaved with socket reads, so Total is not the sum of the
// other durations; callers must not add them up.
type Result struct {
	Name     string
	FileSize int64
	Part     Part
	Bytes    int64

	CRC, ExpectedCRC uint32
	// CRCOK is true only when the article sent a CRC and it matched.
	CRCOK bool

	// Attempts lists each provider asked, in order; the last one decided.
	Attempts []Attempt

	// FirstByte runs from when the reader turns to this reply until its
	// status line is in. Decode includes the CRC but no socket reads.
	FirstByte, Total, Decode, Write, BufferWait time.Duration
}
