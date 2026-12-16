// Command circleflix is the CircleFlix backend binary. It binds per
// Settings: 127.0.0.1 by default, 0.0.0.0 only in LAN mode.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"syscall"
	"time"

	"github.com/zaheen4/circleflix/frontend/embed"
	"github.com/zaheen4/circleflix/internal/api"
	"github.com/zaheen4/circleflix/internal/config"
	"github.com/zaheen4/circleflix/internal/db"
	"github.com/zaheen4/circleflix/internal/db/sqlc"
	"github.com/zaheen4/circleflix/internal/downloads"
)

// defaultPort matches the Python backend's Settings default.
const defaultPort = 18765

// shutdownTimeout bounds graceful HTTP shutdown after SIGINT/SIGTERM.
const shutdownTimeout = 5 * time.Second

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stderr, nil))
	if err := run(context.Background(), logger); err != nil {
		logger.Error("circleflix exited with error", "error", err)
		os.Exit(1)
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
	fs := flag.NewFlagSet("circleflix", flag.ContinueOnError)
	flagPort := fs.Int("port", defaultPort, "port to listen on (0 selects an ephemeral port)")
	fs.SetOutput(os.Stderr)
	if err := fs.Parse(os.Args[1:]); err != nil {
		return fmt.Errorf("parse flags: %w", err)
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

	cfg, _, err := config.Load(config.Options{})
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
	if cfg.DBPath != ":memory:" {
		if err := os.MkdirAll(filepath.Dir(cfg.DBPath), 0o755); err != nil {
			return fmt.Errorf("create db dir: %w", err)
		}
	}
	sqldb, err := db.Open(ctx, cfg.DBPath)
	if err != nil {
		return fmt.Errorf("open database: %w", err)
	}
	defer func() { _ = sqldb.Close() }()

	worker := downloads.NewWorker(cfg, sqlc.New(sqldb), downloads.NewClient(cfg.Aria2cPath), downloads.Options{Logger: logger, DB: sqldb})
	if err := worker.Start(ctx); err != nil {
		return fmt.Errorf("start download worker: %w", err)
	}
	defer func() { _ = worker.Stop(context.Background()) }()

	ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()

	var lc net.ListenConfig
	ln, err := lc.Listen(ctx, "tcp", net.JoinHostPort(cfg.Host(), strconv.Itoa(bindPort)))
	if err != nil {
		return fmt.Errorf("listen on %s:%d: %w", cfg.Host(), bindPort, err)
	}
	tcpAddr, ok := ln.Addr().(*net.TCPAddr)
	if !ok {
		_ = ln.Close()
		return fmt.Errorf("listen address %q is not a TCP address", ln.Addr().String())
	}
	actualPort := tcpAddr.Port

	server := api.NewServer(api.Deps{
		Port:    actualPort,
		Config:  cfg,
		Queries: sqlc.New(sqldb),
		Logger:  logger,
		Worker:  worker,
		DB:      sqldb,
	})
	defer func() { server.Close(context.Background()) }()
	srv := &http.Server{
		Addr:              ln.Addr().String(),
		Handler:           server.Handler(webui.FS),
		ReadHeaderTimeout: 10 * time.Second,
	}

	errCh := make(chan error, 1)
	go func() {
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
			return
		}
		errCh <- nil
	}()

	logger.Info("circleflix listening", "addr", ln.Addr().String(), "port", actualPort)

	select {
	case err := <-errCh:
		if err != nil {
			return fmt.Errorf("serve http: %w", err)
		}
		return nil
	case <-ctx.Done():
		logger.Info("shutdown requested")
	}

	shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), shutdownTimeout)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		return fmt.Errorf("shutdown http server: %w", err)
	}
	if err := <-errCh; err != nil {
		return fmt.Errorf("serve http: %w", err)
	}
	logger.Info("circleflix stopped")
	return nil
}
