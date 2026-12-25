//go:build windows

package playback

import (
	"context"
	"fmt"
	"syscall"
	"unsafe"
)

// defaultLaunchFallback mirrors _launch_fallback on Windows:
// ShellExecuteW "open" (the startfile equivalent).
func defaultLaunchFallback(ctx context.Context, path string) error {
	shell32 := syscall.NewLazyDLL("shell32.dll")
	shellExecute := shell32.NewProc("ShellExecuteW")
	verb, err := syscall.UTF16PtrFromString("open")
	if err != nil {
		return err
	}
	file, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return err
	}
	ret, _, _ := shellExecute.Call(
		0,
		uintptr(unsafe.Pointer(verb)),
		uintptr(unsafe.Pointer(file)),
		0, 0, uintptr(syscall.SW_SHOWNORMAL),
	)
	if ret <= 32 {
		return fmt.Errorf("ShellExecuteW open %s failed with shell error %d", path, ret)
	}
	return nil
}
