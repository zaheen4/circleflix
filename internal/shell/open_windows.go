//go:build windows

package shell

import "golang.org/x/sys/windows"

// OpenURL opens target with the OS default handler via ShellExecute.
// Best-effort: it returns false instead of an error.
func OpenURL(target string) bool {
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
