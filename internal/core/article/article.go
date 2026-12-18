package article

type Article struct {
	MessageID string
	File      int
	// Offset is the NZB's guess at where the article lands; the yEnc part
	// range in Result is authoritative.
	Offset int64
	Size   int64
}
