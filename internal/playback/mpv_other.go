//go:build !windows

package playback

import (
	"fmt"
	"net"
)

// dialMPVPipe is unavailable off Windows (named pipes are Windows-only).
func dialMPVPipe(address string) (net.Conn, error) {
	return nil, fmt.Errorf("named pipe IPC unavailable on this platform: %s", address)
}
