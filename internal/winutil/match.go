// Package winutil provides small best-effort Win32 window-focus
// helpers (focus a spawned player's window, focus an existing
// browser window instead of opening a duplicate tab). Windows-only
// implementations live in the build-tagged files; elsewhere the
// entry points are no-ops.
package winutil

import "strings"

// browserImages are the executable base names considered browsers
// for focus-or-open matching.
var browserImages = map[string]bool{
	"msedge.exe":   true,
	"chrome.exe":   true,
	"chromium.exe": true,
	"firefox.exe":  true,
	"brave.exe":    true,
	"vivaldi.exe":  true,
	"opera.exe":    true,
	"operagx.exe":  true,
	"arc.exe":      true,
}

// TitleMatchesWindow reports whether a window title looks like the
// active tab of our app: exact title, or the app title followed by a
// separator (some browsers append profile/app suffixes). Background
// tabs are invisible externally — their window shows the active
// tab's title — so this only ever matches when our tab is active.
func TitleMatchesWindow(windowTitle, appTitle string) bool {
	if windowTitle == appTitle {
		return true
	}
	return strings.HasPrefix(windowTitle, appTitle+" ") ||
		strings.HasPrefix(windowTitle, appTitle+" -")
}

// IsBrowserImage reports whether an executable base name is a known
// browser (case-insensitive).
func IsBrowserImage(imageName string) bool {
	return browserImages[strings.ToLower(imageName)]
}

// swRestore mirrors windows.SW_RESTORE (winuser.h). Declared here
// so the decision logic stays testable on every platform.
const swRestore = 9

// ShowWindowCommand decides the ShowWindow command bringToFront
// should issue for a window state, or 0 for none. Only a minimized
// window gets SW_RESTORE — and never when it concurrently became
// maximized, where SW_RESTORE would shrink it back to normal size.
// Visible windows (iconic false) get no call at all.
func ShowWindowCommand(iconic, zoomed bool) int {
	if iconic && !zoomed {
		return swRestore
	}
	return 0
}
