//go:build !windows

package api

import "context"

// pickFolderWindows is Windows-only; the runtimeGOOS check in
// defaultPickFolder never reaches this stub off Windows.
func pickFolderWindows(_ context.Context, _ string) (*string, error) {
	return nil, &pickerError{msg: "Folder picker failed: unsupported platform"}
}
