// Live driver for the wire PR, run by hand: fetches every segment of an NZB
// through nntp.Conn and writes the decoded parts at their offsets.
package main

import (
	"context"
	"crypto/x509"
	"encoding/xml"
	"flag"
	"log"
	"os"
	"sync"

	"github.com/srliao/snzbd/internal/usenet/internal/nntp"
	"github.com/srliao/snzbd/internal/usenet/internal/yenc"
)

type bufs chan []byte

func (b bufs) Get(ctx context.Context) ([]byte, error) {
	select {
	case x := <-b:
		return x, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}
func (b bufs) Put(x []byte) { b <- x[:cap(x)] }

func main() {
	nzbPath := flag.String("nzb", "", "")
	addr := flag.String("addr", "", "")
	ca := flag.String("ca", "", "")
	out := flag.String("out", "", "")
	depth := flag.Int("depth", 4, "")
	flag.Parse()
	var doc struct {
		Files []struct {
			Segments []struct {
				ID string `xml:",chardata"`
			} `xml:"segments>segment"`
		} `xml:"file"`
	}
	raw, err := os.ReadFile(*nzbPath)
	must(err)
	must(xml.Unmarshal(raw, &doc))
	pem, err := os.ReadFile(*ca)
	must(err)
	roots := x509.NewCertPool()
	roots.AppendCertsFromPEM(pem)
	b := make(bufs, *depth+1)
	for range cap(b) {
		b <- make([]byte, 1<<20)
	}
	c, err := nntp.Dial(context.Background(), *addr, b, nntp.WithDepth(*depth), nntp.WithRootCAs(roots))
	must(err)
	defer c.Close()
	f, err := os.Create(*out)
	must(err)
	var wg sync.WaitGroup
	var bytes int64
	var mu sync.Mutex
	segs := doc.Files[0].Segments
	for _, s := range segs {
		wg.Go(func() {
			body, err := c.Body(context.Background(), s.ID)
			must(err)
			defer body.Release()
			if body.Check() != yenc.CRCMatch {
				log.Fatalf("%s: CRC %v", s.ID, body.Check())
			}
			_, err = f.WriteAt(body.Data, body.Part.Begin-1)
			must(err)
			mu.Lock()
			bytes += int64(len(body.Data))
			mu.Unlock()
		})
	}
	wg.Wait()
	must(f.Close())
	log.Printf("fetched %d segments, %d bytes, all CRCs match", len(segs), bytes)
}

func must(err error) {
	if err != nil {
		log.Fatal(err)
	}
}
