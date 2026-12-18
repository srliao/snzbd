package article

import "errors"

var (
	// ErrMissing means every provider said "no such article". Timeouts and
	// connection errors never become it.
	ErrMissing = errors.New("article: missing on every provider")
	// ErrNoProvider means no provider is usable (auth failure or backoff).
	ErrNoProvider = errors.New("article: no usable provider")
	ErrClosed     = errors.New("article: pool closed")
)
