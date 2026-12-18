package nntptest

import (
	"bufio"
	"bytes"
	"crypto/tls"
	"io"
	"testing"

	"go.uber.org/goleak"
)

func TestMain(m *testing.M) { goleak.VerifyTestMain(m) }

func start(t *testing.T, opts ...Option) *Server {
	t.Helper()
	s, err := New(opts...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

// exchange sends cmds on a new connection and returns everything the server
// writes until it closes the connection.
func exchange(t *testing.T, s *Server, cmds string) string {
	t.Helper()
	conn, err := (&tls.Dialer{Config: &tls.Config{RootCAs: s.RootCAs(), MinVersion: tls.VersionTLS12}}).DialContext(t.Context(), "tcp", s.Addr())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	if _, err := io.WriteString(conn, cmds); err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(conn)
	if err != nil {
		t.Fatal(err)
	}
	return string(got)
}

func TestPipelined(t *testing.T) {
	cs := All()
	a, b := cs[0], cs[len(cs)-1]
	for _, chunk := range []int{0, 7, 1500} {
		s := start(t, WithWriteChunk(chunk, 42))
		s.Add(a.MsgID, a.Body)
		s.Add("<"+b.MsgID+">", b.Body)
		got := exchange(t, s, "BODY <"+a.MsgID+">\r\nBODY <nope@x>\r\nSTAT <"+b.MsgID+">\r\nBODY <"+b.MsgID+">\r\nQUIT\r\n")
		want := "200 nntptest ready\r\n" + string(a.Reply) + "430 no such article\r\n223 0 <" + b.MsgID + ">\r\n" + string(b.Reply) + "205 bye\r\n"
		if got != want {
			t.Fatalf("chunk=%d: reply mismatch (%d vs %d bytes)", chunk, len(got), len(want))
		}
	}
}

func TestAuth(t *testing.T) {
	s := start(t, WithAuth("u", "p"))
	s.Add("a@x", EncodeBody(Part{Name: "a", FileSize: 1, Data: []byte{1}}))
	got := exchange(t, s, "STAT <a@x>\r\nAUTHINFO USER u\r\nAUTHINFO PASS bad\r\nSTAT <a@x>\r\nAUTHINFO USER u\r\nAUTHINFO PASS p\r\nSTAT <a@x>\r\nQUIT\r\n")
	want := "200 nntptest ready\r\n480 authentication required\r\n381 password required\r\n481 authentication failed\r\n480 authentication required\r\n381 password required\r\n281 authentication accepted\r\n223 0 <a@x>\r\n205 bye\r\n"
	if got != want {
		t.Fatalf("got %q", got)
	}
}

func TestMaxConns(t *testing.T) {
	s := start(t, WithMaxConns(1))
	conn, err := (&tls.Dialer{Config: &tls.Config{RootCAs: s.RootCAs(), MinVersion: tls.VersionTLS12}}).DialContext(t.Context(), "tcp", s.Addr())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	if l, _ := bufio.NewReader(conn).ReadString('\n'); l != "200 nntptest ready\r\n" {
		t.Fatalf("first greeting %q", l)
	}
	if got := exchange(t, s, ""); got != "502 too many connections\r\n" {
		t.Fatalf("second greeting %q", got)
	}
}

func TestDrop(t *testing.T) {
	s := start(t)
	c := BadCRC(3, 5000)
	s.Add(c.MsgID, c.Body)
	s.SetFault(c.MsgID, Fault{Drop: true})
	got := exchange(t, s, "BODY <"+c.MsgID+">\r\n")
	if want := "200 nntptest ready\r\n" + string(c.Reply[:len(c.Reply)/2]); got != want {
		t.Fatalf("got %d bytes, want %d", len(got), len(want))
	}
}

func TestAddFile(t *testing.T) {
	s := start(t)
	data := bytes.Repeat([]byte{0, '.', '=', 7}, 3000)
	segs := s.AddFile("f.bin", data, 5000)
	if len(segs) != 3 {
		t.Fatalf("%d segments", len(segs))
	}
	var out []byte
	for _, sg := range segs {
		reply := exchange(t, s, "BODY <"+sg.MsgID+">\r\nQUIT\r\n")
		_, body, _ := bytes.Cut([]byte(reply), []byte("\r\n"))
		_, body, _ = bytes.Cut(body, []byte("\r\n"))
		got, _, err := decodeBody(body[:len(body)-len("205 bye\r\n")])
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, got...)
	}
	if !bytes.Equal(out, data) {
		t.Fatal("file mismatch")
	}
}
