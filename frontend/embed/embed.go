// Package webui embeds the frontend served by the backend.
//
// This package lives next to index.html because go:embed patterns may not
// contain "..": a package under cmd/ or internal/ cannot embed files in
// frontend/embed. The packaging build stages the real frontend dist
// into this directory (replacing the placeholder index.html) before
// compiling, so the shipped binary embeds the built UI.
package webui

import "embed"

// FS holds the embedded frontend tree, rooted at this directory. The
// assets/ pattern always has a committed placeholder (.gitkeep) so a
// plain checkout builds; packaging/stage-frontend.sh replaces index.html
// and assets/ with the real Vite build before a release build.
//
//go:embed all:index.html all:assets all:favicon.ico
var FS embed.FS
