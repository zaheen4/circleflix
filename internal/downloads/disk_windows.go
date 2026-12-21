//go:build windows

package downloads

import (
	"fmt"
	"syscall"
	"unsafe"
)

func diskSpace(path string) (freeBytes, totalBytes int64, err error) {
	kernel32 := syscall.NewLazyDLL("kernel32.dll")
	getDiskFreeSpaceEx := kernel32.NewProc("GetDiskFreeSpaceExW")
	pathPtr, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return 0, 0, err
	}
	var freeAvail, total uint64
	ret, _, callErr := getDiskFreeSpaceEx.Call(
		uintptr(unsafe.Pointer(pathPtr)),
		uintptr(unsafe.Pointer(&freeAvail)),
		uintptr(unsafe.Pointer(&total)),
		0,
	)
	if ret == 0 {
		return 0, 0, fmt.Errorf("GetDiskFreeSpaceEx %s: %w", path, callErr)
	}
	return int64(freeAvail), int64(total), nil
}
