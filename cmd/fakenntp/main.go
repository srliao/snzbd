// Command fakenntp serves every file in a directory as yEnc articles over
// TLS, for development and Playwright. Next to each data file it writes
// <name>.nzb listing the served message-ids.
package main

import (
	"context"
	"encoding/xml"
	"flag"
	"fmt"
	"log"
	"math/rand"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/srliao/snzbd/internal/usenet/nntptest"
)

func main() {
	if err := run(); err != nil {
		log.Fatal(err)
	}
}

func run() error {
	dir := flag.String("dir", "", "directory of data files to serve (required)")
	addr := flag.String("listen", "127.0.0.1:0", "listen address")
	part := flag.Int("part", 716800, "decoded bytes per article")
	ca := flag.String("ca", "", "write the server certificate (PEM) here, for clients to trust")
	user := flag.String("user", "", "require AUTHINFO with this user")
	pass := flag.String("pass", "", "password for -user")
	maxConns := flag.Int("max-conns", 0, "answer 502 above this many connections (0: no limit)")
	missing := flag.Float64("missing", 0, "answer 430 for this fraction of articles, chosen by -seed")
	seed := flag.Int64("seed", 1, "seed for -missing")
	flag.Parse()
	if *dir == "" {
		return fmt.Errorf("-dir is required")
	}
	opts := []nntptest.Option{nntptest.WithAddr(*addr), nntptest.WithMaxConns(*maxConns)}
	if *user != "" {
		opts = append(opts, nntptest.WithAuth(*user, *pass))
	}
	s, err := nntptest.New(opts...)
	if err != nil {
		return err
	}
	defer func() { _ = s.Close() }()
	if *ca != "" {
		if err := os.WriteFile(*ca, s.CertPEM(), 0o644); err != nil {
			return err
		}
	}
	n, err := serveDir(s, *dir, *part, *missing, rand.New(rand.NewSource(*seed)))
	if err != nil {
		return err
	}
	log.Printf("serving %d files from %s on %s", n, *dir, s.Addr())
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	<-ctx.Done()
	return nil
}

func serveDir(s *nntptest.Server, dir string, partSize int, missing float64, rng *rand.Rand) (int, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return 0, err
	}
	n := 0
	for _, e := range entries {
		if !e.Type().IsRegular() || strings.HasSuffix(e.Name(), ".nzb") || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		data, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			return n, err
		}
		segs := s.AddFile(e.Name(), data, partSize)
		for _, sg := range segs {
			if rng.Float64() < missing {
				s.Remove(sg.MsgID)
			}
		}
		if err := writeNZB(filepath.Join(dir, e.Name()+".nzb"), e.Name(), segs); err != nil {
			return n, err
		}
		n++
	}
	return n, nil
}

type nzbSegment struct {
	Bytes  int    `xml:"bytes,attr"`
	Number int    `xml:"number,attr"`
	ID     string `xml:",chardata"`
}

type nzbFile struct {
	Poster   string       `xml:"poster,attr"`
	Date     int64        `xml:"date,attr"`
	Subject  string       `xml:"subject,attr"`
	Groups   []string     `xml:"groups>group"`
	Segments []nzbSegment `xml:"segments>segment"`
}

type nzbDoc struct {
	XMLName xml.Name  `xml:"http://www.newzbin.com/DTD/2003/nzb nzb"`
	Files   []nzbFile `xml:"file"`
}

func writeNZB(path, name string, segs []nntptest.Segment) error {
	f := nzbFile{
		Poster:  "fakenntp <fakenntp@localhost>",
		Date:    1700000000,
		Subject: fmt.Sprintf("%q yEnc (1/%d)", name, len(segs)),
		Groups:  []string{"alt.binaries.test"},
	}
	for i, sg := range segs {
		f.Segments = append(f.Segments, nzbSegment{Bytes: sg.Bytes, Number: i + 1, ID: sg.MsgID})
	}
	out, err := xml.MarshalIndent(nzbDoc{Files: []nzbFile{f}}, "", " ")
	if err != nil {
		return err
	}
	doc := xml.Header + `<!DOCTYPE nzb PUBLIC "-//newzBin//DTD NZB 1.1//EN" "http://www.newzbin.com/DTD/nzb/nzb-1.1.dtd">` + "\n" + string(out) + "\n"
	return os.WriteFile(path, []byte(doc), 0o644)
}
