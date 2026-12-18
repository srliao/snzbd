package job

import (
	"errors"
	"fmt"
)

// Reason is the final reason code of a failed job.
type Reason string

const (
	ReasonMissingArticles Reason = "missing_articles"
	ReasonEncrypted       Reason = "encrypted"
	ReasonUnsafeEntry     Reason = "unsafe_entry"
	ReasonRepairFailed    Reason = "repair_failed"
	ReasonToolFailed      Reason = "tool_failed"
	ReasonPublishFailed   Reason = "publish_failed"
)

var Reasons = []Reason{ReasonMissingArticles, ReasonEncrypted, ReasonUnsafeEntry, ReasonRepairFailed, ReasonToolFailed, ReasonPublishFailed}

var ErrUnknownReason = errors.New("job: unknown reason")

func ParseReason(s string) (Reason, error) {
	for _, r := range Reasons {
		if string(r) == s {
			return r, nil
		}
	}
	return "", fmt.Errorf("%w: %q", ErrUnknownReason, s)
}

// ReasonError is an error that fails a job with a known reason.
type ReasonError struct {
	Reason Reason
	Err    error
}

func (e *ReasonError) Error() string {
	if e.Err == nil {
		return string(e.Reason)
	}
	return string(e.Reason) + ": " + e.Err.Error()
}

func (e *ReasonError) Unwrap() error { return e.Err }
