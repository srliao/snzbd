package metrics

import (
	"errors"
	"strconv"
	"syscall"
)

// unknown is the label for an enum value outside its table, so a caller bug
// shows up as a series instead of a panic in production.
const unknown = "unknown"

func name(names []string, i uint8) string {
	if int(i) < len(names) {
		return names[i]
	}
	return unknown
}

// Outcome is one provider's result for one article.
type Outcome uint8

const (
	OutcomeServed Outcome = iota
	OutcomeMissing
	OutcomeTimeout
	OutcomeAuth
	OutcomeCRC
	OutcomeNetwork
	OutcomeOther
)

var outcomeNames = []string{"served", "missing", "timeout", "auth", "crc", "network", "other"}

func (o Outcome) String() string { return name(outcomeNames, uint8(o)) }

// DialResult is the result of opening and authenticating one connection.
type DialResult uint8

const (
	DialOK DialResult = iota
	DialError
	DialAuthError
)

var dialNames = []string{"ok", "error", "auth_error"}

func (r DialResult) String() string { return name(dialNames, uint8(r)) }

// IdleReason says why the link is not full. See design section 9.
type IdleReason uint8

const (
	IdleNoWork IdleReason = iota
	IdlePaused
	IdleProviderBackoff
	IdleBackfill
	IdleBufferWait
	IdleConnsSaturated
)

var idleNames = []string{"no_work", "paused", "provider_backoff", "backfill", "buffer_wait", "conns_saturated"}

func (r IdleReason) String() string { return name(idleNames, uint8(r)) }

// PauseReason is one of the queue's pause reasons.
type PauseReason uint8

const (
	PauseUser PauseReason = iota
	PauseDiskFull
	PauseStorageError
	PauseNoProvider
)

var pauseNames = []string{"user", "disk_full", "storage_error", "no_provider"}

func (r PauseReason) String() string { return name(pauseNames, uint8(r)) }

// Stage is the state of the one post-processing slot.
type Stage uint8

const (
	StageIdle Stage = iota
	StageVerifying
	StageRepairing
	StageExtracting
)

var stageNames = []string{"idle", "verifying", "repairing", "extracting"}

func (s Stage) String() string { return name(stageNames, uint8(s)) }

// StorageOp is the filesystem call that failed.
type StorageOp uint8

const (
	OpWrite StorageOp = iota
	OpSync
	OpClose
	OpRename
	OpStatfs
)

var opNames = []string{"write", "sync", "close", "rename", "statfs"}

func (o StorageOp) String() string { return name(opNames, uint8(o)) }

// Tool is an external post-processing binary.
type Tool uint8

const (
	ToolPar2 Tool = iota
	ToolUnrar
	Tool7zz
)

var toolNames = []string{"par2", "unrar", "7zz"}

func (t Tool) String() string { return name(toolNames, uint8(t)) }

// SABMode is a SABnzbd API call. The delete variants share a mode on the
// wire but are split here because they change state.
type SABMode uint8

const (
	SABAddFile SABMode = iota
	SABQueue
	SABQueueDelete
	SABHistory
	SABHistoryDelete
	SABVersion
	SABGetConfig
	SABFullStatus
	SABOther
)

var sabModeNames = []string{"addfile", "queue", "queue_delete", "history", "history_delete", "version", "get_config", "fullstatus", "other"}

func (m SABMode) String() string { return name(sabModeNames, uint8(m)) }

// SABResult is how a SABnzbd API call ended.
type SABResult uint8

const (
	SABOK SABResult = iota
	SABAuthError
	SABBadRequest
	SABError
)

var sabResultNames = []string{"ok", "auth_error", "bad_request", "error"}

func (r SABResult) String() string { return name(sabResultNames, uint8(r)) }

// errnos are the storage errnos worth telling apart on local disk and NFS.
var errnos = map[syscall.Errno]string{
	syscall.EIO:       "EIO",
	syscall.ENOSPC:    "ENOSPC",
	syscall.EDQUOT:    "EDQUOT",
	syscall.ESTALE:    "ESTALE",
	syscall.EXDEV:     "EXDEV",
	syscall.EACCES:    "EACCES",
	syscall.EPERM:     "EPERM",
	syscall.EROFS:     "EROFS",
	syscall.ENOENT:    "ENOENT",
	syscall.EEXIST:    "EEXIST",
	syscall.ETIMEDOUT: "ETIMEDOUT",
	syscall.EINTR:     "EINTR",
}

func errnoLabel(err error) string {
	var e syscall.Errno
	if !errors.As(err, &e) {
		return "none"
	}
	if s, ok := errnos[e]; ok {
		return s
	}
	return "other"
}

// exitCodeLabel keeps the label set bounded: 0-255 as is, a signal kill
// (exec reports -1) as "signal", anything else as "other".
func exitCodeLabel(code int) string {
	switch {
	case code < 0:
		return "signal"
	case code > 255:
		return "other"
	}
	return strconv.Itoa(code)
}
