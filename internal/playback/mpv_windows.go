//go:build windows

package playback

import (
	"fmt"
	"net"
	"os"
	"syscall"

	"golang.org/x/sys/windows"
)

// dialMPVPipe connects to an mpv named-pipe IPC endpoint. A blocking
// CreateFile on the pipe path connects to the listening server pipe.
func dialMPVPipe(address string) (net.Conn, error) {
	pathPtr, err := syscall.UTF16PtrFromString(address)
	if err != nil {
		return nil, err
	}
	handle, err := windows.CreateFile(
		pathPtr,
		windows.GENERIC_READ|windows.GENERIC_WRITE,
		0, nil, windows.OPEN_EXISTING, 0, 0,
	)
	if err != nil {
		return nil, fmt.Errorf("connect mpv pipe %s: %w", address, err)
	}
	file := os.NewFile(uintptr(handle), address)
	conn, err := net.FileConn(file)
	_ = file.Close()
	if err != nil {
		return nil, fmt.Errorf("mpv pipe conn %s: %w", address, err)
	}
	return conn, nil
}
