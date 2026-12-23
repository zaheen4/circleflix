//go:build windows

package shell

import (
	_ "embed"
	"runtime"
	"sync"
	"sync/atomic"
	"time"

	"github.com/getlantern/systray"
)

// trayIcon is a copy of packaging/assets/circleflix.ico: go:embed cannot
// reach outside the package directory, and the shipped binary must be
// self-contained.
//
//go:embed assets/circleflix.ico
var trayIcon []byte

// NewTray returns the systray-backed Windows tray.
func NewTray() Tray {
	return &systrayTray{}
}

type systrayTray struct {
	actions  TrayActions
	stopOnce sync.Once

	baseTooltip atomic.Value // string
	notifySeq   atomic.Uint64
}

// Notify shows a transient tray message by swapping the tooltip text,
// restoring the base tooltip after a few seconds unless a newer
// message arrived. The primary visible channel is the desktop toast
// dispatched by the lifecycle (Options.Notify); this is the fallback
// for tray-only contexts.
func (t *systrayTray) Notify(message string) {
	seq := t.notifySeq.Add(1)
	systray.SetTooltip("CircleFlix — " + message)
	go func() {
		time.Sleep(8 * time.Second)
		if t.notifySeq.Load() != seq {
			return
		}
		base := "CircleFlix"
		if v, ok := t.baseTooltip.Load().(string); ok && v != "" {
			base = v
		}
		systray.SetTooltip(base)
	}()
}

// Run blocks on the Win32 message loop. LockOSThread keeps window
// creation, the message pump, and the WNDPROC callback on one OS thread;
// without it the Go scheduler could migrate the goroutine and the window
// would stop receiving its messages.
func (t *systrayTray) Run(actions TrayActions, opts TrayOptions) error {
	t.actions = actions
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	systray.Run(func() { t.onReady(opts) }, func() {})
	return nil
}

// Stop removes the tray icon and ends Run. Safe from any goroutine and
// idempotent (systray.Quit is internally once-only).
func (t *systrayTray) Stop() {
	t.stopOnce.Do(systray.Quit)
}

func (t *systrayTray) onReady(opts TrayOptions) {
	icon := opts.Icon
	if len(icon) == 0 {
		icon = trayIcon
	}
	if len(icon) > 0 {
		systray.SetIcon(icon)
	}
	if opts.Tooltip != "" {
		t.baseTooltip.Store(opts.Tooltip)
		systray.SetTooltip(opts.Tooltip)
	}
	mOpen := systray.AddMenuItem("Open CircleFlix", "Open the CircleFlix UI")
	mLibrary := systray.AddMenuItem("Open Library Folder", "Open the media library folder")
	mLog := systray.AddMenuItem("View Log", "Open the CircleFlix log file")
	mUpdates := systray.AddMenuItem("Check for Updates", "Check GitHub for a newer CircleFlix release")
	mRestart := systray.AddMenuItem("Restart", "Restart CircleFlix")
	mQuit := systray.AddMenuItem("Quit", "Quit CircleFlix")

	go runClicks(mOpen.ClickedCh, t.actions.OpenApp)
	go runClicks(mLibrary.ClickedCh, t.actions.OpenLibrary)
	go runClicks(mLog.ClickedCh, t.actions.ViewLog)
	go runClicks(mUpdates.ClickedCh, t.actions.CheckUpdates)
	go runClicks(mRestart.ClickedCh, t.actions.Restart)
	go runClicks(mQuit.ClickedCh, t.actions.Quit)
}

// runClicks runs fn for every click until the menu item is destroyed
// (channel closed). Each call runs in its own goroutine so a slow action
// (restart, update check) never blocks the menu.
func runClicks(ch <-chan struct{}, fn func()) {
	for range ch {
		if fn != nil {
			go fn()
		}
	}
}
