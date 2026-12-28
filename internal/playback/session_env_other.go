//go:build !windows

package playback

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

// launchEnv returns a GUI player's environment with desktop session
// variables filled in from the live session when the server lacks them.
// A systemd user service started at boot with linger can inherit an
// environment from before the compositor imported DISPLAY,
// WAYLAND_DISPLAY, or HYPRLAND_INSTANCE_SIGNATURE; spawning VLC or mpv
// from that environment otherwise yields a windowless process.
func launchEnv(base []string) []string {
	vars := envMap(base)
	runtimeDir := vars["XDG_RUNTIME_DIR"]
	if runtimeDir == "" {
		runtimeDir = fmt.Sprintf("/run/user/%d", os.Getuid())
		if info, err := os.Stat(runtimeDir); err != nil || !info.IsDir() {
			runtimeDir = ""
		}
	}
	return launchEnvWith(vars, sessionDirs{runtime: runtimeDir, x11: "/tmp/.X11-unix"})
}

type sessionDirs struct {
	runtime string
	x11     string
}

// launchEnvWith fills missing desktop session variables from dirs and
// returns a sorted KEY=VALUE environment slice.
func launchEnvWith(base map[string]string, dirs sessionDirs) []string {
	vars := make(map[string]string, len(base)+5)
	for key, value := range base {
		vars[key] = value
	}
	if vars["XDG_RUNTIME_DIR"] == "" && dirs.runtime != "" {
		vars["XDG_RUNTIME_DIR"] = dirs.runtime
	}
	if vars["WAYLAND_DISPLAY"] == "" {
		if name := newestMatching(dirs.runtime, func(name string, mode os.FileMode) bool {
			return strings.HasPrefix(name, "wayland-") &&
				!strings.HasSuffix(name, ".lock") &&
				mode&os.ModeSocket != 0
		}); name != "" {
			vars["WAYLAND_DISPLAY"] = name
		}
	}
	if vars["DISPLAY"] == "" {
		if display := firstX11Display(dirs.x11); display != "" {
			vars["DISPLAY"] = display
		}
	}
	if vars["HYPRLAND_INSTANCE_SIGNATURE"] == "" {
		if sig := hyprlandSignature(dirs.runtime); sig != "" {
			vars["HYPRLAND_INSTANCE_SIGNATURE"] = sig
		}
	}
	if vars["DBUS_SESSION_BUS_ADDRESS"] == "" && dirs.runtime != "" {
		bus := filepath.Join(dirs.runtime, "bus")
		if info, err := os.Stat(bus); err == nil && info.Mode()&os.ModeSocket != 0 {
			vars["DBUS_SESSION_BUS_ADDRESS"] = "unix:path=" + bus
		}
	}
	keys := make([]string, 0, len(vars))
	for key := range vars {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	out := make([]string, 0, len(keys))
	for _, key := range keys {
		out = append(out, key+"="+vars[key])
	}
	return out
}

type dirCandidate struct {
	name    string
	modTime time.Time
}

func newestMatching(dir string, match func(string, os.FileMode) bool) string {
	if dir == "" {
		return ""
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return ""
	}
	var candidates []dirCandidate
	for _, entry := range entries {
		info, err := entry.Info()
		if err != nil || !match(entry.Name(), info.Mode()) {
			continue
		}
		candidates = append(candidates, dirCandidate{name: entry.Name(), modTime: info.ModTime()})
	}
	if len(candidates) == 0 {
		return ""
	}
	sort.Slice(candidates, func(i, j int) bool {
		if !candidates[i].modTime.Equal(candidates[j].modTime) {
			return candidates[i].modTime.After(candidates[j].modTime)
		}
		return candidates[i].name < candidates[j].name
	})
	return candidates[0].name
}

func firstX11Display(dir string) string {
	if dir == "" {
		return ""
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return ""
	}
	var numbers []int
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasPrefix(name, "X") {
			continue
		}
		n, err := strconv.Atoi(strings.TrimPrefix(name, "X"))
		if err != nil || n < 0 {
			continue
		}
		info, err := entry.Info()
		if err != nil || info.Mode()&os.ModeSocket == 0 {
			continue
		}
		numbers = append(numbers, n)
	}
	if len(numbers) == 0 {
		return ""
	}
	sort.Ints(numbers)
	return fmt.Sprintf(":%d", numbers[0])
}

func hyprlandSignature(runtimeDir string) string {
	if runtimeDir == "" {
		return ""
	}
	hyprDir := filepath.Join(runtimeDir, "hypr")
	return newestMatching(hyprDir, func(name string, mode os.FileMode) bool {
		if !mode.IsDir() {
			return false
		}
		info, err := os.Stat(filepath.Join(hyprDir, name, ".socket.sock"))
		return err == nil && info.Mode()&os.ModeSocket != 0
	})
}
