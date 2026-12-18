package nntptest

import (
	"bytes"
	"fmt"
	"hash/crc32"
	"math/rand"
)

// Case is one article reply plus everything a decoder should produce from it.
type Case struct {
	Name  string
	MsgID string // without angle brackets
	// Body is the raw yEnc body: unstuffed, no terminator.
	Body []byte
	// Reply is the full wire reply: status line, stuffed body, terminator.
	Reply []byte
	// Data is the expected decoded payload. For truncated cases it is what a
	// decoder can recover before the data ends.
	Data []byte
	// Header holds expected fields: "name", "size" (file size), "part",
	// "total", "begin", "end" (as in =ybegin/=ypart; absent if not applicable).
	Header map[string]string
	// CRC is the expected CRC32 of Data (the part CRC for multi-part).
	CRC uint32
	// BadCRC marks that the transmitted pcrc32 deliberately mismatches.
	BadCRC bool
	// Truncated marks that =yend is missing.
	Truncated bool
	// Offset is the 0-based file offset of Data (multi-part).
	Offset int64
	// FileCRC is the CRC of the whole file for multi-part cases.
	FileCRC uint32
}

// File is a multi-part file.
type File struct {
	Name     string
	Data     []byte
	CRC      uint32
	Articles []Case
}

func random(seed int64, n int) []byte {
	d := make([]byte, n)
	rand.New(rand.NewSource(seed)).Read(d)
	return d
}

func hdr(p Part) map[string]string {
	h := map[string]string{"name": p.Name, "size": fmt.Sprint(p.FileSize)}
	if p.Total > 1 {
		h["part"] = fmt.Sprint(p.Part)
		h["total"] = fmt.Sprint(p.Total)
		h["begin"] = fmt.Sprint(p.Begin)
		h["end"] = fmt.Sprint(p.End)
	}
	return h
}

func build(name, id string, p Part, mutate func([]byte) []byte) Case {
	body := EncodeBody(p)
	if mutate != nil {
		body = mutate(body)
	}
	return Case{
		Name: name, MsgID: id, Body: body,
		Reply:  Reply(222, id, body),
		Data:   p.Data,
		Header: hdr(p),
		CRC:    crc32.ChecksumIEEE(p.Data),
		BadCRC: p.BadCRC,
		Offset: max(p.Begin-1, 0),
	}
}

// MultiPart returns a file of fileSize bytes split into partSize parts.
func MultiPart(seed int64, fileSize, partSize int) File {
	data := random(seed, fileSize)
	name := fmt.Sprintf("multipart-%d.bin", seed)
	f := File{Name: name, Data: data, CRC: crc32.ChecksumIEEE(data)}
	for _, p := range Split(data, partSize, name) {
		c := build(fmt.Sprintf("multipart-p%d", p.Part), fmt.Sprintf("%s.p%d@fixtures", name, p.Part), p, nil)
		c.FileCRC = f.CRC
		f.Articles = append(f.Articles, c)
	}
	return f
}

// DotHeavy returns a case where many lines (including the first body line
// after the headers) start with '.', which is left unescaped.
func DotHeavy(seed int64, n int) Case {
	rng := rand.New(rand.NewSource(seed))
	d := random(seed, n)
	dot := byte('.') - 42
	// Make every line start with '.': with no escapes in the first 127
	// bytes of a line this is every 128th byte. Escapes shift line breaks,
	// so also sprinkle extra dots randomly.
	for i := 0; i < len(d); i += 128 {
		d[i] = dot
	}
	for i := 0; i < len(d)/20; i++ {
		d[rng.Intn(len(d))] = dot
	}
	if len(d) > 0 {
		d[0] = dot
	}
	// Strip critical bytes so lines break at exactly 128 columns and every
	// line starts with the dot byte placed above.
	for i, b := range d {
		switch b + 42 {
		case 0, '\n', '\r', '=', '\t', ' ':
			d[i] = 'a'
		}
	}
	p := Part{Name: "dotstuff.bin", FileSize: int64(len(d)), Data: d}
	return build("dotstuff", "dotstuff@fixtures", p, nil)
}

// EscapeAtEOL returns a case where most lines end with an escape sequence.
func EscapeAtEOL(seed int64, n int) Case {
	rng := rand.New(rand.NewSource(seed))
	d := make([]byte, n)
	for i := range d {
		for {
			d[i] = byte(rng.Intn(256))
			switch d[i] + 42 {
			case 0, '\n', '\r', '=', '\t', ' ', '.':
				continue
			}
			break
		}
	}
	// Lines hold 127 plain chars then an escape that reaches column 129
	// (LineLen+1), or 126 plain + escape (col 128). Alternate to vary.
	crit := []byte{0, '\n', '\r', '='}
	i := 0
	for i < len(d) {
		plain := 127
		if rng.Intn(2) == 0 {
			plain = 126
		}
		i += plain
		if i < len(d) {
			d[i] = crit[rng.Intn(len(crit))] - 42
			i++
		}
	}
	p := Part{Name: "escape-at-eol.bin", FileSize: int64(len(d)), Data: d}
	return build("escape-at-eol", "eol@fixtures", p, nil)
}

// BadCRC returns a case whose pcrc32/crc32 does not match the data.
func BadCRC(seed int64, n int) Case {
	d := random(seed, n)
	p := Part{Name: "badcrc.bin", FileSize: int64(n), Part: 1, Total: 2, Begin: 1, End: int64(n), Data: d, BadCRC: true}
	return build("badcrc", "badcrc@fixtures", p, nil)
}

// TruncatedNoYEnd returns a case whose body ends after the data lines
// without =yend; the terminator is still sent.
func TruncatedNoYEnd(seed int64, n int) Case {
	d := random(seed, n)
	p := Part{Name: "trunc-noyend.bin", FileSize: int64(n), Data: d}
	c := build("truncated-no-yend", "trunc1@fixtures", p, func(b []byte) []byte {
		return b[:bytes.LastIndex(b, []byte("=yend"))]
	})
	c.Truncated = true
	return c
}

// TruncatedMidLine returns a case cut in the middle of a data line (not
// inside an escape pair), followed by the terminator. Data holds the bytes
// that precede the cut.
func TruncatedMidLine(seed int64, n int) Case {
	d := random(seed, n)
	p := Part{Name: "trunc-midline.bin", FileSize: int64(n), Data: d}
	full := EncodeBody(p)
	start := bytes.Index(full, []byte("\r\n")) + 2
	cut := start + (len(full)-start)/2
	for full[cut-1] == '=' {
		cut++
	}
	cutBody := full[:cut]
	got, _, _ := decodeBody(dotStuff(cutBody))
	c := Case{
		Name: "truncated-mid-line", MsgID: "trunc2@fixtures",
		Body: cutBody, Reply: Reply(222, "trunc2@fixtures", cutBody),
		Data: got, Header: hdr(p), CRC: crc32.ChecksumIEEE(got), Truncated: true,
	}
	return c
}

// All returns the single-article cases at default sizes plus every part of
// a 5 MB multi-part file.
func All() []Case {
	cs := []Case{
		DotHeavy(1, 20000),
		EscapeAtEOL(2, 20000),
		BadCRC(3, 5000),
		TruncatedNoYEnd(4, 5000),
		TruncatedMidLine(5, 5000),
	}
	return append(cs, MultiPart(6, 5<<20, 716800).Articles...)
}
