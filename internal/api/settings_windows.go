//go:build windows

package api

import (
	"encoding/binary"
	"fmt"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
)

// windowsFileVersion returns the ProductVersion string from a PE
// file's version resource, or "" when unavailable. VLC's Windows
// binary is a GUI-subsystem executable whose `--version` invocation
// may never exit promptly (observed hanging past 30s in a VM), so the
// player test reads the stamped version instead of executing it.
func windowsFileVersion(path string) string {
	size, err := windows.GetFileVersionInfoSize(path, nil)
	if err != nil || size == 0 {
		return ""
	}
	buf := make([]byte, size)
	if err := windows.GetFileVersionInfo(path, 0, size, unsafe.Pointer(&buf[0])); err != nil {
		return ""
	}
	query := func(sub string) string {
		var ptr unsafe.Pointer
		var length uint32
		if err := windows.VerQueryValue(unsafe.Pointer(&buf[0]), sub, unsafe.Pointer(&ptr), &length); err != nil || length == 0 || ptr == nil {
			return ""
		}
		words := unsafe.Slice((*uint16)(ptr), int(length))
		return strings.TrimSpace(windows.UTF16ToString(words))
	}
	// Language/codepage from \VarFileInfo\Translation, falling back to
	// the common en-US Unicode pair.
	lang, cp := uint16(0x0409), uint16(0x04B0)
	var transPtr unsafe.Pointer
	var transLen uint32
	if err := windows.VerQueryValue(unsafe.Pointer(&buf[0]), `\VarFileInfo\Translation`, unsafe.Pointer(&transPtr), &transLen); err == nil && transLen >= 4 && transPtr != nil {
		raw := unsafe.Slice((*byte)(transPtr), int(transLen))
		lang = binary.LittleEndian.Uint16(raw[0:2])
		cp = binary.LittleEndian.Uint16(raw[2:4])
	}
	if v := query(fmt.Sprintf(`\StringFileInfo\%04x%04x\ProductVersion`, lang, cp)); v != "" {
		return v
	}
	return query(`\StringFileInfo\040904B0\ProductVersion`)
}
