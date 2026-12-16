//go:build windows

package api

import (
	"fmt"
	"syscall"
	"unsafe"
)

// diskUsage mirrors shutil.disk_usage for the ancestor path.
func diskUsage(p string) (free int64, total int64, err error) {
	kernel32 := syscall.NewLazyDLL("kernel32.dll")
	getDiskFreeSpaceEx := kernel32.NewProc("GetDiskFreeSpaceExW")
	pathPtr, err := syscall.UTF16PtrFromString(p)
	if err != nil {
		return 0, 0, err
	}
	var freeBytes, totBytes, _ uint64
	ret, _, callErr := getDiskFreeSpaceEx.Call(
		uintptr(unsafe.Pointer(pathPtr)),
		uintptr(unsafe.Pointer(&freeBytes)),
		uintptr(unsafe.Pointer(&totBytes)),
		0,
	)
	if ret == 0 {
		return 0, 0, fmt.Errorf("GetDiskFreeSpaceEx %s: %w", p, callErr)
	}
	return int64(freeBytes), int64(totBytes), nil
}
