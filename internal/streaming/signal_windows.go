//go:build windows

package streaming

import "os"

// terminateSignal: Signal(SIGTERM) is unsupported on Windows; Kill is
// the effective termination path there.
func terminateSignal() os.Signal { return os.Kill }
