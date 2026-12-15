// Package webui embeds the frontend served by the backend.
//
// This package lives next to index.html because go:embed patterns may not
// contain "..": a package under cmd/ or internal/ cannot embed files in
// frontend/embed. In Phase 5 the packaging build stages the real frontend
// dist into this directory (replacing the placeholder index.html) before
// compiling, so the shipped binary embeds the built UI.
package webui

import "embed"

// FS holds the embedded frontend tree, rooted at this directory.
//
//go:embed all:index.html
var FS embed.FS
