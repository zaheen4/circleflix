//go:build windows

package winutil

import (
	"errors"
	"path/filepath"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	user32                       = windows.NewLazySystemDLL("user32.dll")
	procSetForegroundWindow      = user32.NewProc("SetForegroundWindow")
	procShowWindow               = user32.NewProc("ShowWindow")
	procBringWindowToTop         = user32.NewProc("BringWindowToTop")
	procAttachThreadInput        = user32.NewProc("AttachThreadInput")
	procGetWindowTextW           = user32.NewProc("GetWindowTextW")
	procGetWindowTextLengthW     = user32.NewProc("GetWindowTextLengthW")
	procIsIconic                 = user32.NewProc("IsIconic")
	procIsZoomed                 = user32.NewProc("IsZoomed")
	procGetWindowThreadProcessId = user32.NewProc("GetWindowThreadProcessId")
)

// FocusWindowByPID waits up to timeout for a visible top-level
// window owned by pid and brings it to the foreground. Used after
// spawning a player: as a background-service child it otherwise
// opens behind the browser that gave the play command.
func FocusWindowByPID(pid int, timeout time.Duration) bool {
	if pid <= 0 {
		return false
	}
	deadline := time.Now().Add(timeout)
	for {
		if hwnd := findWindowByPID(uint32(pid)); hwnd != 0 {
			if bringToFront(hwnd) {
				return true
			}
		}
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(120 * time.Millisecond)
	}
}

// FocusBrowserWindow looks for a visible browser window running our
// app (window title matches appTitle) and brings it to the front.
// Returns true when an existing window was focused, so callers can
// skip opening a duplicate tab.
func FocusBrowserWindow(appTitle string) bool {
	hwnd := findBrowserWindow(appTitle)
	if hwnd == 0 {
		return false
	}
	return bringToFront(hwnd)
}

type enumParams struct {
	match func(hwnd windows.HWND) bool
	found windows.HWND
}

// enumWindowsCb is created once per process: windows.NewCallback
// allocates a callback slot that cannot be freed, so creating it per
// enumWindows call leaks native resources.
var enumWindowsCb = windows.NewCallback(func(hwnd windows.HWND, lParam unsafe.Pointer) uintptr {
	p := (*enumParams)(lParam)
	if p.match(hwnd) {
		p.found = hwnd
		return 0 // stop
	}
	return 1 // continue
})

// enumWindows walks visible top-level windows until match hits.
func enumWindows(match func(hwnd windows.HWND) bool) windows.HWND {
	params := &enumParams{match: match}
	_ = windows.EnumWindows(enumWindowsCb, unsafe.Pointer(params))
	return params.found
}

func findWindowByPID(pid uint32) windows.HWND {
	return enumWindows(func(hwnd windows.HWND) bool {
		if !windows.IsWindowVisible(hwnd) {
			return false
		}
		var p uint32
		procGetWindowThreadProcessId.Call(uintptr(hwnd), uintptr(unsafe.Pointer(&p)))
		return p == pid
	})
}

func findBrowserWindow(appTitle string) windows.HWND {
	return enumWindows(func(hwnd windows.HWND) bool {
		if !windows.IsWindowVisible(hwnd) {
			return false
		}
		if !TitleMatchesWindow(windowTitle(hwnd), appTitle) {
			return false
		}
		var p uint32
		procGetWindowThreadProcessId.Call(uintptr(hwnd), uintptr(unsafe.Pointer(&p)))
		return IsBrowserImage(processImageBase(p))
	})
}

func windowTitle(hwnd windows.HWND) string {
	n, _, _ := procGetWindowTextLengthW.Call(uintptr(hwnd))
	if n == 0 {
		return ""
	}
	buf := make([]uint16, n+1)
	procGetWindowTextW.Call(uintptr(hwnd), uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)))
	return windows.UTF16ToString(buf)
}

func processImageBase(pid uint32) string {
	if pid == 0 {
		return ""
	}
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return ""
	}
	defer windows.CloseHandle(h)
	for size := uint32(1024); size <= 32768; size *= 2 {
		buf := make([]uint16, size)
		got := size
		err := windows.QueryFullProcessImageName(h, 0, &buf[0], &got)
		if err == nil {
			return filepath.Base(windows.UTF16ToString(buf[:got]))
		}
		if !errors.Is(err, windows.ERROR_INSUFFICIENT_BUFFER) {
			return ""
		}
	}
	return ""
}

// bringToFront restores (when minimised) and foregrounds a window,
// using the AttachThreadInput trick when the plain call is denied
// by Windows foreground restrictions.
func bringToFront(hwnd windows.HWND) bool {
	if hwnd == 0 {
		return false
	}
	// Only a minimized window needs ShowWindow at all, and
	// SW_RESTORE returns it to its pre-minimize placement
	// (maximized stays maximized). Calling ShowWindow on a
	// visible window is avoided: SW_SHOW from this background
	// process restores a maximized window to normal size.
	iconic, _, _ := procIsIconic.Call(uintptr(hwnd))
	zoomed, _, _ := procIsZoomed.Call(uintptr(hwnd))
	if cmd := ShowWindowCommand(iconic != 0, zoomed != 0); cmd != 0 {
		procShowWindow.Call(uintptr(hwnd), uintptr(cmd))
	}
	procBringWindowToTop.Call(uintptr(hwnd))
	if ok, _, _ := procSetForegroundWindow.Call(uintptr(hwnd)); ok != 0 {
		return true
	}
	fg := windows.GetForegroundWindow()
	if fg == hwnd {
		return true
	}
	foregroundTid := windowThreadID(fg)
	selfTid := windows.GetCurrentThreadId()
	if foregroundTid == 0 || foregroundTid == selfTid {
		return false
	}
	attached, _, _ := procAttachThreadInput.Call(uintptr(selfTid), uintptr(foregroundTid), 1)
	defer func() {
		if attached != 0 {
			procAttachThreadInput.Call(uintptr(selfTid), uintptr(foregroundTid), 0)
		}
	}()
	procBringWindowToTop.Call(uintptr(hwnd))
	ok, _, _ := procSetForegroundWindow.Call(uintptr(hwnd))
	return ok != 0 || windows.GetForegroundWindow() == hwnd
}

func windowThreadID(hwnd windows.HWND) uint32 {
	if hwnd == 0 {
		return 0
	}
	tid, _ := windows.GetWindowThreadProcessId(hwnd, nil)
	return tid
}
