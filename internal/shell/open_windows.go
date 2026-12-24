//go:build windows

package shell

import (
	"golang.org/x/sys/windows"

	"github.com/zaheen4/circleflix/internal/winutil"
)

// OpenURL opens target with the OS default handler via ShellExecute.
// For our own loopback UI it first tries to focus an existing
// browser window showing the app, so tray clicks and relaunch do
// not pile up duplicate tabs. Best-effort: false instead of error.
func OpenURL(target string) bool {
	if isLoopbackURL(target) && winutil.FocusBrowserWindow("CircleFlix") {
		return true
	}
	return shellExecute(target)
}

// OpenPath opens a file or folder with its default handler. ShellExecute
// on a directory opens Explorer.
func OpenPath(path string) bool {
	return shellExecute(path)
}

func shellExecute(target string) bool {
	file, err := windows.UTF16PtrFromString(target)
	if err != nil {
		return false
	}
	verb, err := windows.UTF16PtrFromString("open")
	if err != nil {
		return false
	}
	if err := windows.ShellExecute(0, verb, file, nil, nil, windows.SW_SHOWNORMAL); err != nil {
		return false
	}
	return true
}
