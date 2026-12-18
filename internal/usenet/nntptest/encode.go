package nntptest

import (
	"bytes"
	"fmt"
	"hash/crc32"
	"strconv"
)

// defaultLineLen is the line length used when Part.LineLen is zero.
const defaultLineLen = 128

// Part describes one article body.
type Part struct {
	Name     string
	FileSize int64
	Part     int
	Total    int
	Begin    int64 // 1-based inclusive, as in =ypart
	End      int64
	Data     []byte
	LineLen  int
	BadCRC   bool
	// FileCRC, if non-nil, is emitted as crc32= in =yend.
	FileCRC *uint32
	// EscapeLeadingDot escapes '.' at the start of a line. When false the
	// dot is left alone so NNTP dot-stuffing is exercised.
	EscapeLeadingDot bool
}

// encodeLines yEnc-encodes data into CRLF-terminated lines (no headers).
func encodeLines(data []byte, lineLen int, escapeLeadingDot bool) []byte {
	if lineLen <= 0 {
		lineLen = defaultLineLen
	}
	out := make([]byte, 0, len(data)+len(data)/lineLen*2+len(data)/50+16)
	col := 0
	for i, b := range data {
		c := b + 42
		esc := false
		switch c {
		case 0, '\n', '\r', '=':
			esc = true
		case '\t', ' ':
			// Escape at line start, and when it would end the line.
			esc = col == 0 || col+1 >= lineLen || i == len(data)-1
		case '.':
			esc = col == 0 && escapeLeadingDot
		}
		if col >= lineLen {
			out = append(out, '\r', '\n')
			col = 0
			// Re-evaluate position-dependent escapes at the new line start.
			switch c {
			case '\t', ' ':
				esc = true
			case '.':
				esc = escapeLeadingDot
			}
		}
		if esc {
			out = append(out, '=', c+64)
			col += 2
		} else {
			out = append(out, c)
			col++
		}
	}
	if col > 0 {
		out = append(out, '\r', '\n')
	}
	return out
}

// EncodeBody builds a complete article body (unstuffed, no terminator).
func EncodeBody(p Part) []byte {
	ll := p.LineLen
	if ll <= 0 {
		ll = defaultLineLen
	}
	multi := p.Total > 1
	var b bytes.Buffer
	b.WriteString("=ybegin ")
	if multi {
		fmt.Fprintf(&b, "part=%d total=%d ", p.Part, p.Total)
	}
	fmt.Fprintf(&b, "line=%d size=%d name=%s\r\n", ll, p.FileSize, p.Name)
	if multi {
		fmt.Fprintf(&b, "=ypart begin=%d end=%d\r\n", p.Begin, p.End)
	}
	b.Write(encodeLines(p.Data, ll, p.EscapeLeadingDot))
	fmt.Fprintf(&b, "=yend size=%d", len(p.Data))
	if multi {
		fmt.Fprintf(&b, " part=%d", p.Part)
	}
	crc := crc32.ChecksumIEEE(p.Data)
	if p.BadCRC {
		crc ^= 0xdeadbeef
	}
	if multi {
		fmt.Fprintf(&b, " pcrc32=%08x", crc)
		if p.FileCRC != nil {
			fmt.Fprintf(&b, " crc32=%08x", *p.FileCRC)
		}
	} else {
		fmt.Fprintf(&b, " crc32=%08x", crc)
	}
	b.WriteString("\r\n")
	return b.Bytes()
}

// dotStuff applies NNTP dot-stuffing and appends the ".\r\n" terminator.
// body is expected to consist of CRLF-terminated lines.
func dotStuff(body []byte) []byte {
	out := make([]byte, 0, len(body)+len(body)/64+8)
	atStart := true
	for _, c := range body {
		if atStart && c == '.' {
			out = append(out, '.')
		}
		out = append(out, c)
		atStart = c == '\n'
	}
	if !atStart {
		out = append(out, '\r', '\n')
	}
	return append(out, '.', '\r', '\n')
}

// Reply builds "<code> 0 <msgid>\r\n" followed by the dot-stuffed body.
func Reply(code int, msgID string, body []byte) []byte {
	if len(msgID) == 0 || msgID[0] != '<' {
		msgID = "<" + msgID + ">"
	}
	head := strconv.Itoa(code) + " 0 " + msgID + "\r\n"
	return append([]byte(head), dotStuff(body)...)
}

// Split cuts data into parts of partSize bytes. Part.FileCRC is set on every
// part to the CRC of the whole file.
func Split(data []byte, partSize int, name string) []Part {
	if partSize <= 0 {
		partSize = 716800
	}
	total := (len(data) + partSize - 1) / partSize
	if total == 0 {
		total = 1
	}
	fc := crc32.ChecksumIEEE(data)
	parts := make([]Part, 0, total)
	for i := 0; i < total; i++ {
		lo := i * partSize
		hi := min(lo+partSize, len(data))
		parts = append(parts, Part{
			Name: name, FileSize: int64(len(data)),
			Part: i + 1, Total: total,
			Begin: int64(lo) + 1, End: int64(hi),
			Data: data[lo:hi], FileCRC: &fc,
		})
	}
	return parts
}
