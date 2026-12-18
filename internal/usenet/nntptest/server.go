// Package nntptest is a scripted fake NNTP provider over real TLS, plus a
// yEnc encoder and fixtures to fill it. Tests script missing articles,
// stalls, dropped connections, 502 at a connection limit and auth failures.
package nntptest

import (
	"bufio"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"hash/crc32"
	"io"
	"math/big"
	mrand "math/rand"
	"net"
	"strings"
	"sync"
	"time"
)

// Fault scripts how the server answers BODY for one message-id.
type Fault struct {
	// Delay holds the reply back. The connection reads nothing else meanwhile.
	Delay time.Duration
	// Drop writes half of the reply and then closes the connection.
	Drop bool
}

type config struct {
	addr             string
	user, pass       string
	maxConns         int
	chunk, chunkSeed int
}

type Option func(*config)

// WithAddr sets the listen address. The default is 127.0.0.1:0.
func WithAddr(addr string) Option { return func(c *config) { c.addr = addr } }

// WithAuth makes BODY and STAT answer 480 until AUTHINFO USER and PASS match.
func WithAuth(user, pass string) Option {
	return func(c *config) { c.user, c.pass = user, pass }
}

// WithMaxConns greets connections over the limit with 502 and closes them.
func WithMaxConns(n int) Option { return func(c *config) { c.maxConns = n } }

// WithWriteChunk writes replies in random chunks of 1..n bytes, each its own
// TLS record, to shake the client's read boundaries.
func WithWriteChunk(n int, seed int64) Option {
	return func(c *config) { c.chunk, c.chunkSeed = n, int(seed) }
}

type Server struct {
	cfg     config
	ln      net.Listener
	certPEM []byte
	roots   *x509.CertPool
	done    chan struct{}

	mu       sync.Mutex
	articles map[string][]byte // message-id without brackets -> 222 reply
	faults   map[string]Fault
	conns    map[net.Conn]struct{}
	closed   bool
	wg       sync.WaitGroup
}

// New starts a TLS server with a fresh self-signed certificate for
// localhost, 127.0.0.1 and ::1.
func New(opts ...Option) (*Server, error) {
	cfg := config{addr: "127.0.0.1:0"}
	for _, o := range opts {
		o(&cfg)
	}
	cert, der, err := selfSigned()
	if err != nil {
		return nil, err
	}
	parsed, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, err
	}
	roots := x509.NewCertPool()
	roots.AddCert(parsed)
	ln, err := tls.Listen("tcp", cfg.addr, &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12})
	if err != nil {
		return nil, err
	}
	s := &Server{
		cfg: cfg, ln: ln, roots: roots, done: make(chan struct{}),
		certPEM:  pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
		articles: map[string][]byte{}, faults: map[string]Fault{}, conns: map[net.Conn]struct{}{},
	}
	s.wg.Add(1)
	go s.accept()
	return s, nil
}

func selfSigned() (tls.Certificate, []byte, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return tls.Certificate{}, nil, err
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "nntptest"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(7 * 24 * time.Hour),
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		IsCA:                  true,
		DNSNames:              []string{"localhost"},
		IPAddresses:           []net.IP{net.IPv4(127, 0, 0, 1), net.IPv6loopback},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		return tls.Certificate{}, nil, err
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}, der, nil
}

// Add serves body, a raw yEnc body without dot-stuffing or terminator, for
// msgID (with or without angle brackets).
func (s *Server) Add(msgID string, body []byte) {
	id := strings.Trim(msgID, "<>")
	reply := Reply(222, id, body)
	s.mu.Lock()
	s.articles[id] = reply
	s.mu.Unlock()
}

// Segment is one served article of a file added with AddFile.
type Segment struct {
	MsgID string
	Bytes int // encoded body size, as an NZB records it
}

// AddFile splits data into yEnc parts of partSize bytes, serves them, and
// returns their segments in part order.
func (s *Server) AddFile(name string, data []byte, partSize int) []Segment {
	key := crc32.ChecksumIEEE([]byte(name))
	var segs []Segment
	for _, p := range Split(data, partSize, name) {
		id := fmt.Sprintf("%08x.%d@nntptest", key, p.Part)
		body := EncodeBody(p)
		s.Add(id, body)
		segs = append(segs, Segment{MsgID: id, Bytes: len(body)})
	}
	return segs
}

// Remove stops serving msgID, so BODY and STAT answer 430.
func (s *Server) Remove(msgID string) {
	s.mu.Lock()
	delete(s.articles, strings.Trim(msgID, "<>"))
	s.mu.Unlock()
}

func (s *Server) SetFault(msgID string, f Fault) {
	s.mu.Lock()
	s.faults[strings.Trim(msgID, "<>")] = f
	s.mu.Unlock()
}

func (s *Server) Addr() string { return s.ln.Addr().String() }

// Conns is how many connections the server holds open, as WithMaxConns
// counts them.
func (s *Server) Conns() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.conns)
}

// RootCAs trusts the server's certificate.
func (s *Server) RootCAs() *x509.CertPool { return s.roots }

// CertPEM is the server's certificate, for clients in another process.
func (s *Server) CertPEM() []byte { return s.certPEM }

// Close stops the listener, drops every connection and waits for them.
func (s *Server) Close() error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	close(s.done)
	for c := range s.conns {
		_ = c.Close()
	}
	s.mu.Unlock()
	err := s.ln.Close()
	s.wg.Wait()
	return err
}

func (s *Server) accept() {
	defer s.wg.Done()
	for {
		c, err := s.ln.Accept()
		if err != nil {
			return
		}
		s.mu.Lock()
		if s.closed {
			s.mu.Unlock()
			_ = c.Close()
			return
		}
		full := s.cfg.maxConns > 0 && len(s.conns) >= s.cfg.maxConns
		s.conns[c] = struct{}{}
		s.wg.Add(1)
		s.mu.Unlock()
		go s.serve(c, full)
	}
}

func (s *Server) serve(c net.Conn, full bool) {
	defer s.wg.Done()
	defer func() {
		_ = c.Close()
		s.mu.Lock()
		delete(s.conns, c)
		s.mu.Unlock()
	}()
	var w io.Writer = c
	if s.cfg.chunk > 0 {
		w = &chunkWriter{w: c, max: s.cfg.chunk, rng: mrand.New(mrand.NewSource(int64(s.cfg.chunkSeed)))}
	}
	bw := bufio.NewWriterSize(w, 1<<20)
	br := bufio.NewReader(c)
	if full {
		_, _ = bw.WriteString("502 too many connections\r\n")
		_ = bw.Flush()
		return
	}
	_, _ = bw.WriteString("200 nntptest ready\r\n")
	if bw.Flush() != nil {
		return
	}
	authed := s.cfg.user == ""
	var user string
	for {
		line, err := br.ReadString('\n')
		if err != nil {
			return
		}
		cmd, arg, _ := strings.Cut(strings.TrimRight(line, "\r\n"), " ")
		id := strings.Trim(strings.TrimSpace(arg), "<>")
		switch cmd = strings.ToUpper(cmd); {
		case cmd == "AUTHINFO":
			sub, val, _ := strings.Cut(arg, " ")
			switch strings.ToUpper(sub) {
			case "USER":
				user = val
				_, _ = bw.WriteString("381 password required\r\n")
			case "PASS":
				if authed = user == s.cfg.user && val == s.cfg.pass; authed {
					_, _ = bw.WriteString("281 authentication accepted\r\n")
				} else {
					_, _ = bw.WriteString("481 authentication failed\r\n")
				}
			default:
				_, _ = bw.WriteString("501 syntax error\r\n")
			}
		case (cmd == "BODY" || cmd == "STAT") && !authed:
			_, _ = bw.WriteString("480 authentication required\r\n")
		case cmd == "BODY":
			if !s.body(bw, id) {
				return
			}
		case cmd == "STAT":
			s.mu.Lock()
			_, ok := s.articles[id]
			s.mu.Unlock()
			if ok {
				_, _ = bw.WriteString("223 0 <" + id + ">\r\n")
			} else {
				_, _ = bw.WriteString("430 no such article\r\n")
			}
		case cmd == "QUIT":
			_, _ = bw.WriteString("205 bye\r\n")
			_ = bw.Flush()
			return
		default:
			_, _ = bw.WriteString("500 unknown command\r\n")
		}
		if br.Buffered() == 0 && bw.Flush() != nil {
			return
		}
	}
}

// body writes the BODY reply for id and reports whether the connection
// stays open.
func (s *Server) body(bw *bufio.Writer, id string) bool {
	s.mu.Lock()
	reply, ok := s.articles[id]
	f := s.faults[id]
	s.mu.Unlock()
	if !ok {
		_, _ = bw.WriteString("430 no such article\r\n")
		return true
	}
	if f.Delay > 0 {
		if bw.Flush() != nil {
			return false
		}
		select {
		case <-time.After(f.Delay):
		case <-s.done:
			return false
		}
	}
	if f.Drop {
		_, _ = bw.Write(reply[:len(reply)/2])
		_ = bw.Flush()
		return false
	}
	_, _ = bw.Write(reply)
	return true
}

type chunkWriter struct {
	w   io.Writer
	max int
	rng *mrand.Rand
}

func (c *chunkWriter) Write(p []byte) (int, error) {
	n := 0
	for len(p) > 0 {
		k := min(1+c.rng.Intn(c.max), len(p))
		m, err := c.w.Write(p[:k])
		n += m
		if err != nil {
			return n, err
		}
		p = p[k:]
	}
	return n, nil
}
