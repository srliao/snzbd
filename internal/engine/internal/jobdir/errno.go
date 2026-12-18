package jobdir

import (
	"errors"
	"strconv"
	"syscall"

	"golang.org/x/sys/unix"
)

var (
	// ErrNoSpace matches a write that failed for lack of space or quota.
	ErrNoSpace = errors.New("jobdir: no space left on device")
	// ErrCrossDevice matches a rename across filesystems and a category
	// folder that CheckDevice finds on another filesystem.
	ErrCrossDevice = errors.New("jobdir: folders on different filesystems")
)

// Op names the filesystem operation an OpError came from. The values are a
// fixed set, so callers can use them as metric labels.
type Op string

const (
	OpCreate Op = "create"
	OpOpen   Op = "open"
	OpRead   Op = "read"
	OpWrite  Op = "write"
	OpSync   Op = "sync"
	OpClose  Op = "close"
	OpRename Op = "rename"
	OpCopy   Op = "copy"
	OpRemove Op = "remove"
	OpGroup  Op = "group"
	OpScan   Op = "scan"
	OpStat   Op = "stat"
	OpStatfs Op = "statfs"
	OpProbe  Op = "probe"
)

// OpError is every error from this package that carries an errno.
type OpError struct {
	Op    Op
	Errno syscall.Errno
	Err   error
}

func (e *OpError) Error() string { return "jobdir " + string(e.Op) + ": " + e.Err.Error() }

func (e *OpError) Unwrap() error { return e.Err }

func (e *OpError) Is(target error) bool {
	switch target {
	case ErrNoSpace:
		return e.Errno == syscall.ENOSPC || e.Errno == syscall.EDQUOT
	case ErrCrossDevice:
		return e.Errno == syscall.EXDEV
	}
	return false
}

// Code is the errno's symbolic name, such as "EIO" or "ENOSPC".
func (e *OpError) Code() string {
	if name := unix.ErrnoName(e.Errno); name != "" {
		return name
	}
	return "errno" + strconv.Itoa(int(e.Errno))
}

// IsStorageError reports whether err means the storage itself is failing,
// so the job should pause rather than fail.
func IsStorageError(err error) bool {
	return errors.Is(err, syscall.EIO) || errors.Is(err, syscall.ESTALE)
}

// wrap tags err with op when it carries an errno. Other errors, io.EOF
// included, pass through unchanged so that callers can still compare them.
func wrap(op Op, err error) error {
	var errno syscall.Errno
	if err == nil || !errors.As(err, &errno) {
		return err
	}
	return &OpError{Op: op, Errno: errno, Err: err}
}
