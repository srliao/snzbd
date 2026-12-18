package sched

import (
	"path"
	"regexp"
	"strings"
)

type kind uint8

const (
	kindUnlisted kind = iota
	// kindSidecar never decides whether a release is usable, so a loss in
	// one outside every par2 set does not fail the job.
	kindSidecar
	kindPayload
)

var kinds = map[string]kind{
	".nfo": kindSidecar, ".sfv": kindSidecar, ".srr": kindSidecar, ".nzb": kindSidecar,
	".txt": kindSidecar, ".url": kindSidecar, ".jpg": kindSidecar, ".jpeg": kindSidecar, ".png": kindSidecar,

	".mkv": kindPayload, ".mp4": kindPayload, ".m4v": kindPayload, ".avi": kindPayload, ".ts": kindPayload,
	".wmv": kindPayload, ".mov": kindPayload, ".mpg": kindPayload, ".mpeg": kindPayload, ".iso": kindPayload,
	".rar": kindPayload, ".7z": kindPayload, ".zip": kindPayload,
	".srt": kindPayload, ".sub": kindPayload, ".idx": kindPayload, ".ass": kindPayload, ".ssa": kindPayload,
}

var splitVolume = regexp.MustCompile(`^\.([rs]\d{2}|\d{3})$`)

// kindOf says what a file is by its name alone. A listed extension also
// rules out par2, which the probe needs when a first article is lost.
func kindOf(name string) kind {
	ext := strings.ToLower(path.Ext(name))
	if splitVolume.MatchString(ext) {
		return kindPayload
	}
	return kinds[ext]
}
