package shell

// Mode is the process mode selected by command-line flags.
type Mode int

const (
	// ModeDefault runs the server and tray, opening the browser once
	// the server is healthy.
	ModeDefault Mode = iota
	// ModeBackground runs the server and tray without opening the
	// browser (autostart).
	ModeBackground
	// ModeConsole runs the server in the foreground with no tray and
	// no browser (support/debug, and the systemd service mode).
	ModeConsole
)

func (m Mode) String() string {
	switch m {
	case ModeBackground:
		return "background"
	case ModeConsole:
		return "console"
	default:
		return "default"
	}
}

// OpensBrowser reports whether this mode opens the UI in a browser.
func (m Mode) OpensBrowser() bool { return m == ModeDefault }

// RunsTray reports whether this mode attempts to run the tray. Tray
// availability is still platform-dependent; a missing tray falls back
// to a plain background wait.
func (m Mode) RunsTray() bool { return m != ModeConsole }

// ParseMode mirrors circleflix_app.resolve_mode: --console beats
// --background when both flags appear, default otherwise.
func ParseMode(args []string) Mode {
	mode := ModeDefault
	for _, arg := range args {
		switch arg {
		case "--console":
			return ModeConsole
		case "--background":
			mode = ModeBackground
		}
	}
	return mode
}

// StripModeArgs returns args without the mode flags, for handing to a
// flag set that does not define them.
func StripModeArgs(args []string) []string {
	out := make([]string, 0, len(args))
	for _, arg := range args {
		if arg == "--background" || arg == "--console" {
			continue
		}
		out = append(out, arg)
	}
	return out
}

// RelaunchArgs builds the argv (excluding argv[0]) for the replacement
// process after a tray Restart: the same user args, mode flags removed,
// forced into --background. Mode flags are dropped so a --console
// restart does not reopen a console-mode process without a tray.
func RelaunchArgs(args []string) []string {
	rest := StripModeArgs(args)
	return append([]string{"--background"}, rest...)
}
