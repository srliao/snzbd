package nntp

import (
	"errors"
	"strconv"
)

var (
	// ErrNoSuchArticle: the provider answered and does not have the article.
	ErrNoSuchArticle = errors.New("nntp: no such article")
	// ErrAuth: the provider refused the credentials or wants some.
	ErrAuth = errors.New("nntp: authentication refused")
	// ErrUnavailable: the provider will not serve this connection now, such
	// as 502 at its connection limit.
	ErrUnavailable = errors.New("nntp: service unavailable")
	// ErrTooLarge: the decoded article did not fit the buffer. The rest was
	// drained, so the connection stays usable.
	ErrTooLarge = errors.New("nntp: decoded article exceeds buffer")
	// ErrClosed: the connection is closed or broken. Every error from a dead
	// Conn matches it; the cause, if any, is wrapped too.
	ErrClosed = errors.New("nntp: connection closed")
)

// replyClass is what a failure reply means for the caller and for the
// connection.
type replyClass struct {
	kind  error // nil for an unclassified failure
	fatal bool  // the server drops the connection after it
}

// codes is the one table that separates a missing article from an
// unreachable provider. A failure code not listed fails only its request.
var codes = map[int]replyClass{
	423: {ErrNoSuchArticle, false}, // no article with that number
	430: {ErrNoSuchArticle, false}, // no article with that message-id
	400: {ErrUnavailable, true},    // service discontinued or temporarily unavailable
	502: {ErrUnavailable, true},    // service permanently unavailable, or too many connections
	480: {ErrAuth, true},           // authentication required
	481: {ErrAuth, true},           // authentication failed or rejected
	482: {ErrAuth, true},           // authentication commands out of sequence
}

// ReplyError is a failure reply. errors.Is matches it against its class
// sentinel from codes.
type ReplyError struct {
	Code int
	Line string
	kind error
}

func (e *ReplyError) Error() string { return "nntp: " + e.Line }

func (e *ReplyError) Unwrap() error { return e.kind }

// parseReply returns the status code and, for a 4xx or 5xx line, its error
// and whether the connection is finished.
func parseReply(line string) (code int, fatal bool, err error) {
	code, convErr := strconv.Atoi(line[:min(3, len(line))])
	if convErr != nil || len(line) > 3 && line[3] != ' ' {
		return 0, true, &ReplyError{Line: line}
	}
	if code < 400 {
		return code, false, nil
	}
	c := codes[code]
	return code, c.fatal, &ReplyError{Code: code, Line: line, kind: c.kind}
}
