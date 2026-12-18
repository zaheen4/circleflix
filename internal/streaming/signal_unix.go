//go:build !windows

package streaming

import (
	"os"
	"syscall"
)

// terminateSignal mirrors Python proc.terminate() (SIGTERM on POSIX).
func terminateSignal() os.Signal { return syscall.SIGTERM }

// pauseSignal/resumeSignal support the encode throttle: SIGSTOP
// freezes a background encode that is far ahead of the playhead
// (zero CPU) until segment serves catch up (SIGCONT).
func pauseSignal() (os.Signal, bool) { return syscall.SIGSTOP, true }
func contSignal() (os.Signal, bool)  { return syscall.SIGCONT, true }
