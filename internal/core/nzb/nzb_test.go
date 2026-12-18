package nzb

import (
	"bytes"
	"errors"
	"os"
	"strings"
	"testing"
)

func parseFile(t *testing.T, path string) NZB {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	n, err := Parse(bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func TestParseSample(t *testing.T) {
	n := parseFile(t, "testdata/sample.nzb")
	if len(n.Files) != 2 {
		t.Fatalf("files = %d, want 2 (the empty nfo is dropped)", len(n.Files))
	}
	f := n.Files[0]
	if f.Name != "show.s01e01.mkv" || f.Date != 1702900000 || f.Poster != "poster <poster@example.com>" {
		t.Errorf("file = %+v", f)
	}
	if len(f.Groups) != 2 || f.Groups[1] != "alt.binaries.misc" {
		t.Errorf("groups = %v", f.Groups)
	}
	want := []Segment{
		{Number: 1, Bytes: 768512, MessageID: "part1of2.Ab3@example.com"},
		{Number: 2, Bytes: 739811, MessageID: "part2of2.Ab3@example.com"},
	}
	if len(f.Segments) != 2 || f.Segments[0] != want[0] || f.Segments[1] != want[1] {
		t.Errorf("segments = %+v, want %+v", f.Segments, want)
	}
	if got := n.Files[1].Segments[0].MessageID; got != "part1of1.Cd4@example.com" {
		t.Errorf("angle brackets kept: %q", got)
	}
}

const base = `<?xml version="1.0" encoding="utf-8"?>
<nzb xmlns="http://www.newzbin.com/DTD/2003/nzb">
<file poster="p" date="1" subject="&quot;a.rar&quot; yEnc (1/2)"><groups><group>g</group></groups>
<segments><segment bytes="10" number="1">a1@x</segment><segment bytes="10" number="2">a2@x</segment></segments></file>
<file poster="p" date="1" subject="&quot;a.par2&quot; yEnc (1/1)"><groups><group>g</group></groups>
<segments><segment bytes="5" number="1">p1@x</segment></segments></file>
</nzb>`

func key(t *testing.T, s string) string {
	t.Helper()
	n, err := Parse(strings.NewReader(s))
	if err != nil {
		t.Fatal(err)
	}
	return Key(n)
}

func TestKeyIgnoresPresentation(t *testing.T) {
	want := key(t, base)
	variants := map[string]string{
		"whitespace": `<nzb>
  <file poster="p" date="1" subject="&quot;a.rar&quot; yEnc (1/2)">
    <groups>  <group> g </group> </groups>
    <segments>
      <segment bytes="10" number="1">
         a1@x
      </segment>
      <segment bytes="10" number="2">a2@x</segment>
    </segments>
  </file>
  <file poster="p" date="1" subject="&quot;a.par2&quot; yEnc (1/1)"><groups><group>g</group></groups>
  <segments><segment bytes="5" number="1">p1@x</segment></segments></file>
</nzb>`,
		"metadata": `<nzb><head><meta type="title">Other</meta><meta type="password">pw</meta></head>
<file poster="someone else" date="99" subject="renamed.bin"><groups><group>h</group></groups>
<segments><segment bytes="11" number="1">&lt;a1@x&gt;</segment><segment bytes="12" number="2">a2@x</segment></segments></file>
<file poster="q" date="2" subject="x"><groups><group>g</group></groups>
<segments><segment bytes="5" number="1">p1@x</segment></segments></file></nzb>`,
		"segment and file order": `<nzb>
<file poster="p" date="1" subject="&quot;a.par2&quot;"><groups><group>g</group></groups>
<segments><segment bytes="5" number="1">p1@x</segment></segments></file>
<file poster="p" date="1" subject="&quot;a.rar&quot;"><groups><group>g</group></groups>
<segments><segment bytes="10" number="2">a2@x</segment><segment bytes="10" number="1">a1@x</segment></segments></file></nzb>`,
	}
	for name, v := range variants {
		if got := key(t, v); got != want {
			t.Errorf("%s: key %s, want %s", name, got, want)
		}
	}
	if other := key(t, strings.Replace(base, "a2@x", "a3@x", 1)); other == want {
		t.Error("a different Message-ID gives the same key")
	}
}

func TestParseRejectsMalformed(t *testing.T) {
	cases := map[string]string{
		"empty":            "",
		"whitespace":       "  \n\t ",
		"plain text":       "this is not an nzb",
		"html":             "<html><body>404 Not Found</body></html>",
		"json":             `{"files": []}`,
		"truncated":        base[:len(base)/2],
		"no files":         `<nzb xmlns="http://www.newzbin.com/DTD/2003/nzb"></nzb>`,
		"zero segments":    `<nzb><file subject="a"><groups><group>g</group></groups><segments></segments></file></nzb>`,
		"empty message-id": `<nzb><file subject="a"><segments><segment bytes="1" number="1">  </segment></segments></file></nzb>`,
		"number zero":      `<nzb><file subject="a"><segments><segment bytes="1" number="0">x@y</segment></segments></file></nzb>`,
		"number not int":   `<nzb><file subject="a"><segments><segment bytes="1" number="one">x@y</segment></segments></file></nzb>`,
		"negative bytes":   `<nzb><file subject="a"><segments><segment bytes="-1" number="1">x@y</segment></segments></file></nzb>`,
		"unknown charset":  `<?xml version="1.0" encoding="koi8-r"?><nzb><file subject="a"><segments><segment bytes="1" number="1">x@y</segment></segments></file></nzb>`,
	}
	for name, in := range cases {
		if _, err := Parse(strings.NewReader(in)); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: err = %v, want ErrInvalid", name, err)
		}
	}
}

func TestParseDuplicateSegmentKeepsFirst(t *testing.T) {
	n, err := Parse(strings.NewReader(`<nzb><file subject="a"><segments>
<segment bytes="1" number="1">first@x</segment><segment bytes="2" number="1">second@x</segment>
</segments></file></nzb>`))
	if err != nil {
		t.Fatal(err)
	}
	if s := n.Files[0].Segments; len(s) != 1 || s[0].MessageID != "first@x" {
		t.Errorf("segments = %+v", s)
	}
}

func TestNameFallsBackToSubject(t *testing.T) {
	n, err := Parse(strings.NewReader(`<nzb><file subject=" abc123 yEnc (1/1) "><segments>
<segment bytes="1" number="1">x@y</segment></segments></file></nzb>`))
	if err != nil {
		t.Fatal(err)
	}
	if got := n.Files[0].Name; got != "abc123 yEnc (1/1)" {
		t.Errorf("name = %q", got)
	}
}
