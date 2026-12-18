// Package nzb reads NZB files: the XML shape, its quirks and strict validation.
package nzb

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"
	"unicode/utf8"
)

// ErrInvalid means the input is not a usable NZB.
var ErrInvalid = errors.New("invalid nzb")

type NZB struct {
	Files []File
}

type File struct {
	// Name is the quoted file name from the subject, or the whole subject when it has none.
	Name     string
	Poster   string
	Subject  string
	Date     int64
	Groups   []string
	Segments []Segment
}

type Segment struct {
	Number    int
	Bytes     int64
	MessageID string
}

type xmlNZB struct {
	XMLName xml.Name  `xml:"nzb"`
	Files   []xmlFile `xml:"file"`
}

type xmlFile struct {
	Poster   string       `xml:"poster,attr"`
	Date     int64        `xml:"date,attr"`
	Subject  string       `xml:"subject,attr"`
	Groups   []string     `xml:"groups>group"`
	Segments []xmlSegment `xml:"segments>segment"`
}

type xmlSegment struct {
	Bytes  int64  `xml:"bytes,attr"`
	Number int    `xml:"number,attr"`
	ID     string `xml:",chardata"`
}

// Parse reads and validates an NZB. Files without segments are dropped, segments are
// sorted by number and duplicate numbers keep the first entry. Every failure wraps ErrInvalid.
func Parse(r io.Reader) (NZB, error) {
	d := xml.NewDecoder(r)
	d.CharsetReader = charsetReader
	var x xmlNZB
	if err := d.Decode(&x); err != nil {
		return NZB{}, fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	var n NZB
	for i, xf := range x.Files {
		f, err := toFile(xf)
		if err != nil {
			return NZB{}, fmt.Errorf("%w: file %d: %w", ErrInvalid, i, err)
		}
		if len(f.Segments) > 0 {
			n.Files = append(n.Files, f)
		}
	}
	if len(n.Files) == 0 {
		return NZB{}, fmt.Errorf("%w: no segments", ErrInvalid)
	}
	return n, nil
}

func toFile(xf xmlFile) (File, error) {
	f := File{
		Name:    nameFromSubject(xf.Subject),
		Poster:  xf.Poster,
		Subject: xf.Subject,
		Date:    xf.Date,
	}
	for _, g := range xf.Groups {
		if g = strings.TrimSpace(g); g != "" {
			f.Groups = append(f.Groups, g)
		}
	}
	seen := make(map[int]bool, len(xf.Segments))
	for _, xs := range xf.Segments {
		id := strings.TrimSuffix(strings.TrimPrefix(strings.TrimSpace(xs.ID), "<"), ">")
		switch {
		case id == "":
			return File{}, fmt.Errorf("segment %d: empty message-id", xs.Number)
		case xs.Number < 1:
			return File{}, fmt.Errorf("segment number %d", xs.Number)
		case xs.Bytes < 0:
			return File{}, fmt.Errorf("segment %d: bytes %d", xs.Number, xs.Bytes)
		case seen[xs.Number]:
			continue
		}
		seen[xs.Number] = true
		f.Segments = append(f.Segments, Segment{Number: xs.Number, Bytes: xs.Bytes, MessageID: id})
	}
	sort.SliceStable(f.Segments, func(i, j int) bool { return f.Segments[i].Number < f.Segments[j].Number })
	return f, nil
}

func nameFromSubject(s string) string {
	if _, rest, ok := strings.Cut(s, `"`); ok {
		if name, _, ok := strings.Cut(rest, `"`); ok && name != "" {
			return name
		}
	}
	return strings.TrimSpace(s)
}

// charsetReader decodes the single-byte charsets that NZB indexers declare.
// windows-1252 differs from latin-1 only in 0x80-0x9F, which subjects rarely use.
func charsetReader(label string, in io.Reader) (io.Reader, error) {
	switch strings.ToLower(label) {
	case "us-ascii", "ascii":
		return in, nil
	case "iso-8859-1", "latin1", "latin-1", "windows-1252", "cp1252":
		b, err := io.ReadAll(in)
		if err != nil {
			return nil, err
		}
		out := make([]byte, 0, len(b))
		for _, c := range b {
			out = utf8.AppendRune(out, rune(c))
		}
		return bytes.NewReader(out), nil
	}
	return nil, fmt.Errorf("unsupported charset %q", label)
}
