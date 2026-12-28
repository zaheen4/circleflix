//go:build !windows

package playback

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// shortTempDir avoids t.TempDir's long, test-name-derived path so unix
// socket paths stay under the sun_path length limit.
func shortTempDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "cfs-")
	if err != nil {
		t.Fatalf("temp dir: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

func makeUnixSocket(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir for socket %s: %v", path, err)
	}
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		t.Fatalf("listen %s: %v", path, err)
	}
	ln.SetUnlinkOnClose(false)
	if err := ln.Close(); err != nil {
		t.Fatalf("close listener %s: %v", path, err)
	}
}

func TestLaunchEnvWithFillsSessionFromRuntimeDirs(t *testing.T) {
	runtimeDir := shortTempDir(t)
	x11Dir := shortTempDir(t)
	signature := "sig"
	makeUnixSocket(t, filepath.Join(runtimeDir, "wayland-1"))
	if err := os.WriteFile(filepath.Join(runtimeDir, "wayland-1.lock"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	makeUnixSocket(t, filepath.Join(runtimeDir, "bus"))
	makeUnixSocket(t, filepath.Join(runtimeDir, "hypr", signature, ".socket.sock"))
	makeUnixSocket(t, filepath.Join(x11Dir, "X0"))
	makeUnixSocket(t, filepath.Join(x11Dir, "X0_"))

	got := envMap(launchEnvWith(map[string]string{"HOME": "/home/user"}, sessionDirs{
		runtime: runtimeDir,
		x11:     x11Dir,
	}))
	want := map[string]string{
		"HOME":                        "/home/user",
		"XDG_RUNTIME_DIR":             runtimeDir,
		"WAYLAND_DISPLAY":             "wayland-1",
		"DISPLAY":                     ":0",
		"HYPRLAND_INSTANCE_SIGNATURE": signature,
		"DBUS_SESSION_BUS_ADDRESS":    "unix:path=" + filepath.Join(runtimeDir, "bus"),
	}
	for key, value := range want {
		if got[key] != value {
			t.Errorf("%s = %q, want %q", key, got[key], value)
		}
	}
}

func TestLaunchEnvWithPreservesExistingSessionVariables(t *testing.T) {
	runtimeDir := shortTempDir(t)
	x11Dir := shortTempDir(t)
	makeUnixSocket(t, filepath.Join(runtimeDir, "wayland-1"))
	makeUnixSocket(t, filepath.Join(runtimeDir, "bus"))
	makeUnixSocket(t, filepath.Join(runtimeDir, "hypr", "other", ".socket.sock"))
	makeUnixSocket(t, filepath.Join(x11Dir, "X0"))

	base := map[string]string{
		"XDG_RUNTIME_DIR":             "/custom/runtime",
		"WAYLAND_DISPLAY":             "wayland-9",
		"DISPLAY":                     ":7",
		"HYPRLAND_INSTANCE_SIGNATURE": "existing-sig",
		"DBUS_SESSION_BUS_ADDRESS":    "unix:path=/custom/bus",
	}
	got := envMap(launchEnvWith(base, sessionDirs{runtime: runtimeDir, x11: x11Dir}))
	for key, want := range base {
		if got[key] != want {
			t.Errorf("%s = %q, want existing %q", key, got[key], want)
		}
	}
}

func TestLaunchEnvWithLeavesMissingVarsWhenNoSessionExists(t *testing.T) {
	runtimeDir := shortTempDir(t)
	x11Dir := shortTempDir(t)

	got := envMap(launchEnvWith(map[string]string{"HOME": "/home/user"}, sessionDirs{
		runtime: runtimeDir,
		x11:     x11Dir,
	}))
	for _, key := range []string{"WAYLAND_DISPLAY", "DISPLAY", "HYPRLAND_INSTANCE_SIGNATURE", "DBUS_SESSION_BUS_ADDRESS"} {
		if _, ok := got[key]; ok {
			t.Errorf("%s unexpectedly set to %q", key, got[key])
		}
	}
	if got["XDG_RUNTIME_DIR"] != runtimeDir {
		t.Errorf("XDG_RUNTIME_DIR = %q, want %q", got["XDG_RUNTIME_DIR"], runtimeDir)
	}
}

func TestLaunchEnvWithPrefersNewestWaylandSocket(t *testing.T) {
	runtimeDir := shortTempDir(t)
	x11Dir := shortTempDir(t)
	oldSocket := filepath.Join(runtimeDir, "wayland-0")
	newSocket := filepath.Join(runtimeDir, "wayland-1")
	makeUnixSocket(t, oldSocket)
	makeUnixSocket(t, newSocket)
	oldTime := time.Now().Add(-time.Hour)
	newTime := time.Now()
	if err := os.Chtimes(oldSocket, oldTime, oldTime); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(newSocket, newTime, newTime); err != nil {
		t.Fatal(err)
	}

	got := envMap(launchEnvWith(nil, sessionDirs{runtime: runtimeDir, x11: x11Dir}))
	if got["WAYLAND_DISPLAY"] != "wayland-1" {
		t.Errorf("WAYLAND_DISPLAY = %q, want newest wayland-1", got["WAYLAND_DISPLAY"])
	}
}

func TestLaunchEnvUsesRuntimeDirFromEnvironment(t *testing.T) {
	runtimeDir := shortTempDir(t)
	makeUnixSocket(t, filepath.Join(runtimeDir, "wayland-3"))
	t.Setenv("XDG_RUNTIME_DIR", runtimeDir)

	got := envMap(launchEnv([]string{"XDG_RUNTIME_DIR=" + runtimeDir, "DISPLAY=:9"}))
	if got["WAYLAND_DISPLAY"] != "wayland-3" {
		t.Errorf("WAYLAND_DISPLAY = %q, want wayland-3", got["WAYLAND_DISPLAY"])
	}
	if got["DISPLAY"] != ":9" {
		t.Errorf("DISPLAY = %q, want preserved :9", got["DISPLAY"])
	}
}

func TestActivateSpawnedWindowUsesLuaFocusWithLegacyFallback(t *testing.T) {
	binDir := shortTempDir(t)
	logPath := filepath.Join(binDir, "hyprctl.log")
	script := `#!/bin/sh
echo "$*" >> "$CF_HYPR_LOG"
if [ "$1" = "clients" ]; then
  printf '[{"pid": %s, "address": "0xabc"}]' "$CF_HYPR_PID"
  exit 0
fi
if [ "$1" = "dispatch" ]; then
  case "$2" in
    "hl.dsp.focus("*)
      [ "${CF_LUA_FAIL:-0}" = "1" ] && exit 7
      exit 0
      ;;
    "focuswindow")
      exit 0
      ;;
  esac
fi
exit 1
`
	hyprctlPath := filepath.Join(binDir, "hyprctl")
	if err := os.WriteFile(hyprctlPath, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir)
	t.Setenv("XDG_RUNTIME_DIR", shortTempDir(t))
	t.Setenv("HYPRLAND_INSTANCE_SIGNATURE", "test-sig")
	t.Setenv("CF_HYPR_LOG", logPath)
	t.Setenv("CF_HYPR_PID", "4242")

	run := func(luaFail string) string {
		t.Helper()
		t.Setenv("CF_LUA_FAIL", luaFail)
		if err := os.WriteFile(logPath, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		s := &Service{opts: Options{Logger: slog.New(slog.NewTextHandler(io.Discard, nil))}}
		s.activateSpawnedWindow(context.Background(), 4242)
		data, err := os.ReadFile(logPath)
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}

	luaSuccess := run("0")
	if !strings.Contains(luaSuccess, `dispatch hl.dsp.focus({ window = "address:0xabc" })`) {
		t.Errorf("hyprctl log missing Lua focus dispatch:\n%s", luaSuccess)
	}
	if strings.Contains(luaSuccess, "focuswindow") {
		t.Errorf("legacy focuswindow called despite Lua success:\n%s", luaSuccess)
	}
	fallback := run("1")
	if !strings.Contains(fallback, `dispatch hl.dsp.focus({ window = "address:0xabc" })`) {
		t.Errorf("hyprctl log missing Lua focus attempt:\n%s", fallback)
	}
	if !strings.Contains(fallback, "dispatch focuswindow address:0xabc") {
		t.Errorf("hyprctl log missing legacy fallback:\n%s", fallback)
	}
}

func TestActivateSpawnedWindowCancelsSilently(t *testing.T) {
	binDir := shortTempDir(t)
	logPath := filepath.Join(binDir, "hyprctl.log")
	script := `#!/bin/sh
echo "$*" >> "$CF_HYPR_LOG"
if [ "$1" = "clients" ]; then
  printf '[]'
  exit 0
fi
exit 1
`
	if err := os.WriteFile(filepath.Join(binDir, "hyprctl"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir)
	t.Setenv("XDG_RUNTIME_DIR", shortTempDir(t))
	t.Setenv("HYPRLAND_INSTANCE_SIGNATURE", "test-sig")
	t.Setenv("CF_HYPR_LOG", logPath)

	var logs bytes.Buffer
	s := &Service{opts: Options{Logger: slog.New(slog.NewTextHandler(&logs, nil))}}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		s.activateSpawnedWindow(ctx, 4242)
		close(done)
	}()
	time.Sleep(50 * time.Millisecond)
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("activation did not stop after context cancellation")
	}
	if strings.Contains(logs.String(), "not found") {
		t.Errorf("canceled activation warned about missing window: %s", logs.String())
	}
}
