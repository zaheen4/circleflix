// Command circleflix is the CircleFlix backend binary. It binds per
// Settings: 127.0.0.1 by default, 0.0.0.0 only in LAN mode. The shell
// package owns the process lifecycle (modes, single instance, tray,
// logs); this command parses flags, loads config, and wires the server.
//
// The "configure" subcommand persists or prints the library path for
// packaging scripts (installer/uninstaller):
//
//	circleflix configure --library <path>
//	circleflix configure --print-library
package main

import (
	"context"
	"database/sql"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	webui "github.com/zaheen4/circleflix/frontend/embed"
	"github.com/zaheen4/circleflix/internal/api"
	"github.com/zaheen4/circleflix/internal/config"
	"github.com/zaheen4/circleflix/internal/db"
	"github.com/zaheen4/circleflix/internal/db/sqlc"
	"github.com/zaheen4/circleflix/internal/downloads"
	"github.com/zaheen4/circleflix/internal/shell"
)

// defaultPort matches the Python backend's Settings default.
const defaultPort = 18765

// version is stamped at build time by packaging/build-go.sh
// (-X main.version=<release tag>). Unstamped dev builds report
// the sentinel "dev" and never prompt for updates.
var version = "dev"

// appVersion returns the stamped version without a leading "v"
// (release tags are vX.Y.Z; the API reports bare X.Y.Z).
func appVersion() string {
	return strings.TrimPrefix(version, "v")
}

var cliVerbs = map[string]bool{
	"doctor": true, "status": true, "list": true,
	"search": true, "open": true, "update": true, "help": true,
	"version": true,
}

func main() {
	if len(os.Args) > 1 && os.Args[1] == "configure" {
		os.Exit(runConfigure(os.Args[2:], config.Options{}, os.Stdout, os.Stderr))
	}
	if len(os.Args) > 1 && (os.Args[1] == "--help" || os.Args[1] == "-h") {
		if scanWantsJSON(os.Args[1:]) {
			os.Exit(runCLI(os.Args[1:], os.Stdout, os.Stderr))
		}
		printTo(os.Stdout, "%s", cliHelp)
		os.Exit(0)
	}
	if len(os.Args) > 1 && (os.Args[1] == "--version" || os.Args[1] == "-version") {
		if scanWantsJSON(os.Args[1:]) {
			os.Exit(runCLI(append([]string{"version"}, os.Args[2:]...), os.Stdout, os.Stderr))
		}
		printTo(os.Stdout, "circleflix %s\n", appVersion())
		os.Exit(0)
	}
	if len(os.Args) > 1 && cliVerbs[os.Args[1]] {
		os.Exit(runCLI(os.Args[1:], os.Stdout, os.Stderr))
	}
	logger := slog.New(slog.NewJSONHandler(os.Stderr, nil))
	if err := run(context.Background(), logger); err != nil {
		logger.Error("circleflix exited with error", "error", err)
		os.Exit(1)
	}
}

const configureUsage = `usage: circleflix configure [--library <path>] [--onboarded[=true|false]] | --print-library | --print-onboarded

  --library <path>  persist the library path to config.json
  --onboarded       mark first-run setup complete (seeding control for
                    installers: upgrades set it so the wizard never
                    appears; fresh installs leave it unset)
  --print-library   print the effective library path
  --print-onboarded print whether first-run setup is complete
`

// runConfigure implements the configure subcommand. It returns the
// process exit code: 0 on success, 1 on load/save errors, 2 on usage
// errors. Loading uses config.Load, so directory resolution (env
// overrides, portable marker) and env precedence match server startup.
// printTo writes formatted output, ignoring write errors (closed pipes
// from the calling installer are not actionable here).
func printTo(w io.Writer, format string, args ...any) {
	_, _ = fmt.Fprintf(w, format, args...)
}

func runConfigure(args []string, loadOpts config.Options, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("configure", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() { printTo(stderr, "%s", configureUsage) }
	library := fs.String("library", "", "library path to persist")
	onboarded := fs.Bool("onboarded", false, "mark first-run setup complete")
	printLibrary := fs.Bool("print-library", false, "print the effective library path")
	printOnboarded := fs.Bool("print-onboarded", false, "print whether first-run setup is complete")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() > 0 {
		printTo(stderr, "configure: unexpected argument %q\n", fs.Arg(0))
		fs.Usage()
		return 2
	}
	librarySet := false
	onboardedSet := false
	fs.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "library":
			librarySet = true
		case "onboarded":
			onboardedSet = true
		}
	})
	switch {
	case *printLibrary && *printOnboarded:
		printTo(stderr, "configure: --print-library and --print-onboarded are mutually exclusive\n")
		return 2
	case (*printLibrary || *printOnboarded) && (librarySet || onboardedSet):
		printTo(stderr, "configure: print flags are mutually exclusive with --library/--onboarded\n")
		return 2
	case !librarySet && !onboardedSet && !*printLibrary && !*printOnboarded:
		fs.Usage()
		return 2
	case librarySet && strings.TrimSpace(*library) == "":
		printTo(stderr, "configure: --library requires a non-empty path\n")
		return 2
	}

	cfg, err := config.Load(loadOpts)
	if err != nil {
		printTo(stderr, "configure: load config: %v\n", err)
		return 1
	}
	if *printLibrary {
		printTo(stdout, "%s\n", cfg.LibraryPath)
		return 0
	}
	if *printOnboarded {
		printTo(stdout, "%t\n", cfg.Onboarded)
		return 0
	}
	if librarySet {
		cfg.LibraryPath = loadOpts.ExpandUserPath(*library)
	}
	if onboardedSet {
		cfg.Onboarded = *onboarded
	}
	if err := cfg.Save(); err != nil {
		printTo(stderr, "configure: save config: %v\n", err)
		return 1
	}
	if librarySet {
		printTo(stdout, "library_path=%s\n", cfg.LibraryPath)
	}
	if onboardedSet {
		printTo(stdout, "onboarded=%t\n", cfg.Onboarded)
	}
	return 0
}

// runCleanups runs cleanup hooks in reverse order.
func runCleanups(cleanups []func(context.Context), ctx context.Context) {
	for i := len(cleanups) - 1; i >= 0; i-- {
		cleanups[i](ctx)
	}
}

// resolvePort applies, lowest precedence first: default, CIRCLEFLIX_PORT,
// the -port flag when explicitly set. Port 0 is allowed and means the
// OS picks an ephemeral port (reported by /api/health).
func resolvePort(flagPort int, flagSet bool) (int, error) {
	port := defaultPort
	if raw := os.Getenv("CIRCLEFLIX_PORT"); raw != "" {
		envPort, err := strconv.Atoi(raw)
		if err != nil {
			return 0, fmt.Errorf("parse CIRCLEFLIX_PORT %q: %w", raw, err)
		}
		port = envPort
	}
	if flagSet {
		port = flagPort
	}
	if port < 0 || port > 65535 {
		return 0, fmt.Errorf("port %d out of range 0-65535", port)
	}
	return port, nil
}

func run(ctx context.Context, logger *slog.Logger) error {
	mode := shell.ParseMode(os.Args[1:])

	fs := flag.NewFlagSet("circleflix", flag.ContinueOnError)
	flagPort := fs.Int("port", defaultPort, "port to listen on (0 selects an ephemeral port)")
	flagLAN := fs.Bool("lan", false, "bind on all interfaces (LAN mode)")
	fs.SetOutput(os.Stderr)
	// Mode flags (--background/--console) are parsed above, not here.
	if err := fs.Parse(shell.StripModeArgs(os.Args[1:])); err != nil {
		return fmt.Errorf("parse flags: %w", err)
	}
	if *flagLAN {
		// Same ordering as the Python shell/serve(): the env var must be
		// set before Settings construction so bind resolution sees it.
		if err := os.Setenv("CIRCLEFLIX_LAN", "1"); err != nil {
			return fmt.Errorf("enable LAN mode: %w", err)
		}
	}
	flagSet := false
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "port" {
			flagSet = true
		}
	})
	port, err := resolvePort(*flagPort, flagSet)
	if err != nil {
		return err
	}

	cfg, err := config.Load(config.Options{})
	if err != nil {
		return fmt.Errorf("load config: %w", err)
	}
	bindPort := cfg.Port
	if flagSet {
		bindPort = port
	}
	if bindPort < 0 || bindPort > 65535 {
		return fmt.Errorf("port %d out of range 0-65535", bindPort)
	}
	// Toast click activation always targets the local UI, whatever
	// interface the server bound to. The port is resolved lazily
	// because Startup runs before Listen (and bindPort may be 0).
	var boundPort atomic.Int32
	boundPort.Store(int32(bindPort))
	toastBaseURL := func() string {
		return fmt.Sprintf("http://127.0.0.1:%d", boundPort.Load())
	}
	// Resources created by the startup hook run only after the
	// single-instance classification: a duplicate launch creates nothing.
	logPath := shell.LogFilePath(cfg.StateDir)
	serverLogger := logger
	var (
		sqldb  *sql.DB
		worker *downloads.Worker
		dbInfo db.OpenInfo
	)
	startup := func() (func(context.Context), error) {
		var cleanups []func(context.Context)
		if cfg.DBPath != ":memory:" {
			if err := os.MkdirAll(filepath.Dir(cfg.DBPath), 0o750); err != nil {
				return nil, fmt.Errorf("create db dir: %w", err)
			}
		}
		if logWriter, err := shell.NewRotatingWriter(logPath, shell.DefaultLogMaxBytes, shell.DefaultLogBackups); err != nil {
			logger.Warn("cannot open log file", "error", err)
		} else {
			var out io.Writer = logWriter
			if mode == shell.ModeConsole {
				out = shell.Tee(os.Stdout, logWriter)
			}
			serverLogger = slog.New(slog.NewTextHandler(out, nil))
			cleanups = append(cleanups, func(context.Context) { _ = logWriter.Close() })
		}
		if legacy := config.LegacyConfigFiles(cfg.ConfigDir); len(legacy) > 0 {
			serverLogger.Warn("legacy config files ignored (settings now live in config.json / environment); migrate values in Settings or env vars",
				"files", legacy, "config_dir", cfg.ConfigDir)
		}
		openedDB, info, err := db.OpenWithInfo(ctx, cfg.DBPath)
		if err != nil {
			runCleanups(cleanups, ctx)
			return nil, fmt.Errorf("open database: %w", err)
		}
		sqldb = openedDB
		dbInfo = info
		if cfg.DBPath != ":memory:" {
			if err := os.Chmod(cfg.DBPath, 0o600); err != nil {
				serverLogger.Warn("cannot chmod database file", "error", err)
			}
		}
		cleanups = append(cleanups, func(context.Context) { _ = sqldb.Close() })
		if info.ReadOnly {
			// Downgrade open: browse only. No worker, no migration
			// run, no writes of any kind from this process.
			serverLogger.Warn("database schema is newer than this CircleFlix; serving read-only",
				"schema_version", info.SchemaVersion, "latest_known", info.LatestKnown)
			return func(c context.Context) { runCleanups(cleanups, c) }, nil
		}
		startedWorker := downloads.NewWorker(cfg, sqlc.New(sqldb), downloads.NewClient(cfg.Aria2cPath), downloads.Options{Logger: serverLogger, DB: sqldb, Notify: downloads.NewCompletionNotifierWithBaseURLFunc(cfg, toastBaseURL)})
		if err := startedWorker.Start(ctx); err != nil {
			runCleanups(cleanups, ctx)
			return nil, fmt.Errorf("start download worker: %w", err)
		}
		// A library move planned before the last restart runs now that
		// the new path is live (no-op when nothing is pending).
		go startedWorker.RunLibraryMigration(ctx)
		worker = startedWorker
		cleanups = append(cleanups, func(c context.Context) { _ = worker.Stop(c) })
		return func(c context.Context) { runCleanups(cleanups, c) }, nil
	}

	restartCh := make(chan struct{}, 1)
	requestRestart := func() {
		select {
		case restartCh <- struct{}{}:
		default:
		}
	}

	app := shell.New(shell.Options{
		Mode:          mode,
		Host:          cfg.Host(),
		Port:          bindPort,
		StateDir:      cfg.StateDir,
		LogPath:       logPath,
		LibraryPath:   cfg.LibraryPath,
		Logger:        logger,
		Notify:        downloads.NewToastNotifierWithBaseURLFunc(cfg, toastBaseURL),
		Restart:       shell.DefaultRestart(os.Args[1:]),
		RestartSignal: restartCh,
		Startup:       startup,
	})
	return app.Run(ctx, func(port int) (http.Handler, func(context.Context)) {
		boundPort.Store(int32(port))
		server := api.NewServer(api.Deps{
			Port:            port,
			Config:          cfg,
			Queries:         sqlc.New(sqldb),
			Logger:          serverLogger,
			Worker:          worker,
			Restart:         requestRestart,
			DB:              sqldb,
			ReadOnlyDB:      dbInfo.ReadOnly,
			DBSchemaVersion: dbInfo.SchemaVersion,
			DBLatestKnown:   dbInfo.LatestKnown,
			AppVersion:      appVersion(),
		})
		// Weekly update check in the background: no-op for dev
		// builds and when disabled in settings; gated to at most
		// one fetch per week by the persisted last-checked time.
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			server.AutoUpdateCheck(ctx)
		}()
		go server.StartupSweep()
		return server.Handler(webui.FS), server.Close
	})
}
