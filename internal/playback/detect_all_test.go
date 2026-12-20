package playback

import (
	"path/filepath"
	"strings"
	"testing"
)

func candidateOf(t *testing.T, got []PlayerCandidate, mode string) PlayerCandidate {
	t.Helper()
	for _, c := range got {
		if c.Mode == mode {
			return c
		}
	}
	t.Fatalf("no candidate for mode %q in %+v", mode, got)
	return PlayerCandidate{}
}

func TestDetectAll(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name       string
		playerPath string
		probes     Probes
		wantMode   string // mode that must be found ("" = none)
		wantBinary string
		wantSource string
	}{
		{
			name:       "path hits on linux",
			probes:     Probes{Platform: "linux", Which: fakeWhich(map[string]string{"vlc": "/usr/bin/vlc"})},
			wantMode:   "vlc",
			wantBinary: "/usr/bin/vlc",
			wantSource: "path",
		},
		{
			name:   "nothing found anywhere",
			probes: Probes{Platform: "linux", Which: fakeWhich(map[string]string{})},
		},
		{
			name:       "custom player_path classified as vlc",
			playerPath: "/opt/vlc-3.0",
			probes: Probes{
				Platform: "linux",
				Which:    fakeWhich(map[string]string{}),
				Exists:   func(p string) bool { return p == "/opt/vlc-3.0" },
			},
			wantMode:   "vlc",
			wantBinary: "/opt/vlc-3.0",
			wantSource: "player_path",
		},
		{
			name: "windows install-location probe",
			probes: Probes{
				Platform: "windows",
				Which:    fakeWhich(map[string]string{}),
				EnvLookup: func(key string) (string, bool) {
					if key == "ProgramFiles" {
						return `C:\Program Files`, true
					}
					return "", false
				},
				Exists: func(p string) bool {
					return p == filepath.Join(`C:\Program Files`, "VideoLAN", "VLC", "vlc.exe")
				},
			},
			wantMode:   "vlc",
			wantBinary: filepath.Join(`C:\Program Files`, "VideoLAN", "VLC", "vlc.exe"),
			wantSource: "probe",
		},
		{
			name: "bundled mpv beside executable",
			probes: Probes{
				Platform:     "linux",
				Which:        fakeWhich(map[string]string{}),
				FrozenExeDir: "/opt/circleflix",
				Exists: func(p string) bool {
					return p == filepath.Join("/opt/circleflix", "mpv", "mpv")
				},
			},
			wantMode:   "mpv",
			wantBinary: filepath.Join("/opt/circleflix", "mpv", "mpv"),
			wantSource: "bundled",
		},
		{
			name: "windows probes do not run on linux",
			probes: Probes{
				Platform: "linux",
				Which:    fakeWhich(map[string]string{}),
				EnvLookup: func(key string) (string, bool) {
					return `C:\Program Files`, key == "ProgramFiles"
				},
				Exists: func(string) bool { return true },
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := DetectAll(tt.playerPath, tt.probes)
			if len(got) != len(TrackedModes) {
				t.Fatalf("DetectAll returned %d rows, want %d: %+v", len(got), len(TrackedModes), got)
			}
			for _, c := range got {
				if tt.wantMode == "" || c.Mode != tt.wantMode {
					if c.Found {
						t.Errorf("mode %q found (binary %v, source %v), want not found", c.Mode, c.Binary, c.Source)
					}
					continue
				}
				if !c.Found || c.Binary == nil || *c.Binary != tt.wantBinary || c.Source == nil || *c.Source != tt.wantSource {
					t.Errorf("mode %q = %+v, want binary %q source %q", c.Mode, c, tt.wantBinary, tt.wantSource)
				}
			}
		})
	}
}

func TestDetectAllNeverPanics(t *testing.T) {
	t.Parallel()
	got := DetectAll("", Probes{
		Platform: "windows",
		Which:    func(string) (string, error) { panic("boom") },
		Exists:   func(string) bool { panic("boom") },
		EnvLookup: func(string) (string, bool) {
			panic("boom")
		},
		Glob: func(string) []string { panic("boom") },
	})
	if len(got) != len(TrackedModes) {
		t.Fatalf("DetectAll rows = %d, want %d", len(got), len(TrackedModes))
	}
	for _, c := range got {
		if c.Found {
			t.Errorf("mode %q found under panicking probes: %+v", c.Mode, c)
		}
	}
}

func TestDetectAllWindowsProbeCandidatePaths(t *testing.T) {
	t.Parallel()
	// Guard the Windows probe list shape the Settings rows rely on:
	// every tracked mode has at least one Program Files candidate.
	seen := map[string]bool{}
	for _, c := range windowsProbeCandidates(func(k string) (string, bool) {
		return `C:\PF`, k == "ProgramFiles"
	}) {
		if strings.Contains(c.Path, `C:\PF`) {
			seen[c.Mode] = true
		}
	}
	for _, mode := range TrackedModes {
		if !seen[mode] {
			t.Errorf("no Windows Program Files candidate for mode %q", mode)
		}
	}
}
