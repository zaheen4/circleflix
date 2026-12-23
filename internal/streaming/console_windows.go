//go:build windows

package streaming

import (
	"os/exec"

	"golang.org/x/sys/windows"
)

// hideConsoleWindow prevents Windows from allocating a visible console
// window for a console-subsystem child (powershell, aria2c, ffprobe,
// ffmpeg). No-op on non-Windows platforms (console_other.go).
func hideConsoleWindow(cmd *exec.Cmd) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &windows.SysProcAttr{}
	}
	cmd.SysProcAttr.CreationFlags |= windows.CREATE_NO_WINDOW
}
