//go:build !windows

package shell

import (
	"os/exec"
	"runtime"
)

// OpenURL opens target with the OS default handler. Best-effort: it
// returns false instead of an error, mirroring open_with_default.
func OpenURL(target string) bool {
	return spawn(openerForURL(), target)
}

// OpenPath opens a file or folder in the OS file manager.
func OpenPath(path string) bool {
	return spawn(openerForURL(), path)
}

func openerForURL() string {
	if runtime.GOOS == "darwin" {
		return "open"
	}
	return "xdg-open"
}

func spawn(name, target string) bool {
	cmd := exec.Command(name, target)
	if err := cmd.Start(); err != nil {
		return false
	}
	// Reap the child so a short-lived opener does not become a zombie.
	go func() { _ = cmd.Wait() }()
	return true
}
