package nntptest

import (
	"bytes"
	"errors"
	"hash/crc32"
	"math/rand"
	"testing"
)

func roundTrip(t *testing.T, p Part) []byte {
	t.Helper()
	body := EncodeBody(p)
	st := dotStuff(body)
	got, _, err := decodeBody(st)
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	if !bytes.Equal(got, p.Data) {
		t.Fatalf("round trip mismatch (len %d vs %d)", len(got), len(p.Data))
	}
	return st
}

func TestRoundTripRandom(t *testing.T) {
	rng := rand.New(rand.NewSource(1))
	for _, n := range []int{0, 1, 2, 127, 128, 129, 1000, 716800 - 5, 700 * 1024} {
		d := make([]byte, n)
		rng.Read(d)
		for _, dot := range []bool{false, true} {
			roundTrip(t, Part{Name: "a.bin", FileSize: int64(n), Data: d, EscapeLeadingDot: dot})
			roundTrip(t, Part{Name: "a.bin", FileSize: int64(n) * 2, Part: 1, Total: 2, Begin: 1, End: int64(n), Data: d, LineLen: 64, EscapeLeadingDot: dot})
		}
	}
}

func TestCriticalChars(t *testing.T) {
	var d []byte
	for _, c := range []byte{0, 10, 13, '=', 9, ' ', '.'} {
		d = append(d, c, c-42) // raw value and the value that encodes to c
	}
	rng := rand.New(rand.NewSource(2))
	for i := 0; i < 20000; i++ {
		d = append(d, d[rng.Intn(14)])
	}
	for _, ll := range []int{1, 2, 3, 16, 128} {
		roundTrip(t, Part{Name: "x", FileSize: int64(len(d)), Data: d, LineLen: ll})
	}
}

func TestEncoderRules(t *testing.T) {
	// Every byte is '.'-42, so every line starts with '.'.
	d := bytes.Repeat([]byte{pre('.')}, 1000)
	body := EncodeBody(Part{Name: "x", FileSize: 1000, Data: d})
	st := dotStuff(body)
	if !bytes.Contains(st, []byte("\r\n..")) {
		t.Fatal("no stuffed dot lines")
	}
	roundTrip(t, Part{Name: "x", FileSize: 1000, Data: d})
	if bytes.Contains(dotStuff(EncodeBody(Part{Name: "x", FileSize: 1000, Data: d, EscapeLeadingDot: true})), []byte("\r\n..")) {
		t.Fatal("leading dot not escaped")
	}

	// Lines ending with an escape, and lines exceeding LineLen by one.
	d = bytes.Repeat([]byte{pre('=')}, 1000)
	lines := bytes.Split(encodeLines(d, 128, false), []byte("\r\n"))
	long := 0
	for _, l := range lines[:len(lines)-1] {
		if l[len(l)-2] != '=' {
			t.Fatalf("line does not end with escape: %q", l)
		}
		if len(l) == 129 || len(l) == 128 {
			long++
		}
		if len(l) > 129 {
			t.Fatalf("line too long: %d", len(l))
		}
	}
	if long == 0 {
		t.Fatal("no lines")
	}

	// Space/tab never at line start or end.
	d = bytes.Repeat([]byte{pre(' '), pre('\t')}, 500)
	for _, l := range bytes.Split(encodeLines(d, 16, false), []byte("\r\n")) {
		if len(l) > 0 && (l[0] == ' ' || l[0] == '\t' || l[len(l)-1] == ' ' || l[len(l)-1] == '\t') {
			t.Fatalf("raw ws at edge: %q", l)
		}
	}
	roundTrip(t, Part{Name: "x", FileSize: 1000, Data: d, LineLen: 16})
}

func TestCRCAndHeaders(t *testing.T) {
	d := []byte("hello world")
	fc := uint32(0x12345678)
	p := Part{Name: "my file.bin", FileSize: 100, Part: 2, Total: 3, Begin: 12, End: 22, Data: d, FileCRC: &fc}
	_, hdr, err := decodeBody(dotStuff(EncodeBody(p)))
	if err != nil {
		t.Fatal(err)
	}
	if hdr["ybegin.name"] != "my file.bin" || hdr["ypart.begin"] != "12" || hdr["yend.crc32"] != "12345678" ||
		hdr["yend.pcrc32"] != hexs(crc32.ChecksumIEEE(d)) || hdr["ybegin.total"] != "3" {
		t.Fatalf("hdr %v", hdr)
	}
	p.BadCRC = true
	if _, _, err := decodeBody(dotStuff(EncodeBody(p))); !errors.Is(err, errCRC) {
		t.Fatalf("want errCRC, got %v", err)
	}
	// Single part: no ypart/part=.
	b := EncodeBody(Part{Name: "s", FileSize: 3, Total: 1, Data: []byte("abc")})
	if bytes.Contains(b, []byte("=ypart")) || bytes.Contains(b, []byte("part=")) {
		t.Fatalf("single part has part fields: %q", b)
	}
	if _, _, err := decodeBody(dotStuff(b)); err != nil {
		t.Fatal(err)
	}
}

func hexs(v uint32) string {
	const h = "0123456789abcdef"
	var b [8]byte
	for i := 7; i >= 0; i-- {
		b[i] = h[v&15]
		v >>= 4
	}
	return string(b[:])
}

func TestSplitAndReply(t *testing.T) {
	d := make([]byte, 5<<20)
	rand.New(rand.NewSource(3)).Read(d)
	parts := Split(d, 716800, "big.bin")
	if len(parts) != 8 || parts[7].End != int64(len(d)) || parts[1].Begin != 716801 {
		t.Fatalf("bad split: %d parts", len(parts))
	}
	var all []byte
	for _, p := range parts {
		got, _, err := decodeBody(dotStuff(EncodeBody(p)))
		if err != nil {
			t.Fatal(err)
		}
		all = append(all, got...)
	}
	if !bytes.Equal(all, d) {
		t.Fatal("reassembly mismatch")
	}
	r := Reply(222, "id@x", []byte("a\r\n.b\r\n"))
	if string(r) != "222 0 <id@x>\r\na\r\n..b\r\n.\r\n" {
		t.Fatalf("%q", r)
	}
	if _, _, err := decodeBody([]byte("=ybegin size=1 name=x\r\n")); !errors.Is(err, errNoTerminator) {
		t.Fatal(err)
	}
}

func pre(c byte) byte { return c - 42 }
