package nntptest

import (
	"bytes"
	"errors"
	"hash/crc32"
	"testing"
)

func decodeReply(c Case) ([]byte, map[string]string, error) {
	i := bytes.Index(c.Reply, []byte("\r\n")) + 2
	return decodeBody(c.Reply[i:])
}

func TestAll(t *testing.T) {
	for _, c := range All() {
		t.Run(c.Name, func(t *testing.T) {
			if !bytes.HasPrefix(c.Reply, []byte("222 0 <"+c.MsgID+">\r\n")) || !bytes.HasSuffix(c.Reply, []byte("\r\n.\r\n")) {
				t.Fatal("bad reply framing")
			}
			got, h, err := decodeReply(c)
			switch {
			case c.Truncated:
				if !errors.Is(err, errNoYEnd) {
					t.Fatalf("want errNoYEnd, got %v", err)
				}
			case c.BadCRC:
				if !errors.Is(err, errCRC) {
					t.Fatalf("want errCRC, got %v", err)
				}
			case err != nil:
				t.Fatal(err)
			}
			if !bytes.Equal(got, c.Data) {
				t.Fatal("data mismatch")
			}
			if crc32.ChecksumIEEE(c.Data) != c.CRC {
				t.Fatal("crc field wrong")
			}
			if h["ybegin.name"] != c.Header["name"] || h["ybegin.size"] != c.Header["size"] {
				t.Fatalf("hdr %v vs %v", h, c.Header)
			}
		})
	}
}

func TestShapes(t *testing.T) {
	d := DotHeavy(1, 20000)
	n := bytes.Count(d.Reply, []byte("\r\n.."))
	if n < 100 {
		t.Fatalf("only %d stuffed lines", n)
	}
	if !bytes.Contains(d.Reply, []byte("\r\n..")) || bytes.Index(d.Reply, []byte("\r\n.."))-bytes.Index(d.Reply, []byte("=ybegin")) > 80 {
		t.Fatal("first body line not dot-stuffed")
	}
	e := EscapeAtEOL(2, 20000)
	lines := bytes.Split(e.Body, []byte("\r\n"))
	esc := 0
	for _, l := range lines[1 : len(lines)-2] {
		if len(l) >= 2 && l[len(l)-2] == '=' {
			esc++
		}
	}
	if esc < len(lines)/2 {
		t.Fatalf("only %d/%d lines end in escape", esc, len(lines))
	}
	f := MultiPart(6, 5<<20, 716800)
	if len(f.Articles) != 8 || crc32.ChecksumIEEE(f.Data) != f.CRC {
		t.Fatal("multipart")
	}
	var all []byte
	for _, c := range f.Articles {
		all = append(all, c.Data...)
	}
	if !bytes.Equal(all, f.Data) {
		t.Fatal("parts don't reassemble")
	}
}
