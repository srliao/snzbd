// Package article is the vocabulary of one article fetch, shared by both
// sides of the pool seam.
package article

// Article is one fetch request.
type Article struct {
	MessageID string
	File      int
	// Offset is the NZB's guess at where the article lands; the yEnc part
	// range in Result is authoritative.
	Offset int64
	Size   int64
}
