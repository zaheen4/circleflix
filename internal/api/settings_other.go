//go:build !windows

package api

// windowsFileVersion is Windows-only; other platforms probe players
// by executing `--version` (their binaries are console programs).
func windowsFileVersion(path string) string { return "" }
