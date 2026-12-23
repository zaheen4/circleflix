//go:build !windows

package api

// pickFolderWindows is Windows-only; the runtimeGOOS check in
// defaultPickFolder never reaches this stub off Windows.
func pickFolderWindows(startDir string) (*string, error) {
	return nil, &pickerError{msg: "Folder picker failed: unsupported platform"}
}
