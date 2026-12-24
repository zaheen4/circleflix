//go:build !windows

package winutil

import "time"

// FocusWindowByPID is a no-op off Windows (Linux activation goes
// through the compositor-specific path in the playback service).
func FocusWindowByPID(pid int, timeout time.Duration) bool { return false }

// FocusBrowserWindow is a no-op off Windows.
func FocusBrowserWindow(appTitle string) bool { return false }
