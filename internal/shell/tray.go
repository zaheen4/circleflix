package shell

import "errors"

// ErrTrayUnavailable is returned on platforms without a tray (Linux runs
// as a systemd user service instead).
var ErrTrayUnavailable = errors.New("system tray is not available on this platform")

// TrayActions are the menu callbacks. Tray implementations invoke them
// off the UI thread; each callback must be safe to run concurrently.
type TrayActions struct {
	OpenApp      func()
	OpenLibrary  func()
	ViewLog      func()
	CheckUpdates func()
	Restart      func()
	Quit         func()
}

// TrayOptions configures the icon and tooltip.
type TrayOptions struct {
	URL     string
	Icon    []byte
	Tooltip string
}

// Tray is the platform notification-area icon. Run blocks until Stop is
// called from any goroutine. On Windows the implementation pins its
// goroutine to one OS thread for the Win32 message loop.
type Tray interface {
	Run(actions TrayActions, opts TrayOptions) error
	Stop()
}
