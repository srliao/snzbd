package yenc

import (
	"bytes"
	"errors"
	"fmt"
	"hash/crc32"
	"math/rand/v2"
	"testing"

	"github.com/srliao/rapidyenc"
)

// encodeBody is a minimal yEnc line encoder. Unless escDot is set it leaves
// '.' at line start unescaped so the NNTP layer has to dot-stuff it.
func encodeBody(data []byte, lineLen int, escDot bool) []byte {
	var out []byte
	col := 0
	for i, b := range data {
		c := b + 42
		last := col+1 >= lineLen || i == len(data)-1
		esc := c == 0 || c == '\n' || c == '\r' || c == '=' ||
			((col == 0 || last) && (c == '\t' || c == ' ')) ||
			(col == 0 && escDot && c == '.')
		if esc {
			out = append(out, '=', c+64)
			col += 2
		} else {
			out = append(out, c)
			col++
		}
		if col >= lineLen && i != len(data)-1 {
			out = append(out, '\r', '\n')
			col = 0
		}
	}
	return append(out, '\r', '\n')
}

// dotStuff applies NNTP dot-stuffing to CRLF-terminated lines.
func dotStuff(b []byte) []byte {
	var out []byte
	for len(b) > 0 {
		i := bytes.Index(b, []byte("\r\n")) + 2
		if b[0] == '.' {
			out = append(out, '.')
		}
		out = append(out, b[:i]...)
		b = b[i:]
	}
	return out
}

type artOpts struct {
	lineLen   int
	escDot    bool
	multipart bool
	preamble  string
}

// buildArticle returns a dot-stuffed BODY reply (without status line) ending in "\r\n.\r\n".
func buildArticle(data []byte, o artOpts) []byte {
	if o.lineLen == 0 {
		o.lineLen = 128
	}
	var s []byte
	s = append(s, o.preamble...)
	crc := crc32.ChecksumIEEE(data)
	if o.multipart {
		s = fmt.Appendf(s, "=ybegin part=2 total=3 line=%d size=%d name=my file=x.bin\r\n", o.lineLen, 3*len(data))
		s = fmt.Appendf(s, "=ypart begin=%d end=%d\r\n", len(data)+1, 2*len(data))
		s = append(s, encodeBody(data, o.lineLen, o.escDot)...)
		s = fmt.Appendf(s, "=yend size=%d part=2 pcrc32=%08x crc32=deadbeef\r\n", len(data), crc)
	} else {
		s = fmt.Appendf(s, "=ybegin line=%d size=%d name=single.bin\r\n", o.lineLen, len(data))
		s = append(s, encodeBody(data, o.lineLen, o.escDot)...)
		s = fmt.Appendf(s, "=yend size=%d crc32=%08x\r\n", len(data), crc)
	}
	return append(dotStuff(s), ".\r\n"...)
}

const nextReply = "222 0 <next@x> body\r\n"

// feedChunks feeds art+nextReply in chunks given by sizes (cycled) and returns
// decoded output and bytes consumed. If inPlace, each chunk is decoded in its own buffer.
func feedChunks(t testing.TB, a *Article, in []byte, sizes []int, inPlace bool) ([]byte, int, error) {
	t.Helper()
	var out []byte
	pos := 0
	for k := 0; pos < len(in); k++ {
		n := min(sizes[k%len(sizes)], len(in)-pos)
		buf := append([]byte(nil), in[pos:pos+n]...)
		dst := buf
		if !inPlace {
			dst = make([]byte, n)
		}
		nd, ns, done, err := a.Feed(dst, buf)
		out = append(out, dst[:nd]...)
		pos += ns
		if done {
			return out, pos, err
		}
		if ns != n {
			t.Fatalf("not done but consumed %d of %d", ns, n)
		}
	}
	t.Fatalf("article never finished")
	return nil, 0, nil
}

func checkArticle(t *testing.T, a *Article, data, out []byte, consumed, artLen int, err error) {
	t.Helper()
	if err != nil {
		t.Fatalf("err %v", err)
	}
	if consumed != artLen {
		t.Fatalf("consumed %d want %d", consumed, artLen)
	}
	if !bytes.Equal(out, data) {
		i := 0
		for i < len(out) && i < len(data) && out[i] == data[i] {
			i++
		}
		t.Fatalf("decoded mismatch: len %d want %d, first diff at %d", len(out), len(data), i)
	}
	want := crc32.ChecksumIEEE(data)
	if exp, ok := a.ExpectedCRC(); !ok || exp != want || a.CRC != want {
		t.Fatalf("crc got %08x expected %08x(%v) want %08x", a.CRC, exp, ok, want)
	}
	if a.Size != int64(len(data)) || a.End.Size != int64(len(data)) {
		t.Fatalf("size %d / %d want %d", a.Size, a.End.Size, len(data))
	}
}

// tricky returns data heavy in bytes that encode to special characters.
func tricky(n int, seed uint64) []byte {
	var specials []byte
	for _, c := range []byte{0, '\n', '\r', '=', '.', '\t', ' ', 'y', 255} {
		specials = append(specials, raw(c))
	}
	r := rand.New(rand.NewPCG(seed, 1))
	b := make([]byte, n)
	for i := range b {
		if r.IntN(2) == 0 {
			b[i] = specials[r.IntN(len(specials))]
		} else {
			b[i] = byte(r.Uint32())
		}
	}
	return b
}

// raw returns the byte whose yEnc encoding (before escaping) is c.
func raw(c byte) byte { return c - 42 }

func randBytes(n int, seed uint64) []byte {
	r := rand.New(rand.NewPCG(seed, 2))
	b := make([]byte, n)
	for i := range b {
		b[i] = byte(r.Uint32())
	}
	return b
}

func TestArticleVariants(t *testing.T) {
	cases := []struct {
		name string
		data []byte
		o    artOpts
	}{
		{"random", randBytes(50000, 1), artOpts{}},
		{"tricky", tricky(50000, 2), artOpts{multipart: true}},
		{"tricky-escdot", tricky(5000, 3), artOpts{escDot: true}},
		{"dots-line1", bytes.Repeat([]byte{raw('.')}, 500), artOpts{lineLen: 1}},
		{"dots-line2", bytes.Repeat([]byte{raw('.')}, 501), artOpts{lineLen: 2, multipart: true}},
		{"line3", tricky(3000, 4), artOpts{lineLen: 3}},
		{"preamble", tricky(3000, 5), artOpts{preamble: "hello\r\n..dotted\r\n\r\n"}},
		{"empty", nil, artOpts{}},
		{"one", []byte{raw('.')}, artOpts{}},
	}
	sizes := [][]int{{1 << 30}, {1}, {2}, {3}, {7, 1, 64, 3}, {4096}, {65, 33, 17}}
	for _, c := range cases {
		art := buildArticle(c.data, c.o)
		in := append(append([]byte(nil), art...), nextReply...)
		for _, sz := range sizes {
			for _, inPlace := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/%v/inplace=%v", c.name, sz, inPlace), func(t *testing.T) {
					var a Article
					out, n, err := feedChunks(t, &a, in, sz, inPlace)
					checkArticle(t, &a, c.data, out, n, len(art), err)
					if c.o.multipart {
						if a.Begin.Part != 2 || a.Begin.Total != 3 || a.Begin.Name != "my file=x.bin" ||
							!a.HasPart || a.Part.Begin != int64(len(c.data))+1 || a.Part.End != 2*int64(len(c.data)) ||
							a.End.Part != 2 || a.End.CRC32 != 0xdeadbeef {
							t.Fatalf("headers %+v %+v %+v", a.Begin, a.Part, a.End)
						}
					} else if a.Begin.Name != "single.bin" || a.Begin.Line != c.o.lineLen && c.o.lineLen != 0 || a.HasPart {
						t.Fatalf("headers %+v %+v", a.Begin, a.Part)
					}
				})
			}
		}
	}
}

// TestEverySplit feeds a small article in two pieces at every possible split point.
func TestEverySplit(t *testing.T) {
	data := tricky(400, 9)
	data[0] = raw('.') // first body line starts with a dot
	art := buildArticle(data, artOpts{lineLen: 16, multipart: true})
	in := append(append([]byte(nil), art...), nextReply...)
	for split := 1; split < len(in); split++ {
		for _, inPlace := range []bool{false, true} {
			var a Article
			out, n, err := feedChunks(t, &a, in, []int{split, 1 << 30}, inPlace)
			if err != nil || n != len(art) || !bytes.Equal(out, data) || a.CRC != crc32.ChecksumIEEE(data) {
				t.Fatalf("split %d inPlace %v: err %v n %d/%d eq %v", split, inPlace, err, n, len(art), bytes.Equal(out, data))
			}
		}
	}
}

func TestLargeRandomChunks(t *testing.T) {
	data := randBytes(700_000, 11)
	art := buildArticle(data, artOpts{multipart: true})
	in := append(append([]byte(nil), art...), nextReply...)
	r := rand.New(rand.NewPCG(3, 3))
	for i := 0; i < 20; i++ {
		sizes := make([]int, 50)
		for j := range sizes {
			sizes[j] = 1 + r.IntN(70000)
		}
		var a Article
		out, n, err := feedChunks(t, &a, in, sizes, i%2 == 0)
		checkArticle(t, &a, data, out, n, len(art), err)
	}
}

func TestErrors(t *testing.T) {
	data := tricky(1000, 12)
	good := buildArticle(data, artOpts{})
	noEnd := good[:bytes.LastIndex(good, []byte("=yend"))]
	noEnd = append(append([]byte(nil), noEnd...), ".\r\n"...)
	cases := []struct {
		name string
		art  string
		want error
	}{
		{"truncated", string(noEnd), ErrMissingEnd},
		{"no-begin", "just text\r\n.\r\n", ErrMissingBegin},
		{"empty-body", ".\r\n", ErrMissingBegin},
		{"no-name", "=ybegin line=128 size=3\r\nabc\r\n=yend size=3\r\n.\r\n", ErrMalformed},
		{"bad-size", "=ybegin line=128 size=x name=a\r\nabc\r\n=yend size=3\r\n.\r\n", ErrMalformed},
		{"bad-part", "=ybegin part=1 line=128 size=3 name=a\r\n=ypart begin=1\r\nabc\r\n=yend size=3\r\n.\r\n", ErrMalformed},
		{"bad-crc", "=ybegin line=128 size=3 name=a\r\nabc\r\n=yend size=3 crc32=xyz\r\n.\r\n", ErrMalformed},
		{"unknown-y", "=ybegin line=128 size=3 name=a\r\n=yfoo\r\nabc\r\n=yend size=3\r\n.\r\n", ErrMalformed},
		{"long-line", "=ybegin size=3 name=" + string(bytes.Repeat([]byte("a"), 5000)) + "\r\nabc\r\n=yend size=3\r\n.\r\n", ErrMalformed},
	}
	for _, c := range cases {
		for _, sz := range [][]int{{1 << 30}, {1}} {
			t.Run(fmt.Sprintf("%s/%v", c.name, sz), func(t *testing.T) {
				in := []byte(c.art + nextReply)
				var a Article
				_, n, err := feedChunks(t, &a, in, sz, false)
				if !errors.Is(err, c.want) {
					t.Fatalf("err %v want %v", err, c.want)
				}
				if n != len(c.art) {
					t.Fatalf("consumed %d want %d", n, len(c.art))
				}
			})
		}
	}
}

func TestCRCCheck(t *testing.T) {
	body := string(encodeBody([]byte("abc"), 128, false))
	good := fmt.Sprintf("%08x", crc32.ChecksumIEEE([]byte("abc")))
	cases := []struct {
		name, begin, end string
		want             CRCCheck
	}{
		{"single-match", "line=128 size=3 name=a", "size=3 crc32=" + good, CRCMatch},
		{"single-mismatch", "line=128 size=3 name=a", "size=3 crc32=00000001", CRCMismatch},
		{"single-none", "line=128 size=3 name=a", "size=3", CRCAbsent},
		{"multi-pcrc-match", "part=1 total=2 line=128 size=6 name=a", "size=3 part=1 pcrc32=" + good + " crc32=00000001", CRCMatch},
		{"multi-pcrc-mismatch", "part=1 total=2 line=128 size=6 name=a", "size=3 part=1 pcrc32=00000001", CRCMismatch},
		{"multi-file-crc-only", "part=1 total=2 line=128 size=6 name=a", "size=3 part=1 crc32=00000001", CRCAbsent},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			art := []byte("=ybegin " + c.begin + "\r\n" + body + "=yend " + c.end + "\r\n.\r\n")
			var a Article
			out, _, err := feedChunks(t, &a, art, []int{1 << 30}, false)
			if err != nil || string(out) != "abc" {
				t.Fatalf("err %v out %q", err, out)
			}
			if got := a.Check(); got != c.want {
				t.Fatalf("Check %v want %v", got, c.want)
			}
		})
	}
}

func TestBeginName(t *testing.T) {
	cases := []struct{ line, name string }{
		{"line=128 size=3 name=a b=c.bin", "a b=c.bin"},
		{"line=128 size=3 name=trailing.bin  ", "trailing.bin"},
		{"line=128 size=3 filename=x name=real.bin", "real.bin"},
	}
	for _, c := range cases {
		art := []byte("=ybegin " + c.line + "\r\n" + string(encodeBody([]byte("abc"), 128, false)) + "=yend size=3\r\n.\r\n")
		var a Article
		if _, _, err := feedChunks(t, &a, art, []int{1 << 30}, false); err != nil || a.Begin.Name != c.name || a.Begin.Size != 3 {
			t.Fatalf("%q: err %v name %q size %d", c.line, err, a.Begin.Name, a.Begin.Size)
		}
	}
}

// TestArticleReset abandons an article mid-body, then reuses the Article for
// the next one, as a connection does after a cancelled read.
func TestArticleReset(t *testing.T) {
	first := buildArticle(tricky(3000, 13), artOpts{multipart: true})
	half := first[:len(first)/2]
	var a Article
	if _, n, done, _ := a.Feed(make([]byte, len(half)), half); done || n != len(half) {
		t.Fatalf("half an article: done %v n %d", done, n)
	}
	a.Reset()
	data := tricky(2000, 14)
	second := buildArticle(data, artOpts{})
	out, n, err := feedChunks(t, &a, append(second, nextReply...), []int{7, 300}, true)
	checkArticle(t, &a, data, out, n, len(second), err)
}

// TestDanglingEscape checks that a line ending in a bare '=' (invalid, but seen
// from broken encoders) decodes the same regardless of chunking, i.e. SIMD and
// scalar paths agree, and does not desync line/terminator handling.
func TestDanglingEscape(t *testing.T) {
	body := bytes.Repeat([]byte("abcdefgh=\r\n..ijk=J\r\n"), 50)
	art := []byte("=ybegin line=128 size=1 name=a\r\n" + string(body) + "=yend size=1\r\n.\r\n" + nextReply)
	var ref []byte
	for _, sz := range [][]int{{1 << 30}, {1}, {5}, {64}} {
		var a Article
		out, n, err := feedChunks(t, &a, art, sz, true)
		if err != nil || n != len(art)-len(nextReply) {
			t.Fatalf("%v: err %v n %d", sz, err, n)
		}
		if ref == nil {
			ref = out
		} else if !bytes.Equal(out, ref) {
			t.Fatalf("%v: output differs from whole-buffer decode", sz)
		}
	}
}

// TestDecoderReset covers the fork's Decoder.Reset: after it, the decoder is
// at a line start, so ".." is dot-stuffing and ".\r\n" ends the article.
func TestDecoderReset(t *testing.T) {
	dst := make([]byte, 64)
	var d rapidyenc.Decoder
	if _, _, end := d.Decode(dst, []byte("ab")); end != rapidyenc.EndNone {
		t.Fatalf("end %v", end)
	}
	if nd, _, _ := d.Decode(dst, []byte("..c")); nd != 3 {
		t.Fatalf("mid-line: decoded %d bytes, want 3", nd)
	}
	d.Reset()
	if nd, _, _ := d.Decode(dst, []byte("..c")); nd != 2 || dst[0] != raw('.') || dst[1] != raw('c') {
		t.Fatalf("after Reset: %q", dst[:nd])
	}
	d.Reset()
	in := []byte(".\r\nNEXT")
	if nd, ns, end := d.Decode(dst, in); end != rapidyenc.EndArticle || nd != 0 || string(in[ns:]) != "NEXT" {
		t.Fatalf("terminator after Reset: end %v nd %d rest %q", end, nd, in[ns:])
	}
}

func BenchmarkArticleFeed(b *testing.B) {
	data := randBytes(700_000, 1)
	art := buildArticle(data, artOpts{multipart: true})
	dst := make([]byte, len(art))
	b.SetBytes(int64(len(data)))
	var a Article
	for b.Loop() {
		a.Reset()
		for off := 0; ; {
			end := min(off+16384, len(art))
			_, n, done, err := a.Feed(dst, art[off:end])
			if err != nil {
				b.Fatal(err)
			}
			off += n
			if done {
				break
			}
		}
	}
}
