package sched

import "testing"

func TestKindOf(t *testing.T) {
	for name, want := range map[string]kind{
		"release.nfo":       kindSidecar,
		"release.SFV":       kindSidecar,
		"release.srr":       kindSidecar,
		"release.nzb":       kindSidecar,
		"readme.txt":        kindSidecar,
		"site.url":          kindSidecar,
		"cover.jpg":         kindSidecar,
		"cover.jpeg":        kindSidecar,
		"poster.png":        kindSidecar,
		"show.s01e01.mkv":   kindPayload,
		"movie.MP4":         kindPayload,
		"show.part01.rar":   kindPayload,
		"show.r07":          kindPayload,
		"show.s00":          kindPayload,
		"show.7z.001":       kindPayload,
		"show.en.srt":       kindPayload,
		"5d41402abc4b2a76":  kindUnlisted,
		"j-0.bin":           kindUnlisted,
		"show.vol00+1.par2": kindUnlisted,
		"show.s01e01.mkv.1": kindUnlisted,
	} {
		if got := kindOf(name); got != want {
			t.Errorf("kindOf(%q) = %d, want %d", name, got, want)
		}
	}
}
