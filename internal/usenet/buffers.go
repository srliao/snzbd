package usenet

const (
	bufSize = 1 << 20
	// bufMargin buffers beyond one per connection let finished articles wait
	// for their write without stalling the readers.
	bufMargin = 32
	// maxOversize caps the one-off buffer an article larger than bufSize
	// gets, so a lying yEnc header cannot allocate without bound.
	maxOversize = 16 << 20
)
