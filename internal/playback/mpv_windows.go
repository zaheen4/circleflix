//go:build windows

package playback

import (
	"fmt"
	"net"
	"os"
	"syscall"
	"time"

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
	return &pipeConn{f: os.NewFile(uintptr(handle), address)}, nil
}

type pipeAddr string

func (a pipeAddr) Network() string { return "pipe" }
func (a pipeAddr) String() string  { return string(a) }

// pipeConn adapts a blocking named-pipe handle to net.Conn.
// net.FileConn rejects pipe handles ("not a socket"), so the file is
// wrapped directly. Deadline setters are best-effort: blocking pipe
// files do not support deadlines, and mpv either answers promptly or
// closes the pipe on exit, which ends any pending read.
type pipeConn struct{ f *os.File }

var _ net.Conn = (*pipeConn)(nil)

func (c *pipeConn) Read(b []byte) (int, error)  { return c.f.Read(b) }
func (c *pipeConn) Write(b []byte) (int, error) { return c.f.Write(b) }
func (c *pipeConn) Close() error                { return c.f.Close() }
func (c *pipeConn) LocalAddr() net.Addr         { return pipeAddr(c.f.Name()) }
func (c *pipeConn) RemoteAddr() net.Addr        { return pipeAddr(c.f.Name()) }

func (c *pipeConn) SetDeadline(t time.Time) error {
	if err := c.f.SetDeadline(t); err != nil {
		return err // blocking named-pipe handles do not support deadlines
	}
	return nil
}

func (c *pipeConn) SetReadDeadline(t time.Time) error {
	if err := c.f.SetReadDeadline(t); err != nil {
		return err // blocking named-pipe handles do not support deadlines
	}
	return nil
}

func (c *pipeConn) SetWriteDeadline(t time.Time) error {
	if err := c.f.SetWriteDeadline(t); err != nil {
		return err // blocking named-pipe handles do not support deadlines
	}
	return nil
}
