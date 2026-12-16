//go:build !windows

package playback

import (
	"os"
	"syscall"
)

// terminateSignal mirrors Python proc.terminate() (SIGTERM on POSIX).
func terminateSignal() os.Signal { return syscall.SIGTERM }
