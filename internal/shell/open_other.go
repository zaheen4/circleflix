//go:build !windows

package shell

import (
	"context"
	"os/exec"
	"runtime"
	"time"
)

// OpenURL opens target with the OS default handler. For our own
// loopback UI it first asks wmctrl (X11) to focus an existing app
// window when available; Wayland compositors forbid cross-app focus,
// so there this simply falls through to opening. Best-effort:
// false instead of an error, mirroring open_with_default.
func OpenURL(target string) bool {
	if isLoopbackURL(target) && focusAppWindowWM() {
		return true
	}
	return spawn(openerForURL(), target)
}

func focusAppWindowWM() bool {
	wmctrl, err := exec.LookPath("wmctrl")
	if err != nil {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	return exec.CommandContext(ctx, wmctrl, "-a", "CircleFlix").Run() == nil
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
