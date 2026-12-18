package nntp

import "context"

// BufferPool is a fixed set of n decode buffers of one size. Each is
// allocated on first use, so buffers never needed are never allocated.
type BufferPool struct {
	free chan []byte
	size int
}

func NewBufferPool(n, size int) *BufferPool {
	b := &BufferPool{free: make(chan []byte, n), size: size}
	for range n {
		b.free <- nil
	}
	return b
}

func (b *BufferPool) Get(ctx context.Context) ([]byte, error) {
	select {
	case buf := <-b.free:
		if buf == nil {
			buf = make([]byte, b.size)
		}
		return buf, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (b *BufferPool) Put(buf []byte) { b.free <- buf[:b.size] }

// InUse is how many buffers are out.
func (b *BufferPool) InUse() int { return cap(b.free) - len(b.free) }

func (b *BufferPool) Len() int { return cap(b.free) }
