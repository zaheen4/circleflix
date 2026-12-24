package downloads

import (
	"context"
	"log/slog"
	"os/exec"
	"runtime"
	"strings"
	"time"

	"github.com/zaheen4/circleflix/internal/config"
)

// NotifyAppName and NotifyTitle mirror notify.APP_NAME/TITLE.
const (
	NotifyAppName = "CircleFlix"
	NotifyTitle   = "Download complete"
	// NotifyTimeout mirrors notify.DISPATCH_TIMEOUT_SECONDS.
	NotifyTimeout = 5 * time.Second
)

// RunCommand executes argv bounded by timeout and returns its exit code.
// A non-nil error means it could not run or was killed at the bound.
type RunCommand func(ctx context.Context, argv []string, timeout time.Duration) (int, error)

// WindowsToastFunc pushes one toast on Windows (in-process WinRT via
// go-toast; see notify_windows.go). It is the Windows counterpart of
// Run: production leaves it nil (real COM push), tests inject a fake.
type WindowsToastFunc func(title, message, launch string) error

// Notifier is the best-effort desktop completion notifier: notify-send on
// Linux, an in-process WinRT toast on Windows (no cgo, registered
// AUMID), a logged no-op elsewhere. Failures are logged, never returned.
type Notifier struct {
	Platform string // runtime.GOOS when empty
	Run      RunCommand
	// WindowsToast is the Windows push seam (nil = real WinRT push).
	WindowsToast WindowsToastFunc
	// BaseURL is the local app origin used for toast click activation
	// (e.g. http://127.0.0.1:18765). Empty disables activation.
	BaseURL string
	// BaseURLFunc, when set, is evaluated at dispatch time so the
	// origin reflects the actual bound port (including ephemeral 0).
	BaseURLFunc func() string
	Timeout     time.Duration
	Logger      *slog.Logger
}

// CompletionMessage mirrors notify.completion_message.
func CompletionMessage(titleName, episodeCode *string) string {
	parts := []string{}
	for _, p := range []*string{titleName, episodeCode} {
		if p != nil && strings.TrimSpace(*p) != "" {
			parts = append(parts, strings.TrimSpace(*p))
		}
	}
	if len(parts) == 0 {
		return "Download complete"
	}
	return strings.Join(parts, " ")
}

// defaultRunCommand runs argv with a hard timeout, discarding output.
func defaultRunCommand(ctx context.Context, argv []string, timeout time.Duration) (int, error) {
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(runCtx, argv[0], argv[1:]...)
	hideConsoleWindow(cmd)
	err := cmd.Run()
	if cmd.ProcessState != nil {
		return cmd.ProcessState.ExitCode(), err
	}
	return -1, err
}

// Notify dispatches one completion notification. It never panics and
// never returns an error; the caller (worker dispatch) is already
// bounded and recovered.
func (n *Notifier) Notify(titleName, episodeCode *string) {
	n.dispatch(NotifyTitle, CompletionMessage(titleName, episodeCode), "/downloads")
}

// Toast dispatches a generic desktop toast (the tray update-check
// outcome shares the completion channel so both land in the same
// OS notification grouping).
func (n *Notifier) Toast(title, message string) {
	n.dispatch(title, message, "/")
}

// launchURL builds the click-activation URL for a toast, or "" when no
// BaseURL is configured (clicking then just dismisses the toast).
func (n *Notifier) launchURL(path string) string {
	base := n.BaseURL
	if n.BaseURLFunc != nil {
		base = n.BaseURLFunc()
	}
	base = strings.TrimRight(base, "/")
	if base == "" {
		return ""
	}
	return base + path
}

func (n *Notifier) pushWindows(title, message, launch string) error {
	// ]]> would terminate the CDATA section in go-toast's XML payload.
	title = strings.ReplaceAll(title, "]]>", "")
	message = strings.ReplaceAll(message, "]]>", "")
	if n.WindowsToast != nil {
		return n.WindowsToast(title, message, launch)
	}
	return windowsToastPush(title, message, launch)
}

func (n *Notifier) dispatch(title, message, launchPath string) {
	defer func() {
		if r := recover(); r != nil {
			n.logger().Warn("desktop notification panicked", "panic", r)
		}
	}()
	platform := n.Platform
	if platform == "" {
		platform = runtime.GOOS
	}
	var argv []string
	switch platform {
	case "linux":
		argv = []string{"notify-send", "-a", NotifyAppName, title, message}
	case "windows":
		if err := n.pushWindows(title, message, n.launchURL(launchPath)); err != nil {
			n.logger().Warn("desktop notification failed", "platform", platform, "error", err)
		}
		return
	default:
		n.logger().Debug("desktop notifications unsupported on this platform", "platform", platform)
		return
	}
	run := n.Run
	if run == nil {
		run = defaultRunCommand
	}
	timeout := n.Timeout
	if timeout <= 0 {
		timeout = NotifyTimeout
	}
	code, err := run(context.Background(), argv, timeout)
	if err != nil {
		n.logger().Warn("desktop notification failed", "platform", platform, "error", err)
		return
	}
	if code != 0 {
		n.logger().Warn("desktop notification exited nonzero", "platform", platform, "exit", code)
	}
}

func (n *Notifier) logger() *slog.Logger {
	if n.Logger != nil {
		return n.Logger
	}
	return slog.Default()
}

// NewToastNotifier returns a generic toast sink (title, message), or
// nil when notifications are disabled in config.
func NewToastNotifier(cfg *config.Config, baseURL string) func(title, message string) {
	if cfg == nil || !cfg.NotificationsEnabled {
		return nil
	}
	notifier := &Notifier{Platform: runtime.GOOS, BaseURL: baseURL}
	return notifier.Toast
}

// NewCompletionNotifier returns the worker's Notify sink, or nil when
// notifications are disabled in config (the documented no-op sink: the
// worker skips dispatch entirely). The CIRCLEFLIX_NOTIFICATIONS kill
// switch is resolved into Config.NotificationsEnabled by config.Load.
func NewCompletionNotifier(cfg *config.Config, baseURL string) func(titleName, episodeCode *string) {
	if cfg == nil || !cfg.NotificationsEnabled {
		return nil
	}
	notifier := &Notifier{Platform: runtime.GOOS, BaseURL: baseURL}
	return notifier.Notify
}

// NewToastNotifierWithBaseURLFunc is NewToastNotifier with an origin
// resolved lazily at dispatch time (for ephemeral bound ports).
func NewToastNotifierWithBaseURLFunc(cfg *config.Config, baseURLFunc func() string) func(title, message string) {
	if cfg == nil || !cfg.NotificationsEnabled {
		return nil
	}
	notifier := &Notifier{Platform: runtime.GOOS, BaseURLFunc: baseURLFunc}
	return notifier.Toast
}

// NewCompletionNotifierWithBaseURLFunc is NewCompletionNotifier with an
// origin resolved lazily at dispatch time (for ephemeral bound ports).
func NewCompletionNotifierWithBaseURLFunc(cfg *config.Config, baseURLFunc func() string) func(titleName, episodeCode *string) {
	if cfg == nil || !cfg.NotificationsEnabled {
		return nil
	}
	notifier := &Notifier{Platform: runtime.GOOS, BaseURLFunc: baseURLFunc}
	return notifier.Notify
}
