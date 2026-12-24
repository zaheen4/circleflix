//go:build windows

package shell

import (
	_ "embed"
	"runtime"
	"sync"
	"sync/atomic"
	"time"

	"github.com/energye/systray"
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

// clickAction adapts a tray action to a menu click handler: a nil
// action becomes a no-op instead of a nil-func panic on click.
func clickAction(fn func()) func() {
	if fn == nil {
		return func() {}
	}
	return fn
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
	systray.AddMenuItem("Open CircleFlix", "Open the CircleFlix UI").Click(clickAction(t.actions.OpenApp))
	systray.AddMenuItem("Open Library Folder", "Open the media library folder").Click(clickAction(t.actions.OpenLibrary))
	systray.AddMenuItem("View Log", "Open the CircleFlix log file").Click(clickAction(t.actions.ViewLog))
	systray.AddMenuItem("Check for Updates", "Check GitHub for a newer CircleFlix release").Click(clickAction(t.actions.CheckUpdates))
	systray.AddMenuItem("Restart", "Restart CircleFlix").Click(clickAction(t.actions.Restart))
	systray.AddMenuItem("Quit", "Quit CircleFlix").Click(clickAction(t.actions.Quit))

	// Left-click (and double-click, via its two button-up events plus
	// the dblclk event we deliberately leave unregistered) opens the
	// app — the modern tray convention. Right-click keeps the
	// library default: show the menu.
	systray.SetOnClick(func(systray.IMenu) {
		if t.actions.OpenApp != nil {
			go t.actions.OpenApp()
		}
	})
}
