//go:build windows

package streaming

import "os"

// terminateSignal: Signal(SIGTERM) is unsupported on Windows; Kill is
// the effective termination path there.
func terminateSignal() os.Signal { return os.Kill }

// pauseSignal/resumeSignal: Windows has no SIGSTOP/SIGCONT equivalent
// for arbitrary processes here; the encode throttle is a no-op there
// (background encodes run unpaced, as before).
func pauseSignal() (os.Signal, bool) { return nil, false }
func contSignal() (os.Signal, bool)  { return nil, false }

// wrapNice is a no-op on Windows (thread caps in the ffmpeg argv
// still apply).
func wrapNice(argv []string) []string { return argv }
