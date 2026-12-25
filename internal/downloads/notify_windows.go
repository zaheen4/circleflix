//go:build windows

package downloads

import (
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	toast "git.sr.ht/~jackmordaunt/go-toast/v2"
)

const windowsToastPushTimeout = 10 * time.Second

// toastPushMu serializes native toast pushes: COM initialization is
// process-wide and concurrent Push calls can deadlock.
var toastPushMu sync.Mutex

// toastPushHung latches after a push times out: the stuck goroutine
// may still be inside COM, so later pushes are dropped instead of
// running concurrently with it.
var toastPushHung atomic.Bool

// windowsToastPush shows a toast via the Windows Runtime COM API
// in-process (go-toast tries COM first; its PowerShell fallback only
// engages on COM failure). The CircleFlix AppUserModelID is
// registered (per-user registry DisplayName + icon) before the first
// push so Windows attributes the toast to this app instead of
// suppressing an unknown identity. A hung COM/PowerShell push is
// bounded so the notification never blocks the caller indefinitely.
func windowsToastPush(title, message, launch string) error {
	toastPushMu.Lock()
	defer toastPushMu.Unlock()
	if toastPushHung.Load() {
		slog.Warn("desktop notification skipped: earlier push hung in COM")
		return nil
	}
	ensureToastAppData()
	title = strings.ReplaceAll(title, "]]>", "")
	message = strings.ReplaceAll(message, "]]>", "")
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
	done := make(chan error, 1)
	go func() {
		defer func() {
			if r := recover(); r != nil {
				done <- fmt.Errorf("toast push panic: %v", r)
			}
		}()
		done <- n.Push()
	}()
	timer := time.NewTimer(windowsToastPushTimeout)
	defer timer.Stop()
	select {
	case err := <-done:
		return err
	case <-timer.C:
		toastPushHung.Store(true)
		slog.Warn("desktop notification push timed out; later pushes dropped for this process")
		return nil
	}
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
