//go:build windows

package shell

import (
	"errors"
	"syscall"

	"golang.org/x/sys/windows"
)

// isConnRefused recognises a refused TCP connection on Windows, where
// net surfaces the Winsock errno (WSAECONNREFUSED) rather than the
// generic POSIX ECONNREFUSED constant.
func isConnRefused(err error) bool {
	return errors.Is(err, syscall.ECONNREFUSED) ||
		errors.Is(err, windows.WSAECONNREFUSED)
}
