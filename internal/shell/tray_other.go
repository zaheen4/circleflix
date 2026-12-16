//go:build !windows

package shell

// NewTray returns the no-op tray used outside Windows. Linux ships as a
// systemd user service; Run reports ErrTrayUnavailable so the lifecycle
// falls back to a plain background wait.
func NewTray() Tray {
	return unavailableTray{}
}

type unavailableTray struct{}

func (unavailableTray) Run(TrayActions, TrayOptions) error { return ErrTrayUnavailable }

func (unavailableTray) Stop() {}
