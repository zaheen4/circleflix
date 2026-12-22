package api

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/zaheen4/circleflix/internal/config"
	"github.com/zaheen4/circleflix/internal/db"
	"github.com/zaheen4/circleflix/internal/db/sqlc"
)

// Bundled tools beside the executable win over PATH in production wiring
// (G4-03): playback Probes.FrozenExeDir and streaming ToolOptions are set
// from the running executable's directory.
func TestBundledToolsWiredFromExeDir(t *testing.T) {
	bundleDir := t.TempDir()
	exe := ""
	if runtime.GOOS == "windows" {
		exe = ".exe"
	}
	for _, rel := range []string{
		filepath.Join("mpv", "mpv"+exe),
		filepath.Join("ffmpeg", "ffmpeg"+exe),
		filepath.Join("ffmpeg", "ffprobe"+exe),
	} {
		p := filepath.Join(bundleDir, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	origExecutableDir := executableDir
	executableDir = func() string { return bundleDir }
	defer func() { executableDir = origExecutableDir }()
	// Empty PATH: both stages must fall through to the bundled candidates.
	emptyPath := t.TempDir()
	t.Setenv("PATH", emptyPath)
	t.Setenv("CIRCLEFLIX_FFMPEG", "")
	t.Setenv("CIRCLEFLIX_FFPROBE", "")

	root := t.TempDir()
	cfg := &config.Config{
		ConfigDir:   filepath.Join(root, "config"),
		StateDir:    filepath.Join(root, "state"),
		LibraryPath: filepath.Join(root, "library"),
		Port:        18765,
		PlayerMode:  "auto",
	}
	if err := os.MkdirAll(cfg.LibraryPath, 0o755); err != nil {
		t.Fatal(err)
	}
	sqldb, err := db.Open(context.Background(), ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sqldb.Close() })
	srv := NewServer(Deps{
		Port: 18765, Config: cfg, Queries: sqlc.New(sqldb),
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})

	if got := srv.deps.StreamCache.FFmpeg(); got == nil || *got != filepath.Join(bundleDir, "ffmpeg", "ffmpeg"+exe) {
		t.Errorf("bundled ffmpeg = %v, want %q", got, filepath.Join(bundleDir, "ffmpeg", "ffmpeg"+exe))
	}
	if got := srv.deps.StreamCache.FFprobe(); got == nil || *got != filepath.Join(bundleDir, "ffmpeg", "ffprobe"+exe) {
		t.Errorf("bundled ffprobe = %v, want %q", got, filepath.Join(bundleDir, "ffmpeg", "ffprobe"+exe))
	}

	handler := srv.Handler(fstest.MapFS{"index.html": {Data: []byte("x")}})
	rec := doPlayback(handler, http.MethodGet, "/api/settings", "", loopbackAddr)
	if rec.Code != http.StatusOK {
		t.Fatalf("settings = %d (%s)", rec.Code, rec.Body.String())
	}
	// On Windows the OS file association legitimately outranks the
	// bundled player in detection order (documented precedence), so
	// only assert bundled-mpv detection where no association exists.
	if runtime.GOOS != "windows" {
		if !strings.Contains(rec.Body.String(), `"source":"bundled"`) {
			t.Errorf("detected source not bundled: %s", rec.Body.String())
		}
		wantBinary := filepath.Join(bundleDir, "mpv", "mpv"+exe)
		if !strings.Contains(rec.Body.String(), `"binary":"`+wantBinary+`"`) {
			t.Errorf("detected binary not bundled mpv %q: %s", wantBinary, rec.Body.String())
		}
	}
}
