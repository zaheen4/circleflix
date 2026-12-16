//go:build !windows

package shell

import (
	"errors"
	"syscall"
)

// isConnRefused recognises a refused TCP connection (nothing listening
// on the loopback port).
func isConnRefused(err error) bool {
	return errors.Is(err, syscall.ECONNREFUSED)
}
