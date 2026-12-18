// Package yenc parses one NNTP BODY reply holding a single yEnc part. The
// rapidyenc fork decodes in place and finds the article end; the =y lines are
// parsed here, and the CRC runs over each decoded chunk while it is in cache.
package yenc

import (
	"bytes"
	"errors"
	"strconv"

	"github.com/srliao/rapidyenc"
)

var (
	ErrMissingBegin = errors.New("yenc: article ended without =ybegin")
	ErrMissingEnd   = errors.New("yenc: article ended without =yend (truncated)")
	ErrMalformed    = errors.New("yenc: malformed =y control line")
)

// maxLine bounds a buffered =y control line.
const maxLine = 4096

// Begin holds the =ybegin fields. Size is the whole file size.
type Begin struct {
	Part, Total, Line int
	Size              int64
	Name              string
}

// PartRange holds the =ypart fields: 1-based inclusive file offsets.
type PartRange struct {
	Begin, End int64
}

// Trailer holds the =yend fields. Size is the size of this part.
type Trailer struct {
	Size                int64
	Part                int
	PCRC32, CRC32       uint32
	HasPCRC32, HasCRC32 bool
}

// CRCCheck is the outcome of comparing the decoded CRC with the one sent.
type CRCCheck uint8

const (
	// CRCAbsent: the article sent no CRC that covers this part, such as a
	// multi-part =yend with only the whole-file crc32. It is not an error.
	CRCAbsent CRCCheck = iota
	CRCMatch
	CRCMismatch
)

type phase uint8

const (
	phPre  phase = iota // before =ybegin
	phBody              // between =ybegin and =yend
	phPost              // after =yend, or after an error: discard until terminator
)

// Article decodes one BODY reply after its status line. The zero value is
// ready; call Reset to reuse it.
type Article struct {
	Begin   Begin
	Part    PartRange
	HasPart bool
	End     Trailer
	HasEnd  bool

	Size int64  // decoded bytes so far
	CRC  uint32 // CRC32 of the decoded bytes so far

	dec    rapidyenc.Decoder
	phase  phase
	inLine bool // inside a control line, after its "=y"
	line   []byte
	err    error
}

// Reset prepares a for a new article and keeps its line buffer.
func (a *Article) Reset() {
	*a = Article{line: a.line[:0]}
}

// Feed consumes raw wire bytes from src and writes decoded file data to
// dst[:nDst]. len(dst) must be at least len(src); dst may be src, or start
// before it in the same buffer, but never after it.
//
// Until the terminator, Feed consumes all of src: a control line split across
// calls is held inside a. When done, src[nSrc:] belongs to the next reply.
// Errors are reported only with done, so the stream stays in sync. A CRC
// mismatch is not an error; see Check.
func (a *Article) Feed(dst, src []byte) (nDst, nSrc int, done bool, err error) {
	if len(dst) < len(src) {
		panic("yenc: Feed dst shorter than src")
	}
	for nSrc < len(src) {
		if a.inLine {
			rest := src[nSrc:]
			i := bytes.IndexByte(rest, '\n')
			if i >= 0 {
				rest = rest[:i+1]
			}
			nSrc += len(rest)
			if a.phase != phPost {
				if len(a.line)+len(rest) > maxLine {
					a.fail(ErrMalformed)
				} else {
					a.line = append(a.line, rest...)
				}
			}
			if i < 0 {
				break
			}
			a.inLine = false
			a.dec.Reset()
			if a.phase != phPost {
				a.control(bytes.TrimRight(a.line, "\r\n"))
			}
			a.line = a.line[:0]
			continue
		}
		nd, ns, end := a.dec.Decode(dst[nDst:], src[nSrc:])
		if a.phase == phBody {
			a.CRC = rapidyenc.CRC32(a.CRC, dst[nDst:nDst+nd])
			a.Size += int64(nd)
			nDst += nd
		}
		nSrc += ns
		switch end {
		case rapidyenc.EndControl:
			a.inLine = true
		case rapidyenc.EndArticle:
			switch {
			case a.err != nil:
			case a.phase == phPre:
				a.err = ErrMissingBegin
			case a.phase == phBody:
				a.err = ErrMissingEnd
			}
			return nDst, nSrc, true, a.err
		}
	}
	return nDst, nSrc, false, nil
}

// ExpectedCRC returns the CRC32 sent for this part: pcrc32 if present, else
// crc32 for a single-part post.
func (a *Article) ExpectedCRC() (crc uint32, ok bool) {
	switch {
	case a.End.HasPCRC32:
		return a.End.PCRC32, true
	case a.End.HasCRC32 && !a.HasPart && a.Begin.Total <= 1:
		return a.End.CRC32, true
	}
	return 0, false
}

// Check compares CRC with ExpectedCRC.
func (a *Article) Check() CRCCheck {
	exp, ok := a.ExpectedCRC()
	switch {
	case !ok:
		return CRCAbsent
	case exp == a.CRC:
		return CRCMatch
	}
	return CRCMismatch
}

func (a *Article) fail(err error) {
	if a.err == nil {
		a.err = err
	}
	a.phase = phPost
}

// control handles one control line: the text after "=y", without CRLF.
func (a *Article) control(line []byte) {
	kw, args, _ := bytes.Cut(line, []byte{' '})
	var ok bool
	switch {
	case a.phase == phPre && string(kw) == "begin":
		ok = a.parseBegin(args)
		a.phase = phBody
	case a.phase == phBody && string(kw) == "part" && !a.HasPart && a.Size == 0:
		ok = parseFields(args, func(k string, v []byte) bool {
			switch k {
			case "begin":
				return parseInt(v, &a.Part.Begin)
			case "end":
				return parseInt(v, &a.Part.End)
			}
			return true
		}) && a.Part.Begin > 0 && a.Part.End >= a.Part.Begin
		a.HasPart = true
	case a.phase == phBody && string(kw) == "end":
		a.End.Size = -1
		ok = parseFields(args, func(k string, v []byte) bool {
			switch k {
			case "size":
				return parseInt(v, &a.End.Size)
			case "part":
				return parseInt(v, &a.End.Part)
			case "pcrc32":
				a.End.HasPCRC32 = true
				return parseHex(v, &a.End.PCRC32)
			case "crc32":
				a.End.HasCRC32 = true
				return parseHex(v, &a.End.CRC32)
			}
			return true
		}) && a.End.Size >= 0
		a.HasEnd = true
		a.phase = phPost
	}
	if !ok {
		a.fail(ErrMalformed)
	}
}

// parseBegin reads the =ybegin fields. name= runs to the end of the line,
// because names hold spaces and '='; only the fields before it are parsed.
func (a *Article) parseBegin(args []byte) bool {
	i := nameField(args)
	if i < 0 {
		return false
	}
	a.Begin.Name = string(bytes.TrimRight(args[i+len("name="):], " \t"))
	a.Begin.Size = -1
	return parseFields(args[:i], func(k string, v []byte) bool {
		switch k {
		case "part":
			return parseInt(v, &a.Begin.Part)
		case "total":
			return parseInt(v, &a.Begin.Total)
		case "line":
			return parseInt(v, &a.Begin.Line)
		case "size":
			return parseInt(v, &a.Begin.Size)
		}
		return true
	}) && a.Begin.Size >= 0 && a.Begin.Name != ""
}

// nameField returns the index of the first "name=" that starts a field, so a
// key such as "filename=" does not match.
func nameField(args []byte) int {
	for off := 0; ; {
		i := bytes.Index(args[off:], []byte("name="))
		if i < 0 {
			return -1
		}
		i += off
		if i == 0 || args[i-1] == ' ' {
			return i
		}
		off = i + 1
	}
}

func parseFields(b []byte, f func(k string, v []byte) bool) bool {
	for _, kv := range bytes.Fields(b) {
		k, v, ok := bytes.Cut(kv, []byte{'='})
		if !ok || !f(string(k), v) {
			return false
		}
	}
	return true
}

func parseInt[T int | int64](v []byte, dst *T) bool {
	n, err := strconv.ParseInt(string(v), 10, 64)
	*dst = T(n)
	return err == nil && n >= 0
}

func parseHex(v []byte, dst *uint32) bool {
	v = bytes.TrimPrefix(bytes.TrimPrefix(v, []byte("0x")), []byte("0X"))
	n, err := strconv.ParseUint(string(v), 16, 32)
	*dst = uint32(n)
	return err == nil
}
