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

// wrapNice prepends `nice -n 10` so background media work
// (segment encodes, trickplay generation, remuxes) never starves
// the browser's own decode/render threads on the same host. The
// exit code propagates through nice unchanged.
func wrapNice(argv []string) []string {
	if len(argv) == 0 {
		return argv
	}
	return append([]string{"nice", "-n", "10"}, argv...)
}
