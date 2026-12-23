//go:build !windows

package downloads

import "os/exec"

// hideConsoleWindow is a no-op off Windows (see console_windows.go).
func hideConsoleWindow(cmd *exec.Cmd) {}
