// Package webui embeds the built web UI. Run `pnpm build` in web/ first;
// without a build, dist holds only .gitkeep.
package webui

import (
	"embed"
	"io/fs"
)

//go:embed all:dist
var dist embed.FS

// FS is the built UI rooted at dist, for httpapi's SPA handler. fs.Sub
// fails only on an invalid path, and "dist" is valid.
var FS, _ = fs.Sub(dist, "dist")
