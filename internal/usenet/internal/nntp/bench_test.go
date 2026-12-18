package nntp

import (
	"context"
	"fmt"
	"io"
	"runtime"
	"sync"
	"testing"

	"github.com/srliao/snzbd/internal/usenet/nntptest"
)

type discardWriter struct{}

func (discardWriter) WriteAt(p []byte, _ int64) (int, error) { return len(p), nil }

// BenchmarkFetch is the prototype's usenet Fetch benchmark on Conn: a 5 MiB
// file in 8 parts, every part in flight, each decoded on the reader and
// written through an io.WriterAt. With procs=1 the in-process TLS server
// shares the one P.
func BenchmarkFetch(b *testing.B) {
	file := nntptest.MultiPart(6, 5<<20, 716800)
	s := server(b, file.Articles)
	for _, procs := range []int{runtime.GOMAXPROCS(0), 1} {
		for _, depth := range []int{1, 4, 8} {
			b.Run(fmt.Sprintf("procs=%d/depth=%d", procs, depth), func(b *testing.B) {
				defer runtime.GOMAXPROCS(runtime.GOMAXPROCS(procs))
				c := dial(b, s, newBufs(depth+1, 1<<20), WithDepth(depth))
				b.SetBytes(int64(len(file.Data)))
				var w io.WriterAt = discardWriter{}
				var wg sync.WaitGroup
				for b.Loop() {
					for _, k := range file.Articles {
						wg.Go(func() {
							body, err := c.Body(context.Background(), k.MsgID)
							if err != nil {
								b.Error(err)
								return
							}
							if _, err := w.WriteAt(body.Data, body.Part.Begin-1); err != nil {
								b.Error(err)
							}
							body.Release()
						})
					}
					wg.Wait()
				}
			})
		}
	}
}
