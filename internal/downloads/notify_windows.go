//go:build windows

package downloads

import (
	"log/slog"
	"os"
	"path/filepath"
	"sync"

	toast "git.sr.ht/~jackmordaunt/go-toast/v2"
)

// windowsToastPush shows a toast via the Windows Runtime COM API
// in-process (go-toast tries COM first; its PowerShell fallback only
// engages on COM failure). The CircleFlix AppUserModelID is
// registered (per-user registry DisplayName + icon) before the first
// push so Windows attributes the toast to this app instead of
// suppressing an unknown identity.
func windowsToastPush(title, message, launch string) error {
	ensureToastAppData()
	n := toast.Notification{
		AppID:               NotifyAppName,
		Body:                message,
		ActivationType:      toast.Protocol,
		ActivationArguments: launch,
	}
	// The AUMID registration already puts the app name in the toast
	// header; repeating it as the title (the tray path passes
	// "CircleFlix" as title) just duplicates the line.
	if title != NotifyAppName {
		n.Title = title
	}
	if icon := toastIconPath(); icon != "" {
		n.Icon = icon
	}
	return n.Push()
}

var toastAppDataOnce sync.Once

func ensureToastAppData() {
	toastAppDataOnce.Do(func() {
		data := toast.AppData{AppID: NotifyAppName}
		if icon := toastIconPath(); icon != "" {
			data.IconPath = icon
		}
		if err := toast.SetAppData(data); err != nil {
			slog.Warn("register toast AppUserModelID failed", "error", err)
		}
	})
}

// toastIconPath finds a PNG beside the executable for the toast icon.
// The packaged layout may not ship one; absence is fine (text-only).
func toastIconPath() string {
	exe, err := os.Executable()
	if err != nil {
		return ""
	}
	dir := filepath.Dir(exe)
	for _, name := range []string{"circleflix.png", "icon.png"} {
		candidate := filepath.Join(dir, name)
		if info, err := os.Stat(candidate); err == nil && !info.IsDir() {
			return candidate
		}
	}
	return ""
}
