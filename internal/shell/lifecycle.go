package shell

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

const (
	// ReadyTimeout bounds how long the server may take to answer health.
	ReadyTimeout = 10 * time.Second
	// ReadyPollInterval mirrors HEALTH_POLL_INTERVAL_SECONDS.
	ReadyPollInterval = 100 * time.Millisecond
	// RestartHandoffWait bounds waiting for a restarting instance to
	// release the single-instance guard.
	RestartHandoffWait = 10 * time.Second
	// ShutdownTimeout bounds graceful HTTP shutdown.
	ShutdownTimeout = 5 * time.Second

	// LANWarning mirrors app.main.LAN_WARNING.
	LANWarning = "WARNING: CircleFlix LAN mode enabled: binding 0.0.0.0 - anyone on your network can use this app (no auth in v1)."

	releasesURL = "https://github.com/zaheen4/circleflix/releases"
)

// Handler builds the HTTP handler for the bound port and returns an
// optional cleanup for server-owned resources (nil when none).
type Handler func(port int) (http.Handler, func(context.Context))

// Options configures an App. Zero values get production defaults.
type Options struct {
	Mode        Mode
	Host        string
	Port        int
	StateDir    string
	LogPath     string
	LibraryPath string
	Logger      *slog.Logger

	// Injectable seams (tests); nil means the production implementation.
	Probe    ProbeFunc
	Guard    InstanceGuard
	Tray     Tray
	OpenURL  func(string) bool
	OpenPath func(string) bool
	// Notify shows a desktop toast (title, message) for tray action
	// outcomes; nil leaves only the tray tooltip feedback.
	Notify  func(title, message string)
	Restart func() error
	// RestartSignal, when set, fires the same restart as the tray item
	// (the web UI's POST /api/system/restart sends on it).
	RestartSignal <-chan struct{}
	// Startup runs after the single-instance classification and before the
	// listener (DB open, worker start, log file). A duplicate instance never
	// reaches it, so a second launch has no state-dir side effects. The
	// returned cleanup runs on every later exit path.
	Startup         func() (func(context.Context), error)
	ReadyTimeout    time.Duration
	ReadyPoll       time.Duration
	ShutdownTimeout time.Duration
}

// App is the process lifecycle around one HTTP server.
type App struct {
	opts Options
}

// New fills defaults and returns the lifecycle.
func New(opts Options) *App {
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	if opts.Probe == nil {
		opts.Probe = DefaultProbe
	}
	if opts.Guard == nil {
		opts.Guard = NewInstanceGuard(opts.StateDir)
	}
	if opts.Tray == nil {
		opts.Tray = NewTray()
	}
	if opts.OpenURL == nil {
		opts.OpenURL = OpenURL
	}
	if opts.OpenPath == nil {
		opts.OpenPath = OpenPath
	}
	if opts.ReadyTimeout <= 0 {
		opts.ReadyTimeout = ReadyTimeout
	}
	if opts.ReadyPoll <= 0 {
		opts.ReadyPoll = ReadyPollInterval
	}
	if opts.ShutdownTimeout <= 0 {
		opts.ShutdownTimeout = ShutdownTimeout
	}
	return &App{opts: opts}
}

// URL is the loopback UI URL for port.
func URL(port int) string {
	return fmt.Sprintf("http://127.0.0.1:%d/", port)
}

// DuplicateAction is what a second instance does when the guard is held.
type DuplicateAction int

const (
	// DuplicateOpenBrowser: a healthy CircleFlix answers; open the UI
	// (unless the mode suppresses it) and exit 0.
	DuplicateOpenBrowser DuplicateAction = iota
	// DuplicateFailFast: a foreign application owns the port.
	DuplicateFailFast
	// DuplicateStart: nothing answers; the guard holder is starting or
	// stopping, so wait briefly for the handoff.
	DuplicateStart
)

// ClassifyDuplicate maps a health probe to the second-instance action,
// mirroring circleflix_app.main: CircleFlix answer -> open browser and
// exit 0; anything else answering -> fail fast; free -> (retry).
func ClassifyDuplicate(status ProbeStatus) DuplicateAction {
	switch status {
	case ProbeCircleFlix:
		return DuplicateOpenBrowser
	case ProbeBusy:
		return DuplicateFailFast
	default:
		return DuplicateStart
	}
}

// Run owns the lifecycle: single-instance gate, health classification,
// bind, serve, browser open, tray, shutdown. It returns nil for the
// "already running" and normal-signal paths, and an error otherwise.
func (a *App) Run(ctx context.Context, build Handler) error {
	opts := a.opts
	logger := opts.Logger

	if opts.Host == "0.0.0.0" {
		logger.Warn(LANWarning)
	}

	// Probe before taking the guard (Python circleflix_app.main probes
	// before creating the app): a duplicate launch must not create the
	// state dir, lock file, database, or log.
	switch opts.Probe(ctx, opts.Port) {
	case ProbeCircleFlix:
		logger.Info("CircleFlix is already running", "port", opts.Port)
		if opts.Mode.OpensBrowser() {
			opts.OpenURL(URL(opts.Port))
		}
		return nil
	case ProbeBusy:
		return PortInUseError(opts.Port, opts.LogPath)
	}

	acquired, err := opts.Guard.Acquire(0)
	if err != nil {
		return err
	}
	if !acquired {
		switch ClassifyDuplicate(opts.Probe(ctx, opts.Port)) {
		case DuplicateOpenBrowser:
			logger.Info("CircleFlix is already running", "port", opts.Port)
			if opts.Mode.OpensBrowser() {
				opts.OpenURL(URL(opts.Port))
			}
			return nil
		case DuplicateFailFast:
			return PortInUseError(opts.Port, opts.LogPath)
		default:
			// Guard held but nothing answers: a restarting instance is
			// between stopping its server and exiting.
			acquired, err = opts.Guard.Acquire(RestartHandoffWait)
			if err != nil {
				return err
			}
			if !acquired {
				return fmt.Errorf("another CircleFlix instance is still starting or stopping; try again in a moment (details: %s)", opts.LogPath)
			}
		}
	}
	defer opts.Guard.Release()

	// A different CircleFlix build (for example the Python app) may hold
	// the port even though our guard was free.
	switch opts.Probe(ctx, opts.Port) {
	case ProbeCircleFlix:
		logger.Info("CircleFlix is already running", "port", opts.Port)
		if opts.Mode.OpensBrowser() {
			opts.OpenURL(URL(opts.Port))
		}
		return nil
	case ProbeBusy:
		return PortInUseError(opts.Port, opts.LogPath)
	}

	if opts.Startup != nil {
		cleanup, err := opts.Startup()
		if err != nil {
			return err
		}
		if cleanup != nil {
			defer cleanup(context.Background())
		}
	}

	ln, err := Listen(opts.Host, opts.Port)
	if err != nil {
		// TOCTOU: something claimed the port between probe and bind.
		logger.Error("bind failed after a free probe", "error", err)
		return PortInUseError(opts.Port, opts.LogPath)
	}
	port := opts.Port
	if addr, ok := ln.Addr().(*net.TCPAddr); ok {
		port = addr.Port
	}
	url := URL(port)

	handler, cleanup := build(port)
	if cleanup != nil {
		defer cleanup(context.Background())
	}
	srv := &http.Server{Handler: handler, ReadHeaderTimeout: 10 * time.Second}
	serveErr := make(chan error, 1)
	go func() {
		err := srv.Serve(ln)
		if errors.Is(err, http.ErrServerClosed) {
			err = nil
		}
		serveErr <- err
	}()

	ctx, stopSignals := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stopSignals()

	if !WaitUntilReady(ctx, port, opts.Probe, opts.ReadyTimeout, opts.ReadyPoll) {
		shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), opts.ShutdownTimeout)
		_ = srv.Shutdown(shutdownCtx)
		cancel()
		return fmt.Errorf("server did not become healthy within %s (details: %s)", opts.ReadyTimeout, opts.LogPath)
	}
	logger.Info("CircleFlix listening", "url", url, "port", port)
	if opts.Mode.OpensBrowser() {
		opts.OpenURL(url)
	}

	quit := make(chan struct{})
	var quitOnce sync.Once
	requestQuit := func() {
		quitOnce.Do(func() { close(quit) })
	}
	var restarting atomic.Bool
	restartDone := make(chan struct{})

	// Signals and a dying server both end the lifecycle. A restart in
	// progress owns the exit: the serve goroutine must not race ahead of
	// the relaunch (the replacement process waits on the guard handoff).
	go func() {
		<-ctx.Done()
		requestQuit()
	}()
	go func() {
		if err := <-serveErr; err != nil {
			logger.Error("http server stopped", "error", err)
		}
		if !restarting.Load() {
			requestQuit()
		}
	}()

	shutdown := func() {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), opts.ShutdownTimeout)
		defer cancel()
		if err := srv.Shutdown(shutdownCtx); err != nil {
			logger.Warn("http shutdown", "error", err)
		}
	}

	// Restart replaces the process instead of rebuilding the server in
	// place: the tray's event loop cannot be torn down and re-run in the
	// same process (systray.Quit is once-only), and a fresh process is
	// exactly what the Python shell does. The server is stopped first so
	// the replacement's probe sees a free port.
	restart := func() {
		if !restarting.CompareAndSwap(false, true) {
			return
		}
		shutdown()
		if opts.Restart != nil {
			if err := opts.Restart(); err != nil {
				logger.Warn("tray restart relaunch failed", "error", err)
			}
		}
		close(restartDone)
		requestQuit()
	}
	if opts.RestartSignal != nil {
		go func() {
			<-opts.RestartSignal
			restart()
		}()
	}
	quitAction := func() {
		requestQuit()
	}

	trayActive := false
	if opts.Mode.RunsTray() {
		actions := TrayActions{
			OpenApp:      func() { opts.OpenURL(url) },
			OpenLibrary:  func() { opts.OpenPath(opts.LibraryPath) },
			ViewLog:      func() { opts.OpenPath(opts.LogPath) },
			CheckUpdates: func() { a.checkUpdates(ctx, port) },
			Restart:      restart,
			Quit:         quitAction,
		}
		trayErr := make(chan error, 1)
		go func() { trayErr <- opts.Tray.Run(actions, TrayOptions{URL: url, Tooltip: "CircleFlix"}) }()
		trayActive = true
		go func() {
			err := <-trayErr
			if errors.Is(err, ErrTrayUnavailable) {
				logger.Debug("tray unavailable; running in the background")
			} else if err != nil {
				logger.Warn("tray stopped; running in the background", "error", err)
			}
		}()
	}

	<-quit
	if restarting.Load() {
		// Run must not return before the replacement has been launched:
		// main() exits on return, and an exiting process would cancel the
		// pending relaunch. Bounded so a wedged Restart cannot hang exit.
		select {
		case <-restartDone:
		case <-time.After(RestartHandoffWait):
			logger.Warn("tray restart did not complete in time", "wait", RestartHandoffWait)
		}
	}
	if trayActive {
		opts.Tray.Stop()
	}
	shutdown()
	logger.Info("CircleFlix stopped")
	return nil
}

// trayNotifier is implemented by trays that can surface a transient
// message (the Windows tray swaps its tooltip text). Optional: tray
// implementations without it simply skip the visual feedback.
type trayNotifier interface {
	Notify(message string)
}

func (a *App) notifyTray(message string) {
	if a.opts.Notify != nil {
		a.opts.Notify("CircleFlix", message)
	}
	if n, ok := a.opts.Tray.(trayNotifier); ok {
		n.Notify(message)
	}
}

// checkUpdates asks the local API for a manual update check and makes
// the outcome visible via a tray notification. Silence on "up to
// date" reads as failure to the user who just clicked the menu item,
// so every outcome produces feedback — but the browser is only opened
// when there is somewhere useful to go: the app itself when an update
// is available (its banner carries the install button and release
// notes link), the release page only as a failure fallback.
func (a *App) checkUpdates(ctx context.Context, port int) {
	logger := a.opts.Logger
	client := &http.Client{
		Transport: &http.Transport{Proxy: nil},
		Timeout:   5 * time.Second,
	}
	fail := func(err error) {
		logger.Warn("update check failed", "error", err)
		a.notifyTray("Couldn't check for updates")
		a.opts.OpenURL(releasesURL)
	}
	endpoint := fmt.Sprintf("http://127.0.0.1:%d/api/settings/update-check/now", port)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, nil)
	if err != nil {
		fail(err)
		return
	}
	resp, err := client.Do(req)
	if err != nil {
		fail(err)
		return
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		logger.Info("update check endpoint not available; opening releases page")
		a.opts.OpenURL(releasesURL)
		return
	}
	var payload struct {
		CurrentVersion  string  `json:"current_version"`
		LatestVersion   *string `json:"latest_version"`
		UpdateAvailable bool    `json:"update_available"`
		ReleaseURL      *string `json:"release_url"`
		Error           *string `json:"error"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		fail(err)
		return
	}
	switch {
	case payload.Error != nil:
		logger.Info("update check failed", "error", *payload.Error)
		a.notifyTray("Couldn't check for updates")
	case payload.UpdateAvailable && payload.ReleaseURL != nil && strings.HasPrefix(*payload.ReleaseURL, "https://"):
		logger.Info("update available", "latest", *payload.LatestVersion)
		if payload.LatestVersion != nil {
			a.notifyTray("Update available: " + *payload.LatestVersion)
		}
		// Open the app, not the release page: the banner there has
		// the in-app install button (and the release link beside
		// it) for every install kind that supports it.
		a.opts.OpenURL(fmt.Sprintf("http://127.0.0.1:%d/", port))
	default:
		logger.Info("CircleFlix is up to date")
		current := payload.CurrentVersion
		if current == "" && payload.LatestVersion != nil {
			current = *payload.LatestVersion
		}
		if current != "" {
			a.notifyTray("You're up to date (" + current + ")")
		} else {
			a.notifyTray("You're up to date")
		}
	}
}

// DefaultRestart returns a Restart that relaunches this executable in the
// background with the same user arguments. The caller must have stopped
// the server first.
func DefaultRestart(args []string) func() error {
	return func() error {
		exe, err := os.Executable()
		if err != nil {
			return fmt.Errorf("locate executable: %w", err)
		}
		cmd := exec.Command(exe, RelaunchArgs(args)...)
		if err := cmd.Start(); err != nil {
			return fmt.Errorf("relaunch %s: %w", exe, err)
		}
		return nil
	}
}
