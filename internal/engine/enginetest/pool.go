// Package enginetest has scripted in-memory fakes of engine.Pool and
// engine.Tools, for engine and httpapi tests.
package enginetest

import (
	"context"
	"encoding/xml"
	"fmt"
	"hash/crc32"
	"io"
	"slices"
	"sync"

	"github.com/srliao/snzbd/internal/core/article"
	"github.com/srliao/snzbd/internal/core/settings"
)

const provider = "enginetest"

type File struct {
	Name string
	Data []byte
}

// Pool serves posted files from memory. Articles can be scripted missing,
// corrupt or stalled.
type Pool struct {
	capacity int

	mu         sync.Mutex
	posts      int
	articles   map[string]*post
	byName     map[string][]string
	noProvider bool
	release    chan struct{}
	fetched    int
	sets       [][]settings.Provider
}

type post struct {
	name    string
	data    []byte
	off     int64
	size    int64
	missing bool
	corrupt bool
	stall   bool
}

func NewPool(capacity int) *Pool {
	return &Pool{capacity: capacity, articles: map[string]*post{}, byName: map[string][]string{}, release: make(chan struct{})}
}

// Post stores files as articles of segSize bytes and returns their NZB.
// Each call posts new Message-IDs, so the same files posted twice are two
// releases.
func (p *Pool) Post(segSize int, files ...File) []byte {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.posts++
	doc := xmlNZB{Xmlns: "http://www.newzbin.com/DTD/2003/nzb"}
	for _, f := range files {
		n := (len(f.Data) + segSize - 1) / segSize
		xf := xmlFile{Poster: provider, Date: 1_700_000_000, Groups: []string{"alt.binaries.test"}}
		xf.Subject = fmt.Sprintf(`"%s" yEnc (1/%d)`, f.Name, n)
		ids := make([]string, n)
		for k := range n {
			off := k * segSize
			end := min(off+segSize, len(f.Data))
			id := fmt.Sprintf("%d.%d.%s@enginetest", p.posts, k+1, f.Name)
			ids[k] = id
			p.articles[id] = &post{name: f.Name, data: f.Data[off:end], off: int64(off), size: int64(len(f.Data))}
			xf.Segments = append(xf.Segments, xmlSegment{Bytes: int64(end - off), Number: k + 1, ID: id})
		}
		p.byName[f.Name] = ids
		doc.Files = append(doc.Files, xf)
	}
	out, err := xml.Marshal(doc)
	if err != nil {
		panic(err)
	}
	return append([]byte(xml.Header), out...)
}

// Missing makes segment seg (from 0) of the last posted file name missing
// on every provider.
func (p *Pool) Missing(name string, seg int) { p.script(name, seg, func(a *post) { a.missing = true }) }

// Corrupt makes the segment arrive with a CRC mismatch.
func (p *Pool) Corrupt(name string, seg int) { p.script(name, seg, func(a *post) { a.corrupt = true }) }

// Stall makes a fetch of the segment block until its context ends or
// Release is called.
func (p *Pool) Stall(name string, seg int) { p.script(name, seg, func(a *post) { a.stall = true }) }

// Release lets every stalled fetch go on.
func (p *Pool) Release() {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, a := range p.articles {
		a.stall = false
	}
	close(p.release)
	p.release = make(chan struct{})
}

// SetNoProvider makes every fetch fail at once with article.ErrNoProvider,
// as when every provider is in backoff.
func (p *Pool) SetNoProvider(on bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.noProvider = on
}

// SetProviders only records providers; the fake serves the same either way.
func (p *Pool) SetProviders(providers []settings.Provider) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.sets = append(p.sets, providers)
}

// ProviderSets is every provider set SetProviders was given, in order.
func (p *Pool) ProviderSets() [][]settings.Provider {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.sets)
}

func (p *Pool) Fetched() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.fetched
}

func (p *Pool) script(name string, seg int, f func(*post)) {
	p.mu.Lock()
	defer p.mu.Unlock()
	ids := p.byName[name]
	if seg < 0 || seg >= len(ids) {
		panic(fmt.Sprintf("enginetest: %s has no segment %d", name, seg))
	}
	f(p.articles[ids[seg]])
}

func (p *Pool) Capacity() int { return p.capacity }

func (p *Pool) Stat(_ context.Context, a article.Article) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	switch art := p.articles[a.MessageID]; {
	case p.noProvider:
		return article.ErrNoProvider
	case art == nil || art.missing:
		return article.ErrMissing
	}
	return nil
}

func (p *Pool) Fetch(ctx context.Context, a article.Article, w io.WriterAt) (article.Result, error) {
	p.mu.Lock()
	art, noProvider, release := p.articles[a.MessageID], p.noProvider, p.release
	stall := art != nil && art.stall
	p.mu.Unlock()
	switch {
	case noProvider:
		return article.Result{}, article.ErrNoProvider
	case art == nil || art.missing:
		return article.Result{Attempts: []article.Attempt{{Provider: provider, Kind: article.KindMissing}}}, article.ErrMissing
	}
	if stall {
		select {
		case <-ctx.Done():
			return article.Result{}, ctx.Err()
		case <-release:
		}
	}
	data := art.data
	crc := crc32.ChecksumIEEE(data)
	res := article.Result{
		Name:        art.name,
		FileSize:    art.size,
		Part:        article.Part{Begin: art.off + 1, End: art.off + int64(len(data))},
		Bytes:       int64(len(data)),
		CRC:         crc,
		ExpectedCRC: crc,
		CRCOK:       true,
		Attempts:    []article.Attempt{{Provider: provider, Kind: article.KindServed}},
	}
	if art.corrupt {
		data = append([]byte(nil), data...)
		data[0] ^= 0xff
		res.CRC, res.CRCOK = crc32.ChecksumIEEE(data), false
	}
	if _, err := w.WriteAt(data, art.off); err != nil {
		return res, fmt.Errorf("enginetest: write %s: %w", a.MessageID, err)
	}
	p.mu.Lock()
	p.fetched++
	p.mu.Unlock()
	return res, nil
}

type xmlNZB struct {
	XMLName xml.Name  `xml:"nzb"`
	Xmlns   string    `xml:"xmlns,attr"`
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
