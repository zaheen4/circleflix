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

// Notifier is the best-effort desktop completion notifier: notify-send on
// Linux, a PowerShell WinRT toast on Windows (no cgo), a logged no-op
// elsewhere. Failures are logged, never returned.
type Notifier struct {
	Platform string // runtime.GOOS when empty
	Run      RunCommand
	Timeout  time.Duration
	Logger   *slog.Logger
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

// powershellQuote escapes a value for a PowerShell single-quoted string.
func powershellQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "''") + "'"
}

// windowsToastScript builds the WinRT toast script (ToastText02 template,
// CreateToastNotifier with the CircleFlix AppId). Best effort: an AppId
// without a Start-menu shortcut may have its toast suppressed by Windows;
// that limitation is documented, not worked around.
func windowsToastScript(title, message string) string {
	lines := []string{
		`[Windows.UI.Notifications.ToastNotificationManager, Windows.UI.Notifications, ContentType = WindowsRuntime] > $null`,
		`$Template = [Windows.UI.Notifications.ToastNotificationManager]::GetTemplateContent([Windows.UI.Notifications.ToastTemplateType]::ToastText02)`,
		`$RawXml = [xml] $Template.GetXml()`,
		`($RawXml.toast.visual.binding.text|where {$_.id -eq "1"}).AppendChild($RawXml.CreateTextNode(` + powershellQuote(title) + `)) > $null`,
		`($RawXml.toast.visual.binding.text|where {$_.id -eq "2"}).AppendChild($RawXml.CreateTextNode(` + powershellQuote(message) + `)) > $null`,
		`$SerializedXml = New-Object Windows.Data.Xml.Dom.XmlDocument`,
		`$SerializedXml.LoadXml($RawXml.OuterXml)`,
		`$Toast = [Windows.UI.Notifications.ToastNotification]::new($SerializedXml)`,
		`$Notifier = [Windows.UI.Notifications.ToastNotificationManager]::CreateToastNotifier('CircleFlix')`,
		`$Notifier.Show($Toast)`,
	}
	return strings.Join(lines, "\n")
}

// Notify dispatches one completion notification. It never panics and
// never returns an error; the caller (worker dispatch) is already
// bounded and recovered.
func (n *Notifier) Notify(titleName, episodeCode *string) {
	n.dispatch(NotifyTitle, CompletionMessage(titleName, episodeCode))
}

// Toast dispatches a generic desktop toast (the tray update-check
// outcome shares the completion channel so both land in the same
// OS notification grouping).
func (n *Notifier) Toast(title, message string) {
	n.dispatch(title, message)
}

func (n *Notifier) dispatch(title, message string) {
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
		argv = []string{"powershell", "-NoProfile", "-NonInteractive", "-Command", windowsToastScript(title, message)}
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
func NewToastNotifier(cfg *config.Config) func(title, message string) {
	if cfg == nil || !cfg.NotificationsEnabled {
		return nil
	}
	notifier := &Notifier{Platform: runtime.GOOS}
	return notifier.Toast
}

// NewCompletionNotifier returns the worker's Notify sink, or nil when
// notifications are disabled in config (the documented no-op sink: the
// worker skips dispatch entirely). The CIRCLEFLIX_NOTIFICATIONS kill
// switch is resolved into Config.NotificationsEnabled by config.Load.
func NewCompletionNotifier(cfg *config.Config) func(titleName, episodeCode *string) {
	if cfg == nil || !cfg.NotificationsEnabled {
		return nil
	}
	notifier := &Notifier{Platform: runtime.GOOS}
	return notifier.Notify
}
