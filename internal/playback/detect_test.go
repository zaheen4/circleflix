package playback

import (
	"fmt"
	"strings"
	"testing"
)

func fakeLookPath(hits map[string]string) func(string) (string, error) {
	return func(name string) (string, error) {
		if hit, ok := hits[name]; ok {
			return hit, nil
		}
		return "", fmt.Errorf("not found: %s", name)
	}
}

func TestDetectPlayer(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name        string
		mode        string
		playerPath  string
		hits        map[string]string
		wantBinary  string
		wantSource  string
		wantDP      string
		wantTracked bool
	}{
		{name: "none always empty", mode: "none", hits: map[string]string{"vlc": "/usr/bin/vlc"}},
		{name: "named mode path hit", mode: "vlc", hits: map[string]string{"vlc": "/usr/bin/vlc"}, wantBinary: "/usr/bin/vlc", wantSource: "path", wantTracked: true},
		{name: "named mode miss", mode: "mpv", hits: map[string]string{}},
		{name: "explicit path named mode", mode: "mpv", playerPath: "/opt/mpv", hits: map[string]string{"/opt/mpv": "/opt/mpv"}, wantBinary: "/opt/mpv", wantSource: "player_path", wantTracked: true},
		{name: "auto explicit classifiable", mode: "auto", playerPath: "/opt/vlc-3.0", hits: map[string]string{"/opt/vlc-3.0": "/opt/vlc-3.0"}, wantBinary: "/opt/vlc-3.0", wantSource: "player_path", wantDP: "vlc", wantTracked: true},
		{name: "auto explicit unclassifiable falls back after path misses", mode: "auto", playerPath: "/opt/potplayer", hits: map[string]string{"/opt/potplayer": "/opt/potplayer"}, wantBinary: "/opt/potplayer", wantSource: "player_path", wantDP: "potplayer"},
		{name: "auto path order vlc first", mode: "auto", hits: map[string]string{"vlc": "/usr/bin/vlc", "mpv": "/usr/bin/mpv"}, wantBinary: "/usr/bin/vlc", wantSource: "path", wantTracked: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := DetectPlayer(tt.mode, tt.playerPath, fakeLookPath(tt.hits))
			binary := ""
			if got.Binary != nil {
				binary = *got.Binary
			}
			source := ""
			if got.Source != nil {
				source = *got.Source
			}
			dp := ""
			if got.DefaultPlayer != nil {
				dp = *got.DefaultPlayer
			}
			if binary != tt.wantBinary || source != tt.wantSource || dp != tt.wantDP || got.Tracked != tt.wantTracked {
				t.Errorf("DetectPlayer(%q,%q) = binary %q source %q default %q tracked %v; want %q/%q/%q/%v",
					tt.mode, tt.playerPath, binary, source, dp, got.Tracked, tt.wantBinary, tt.wantSource, tt.wantDP, tt.wantTracked)
			}
		})
	}
}

// stubbedProbes pins the seams the table cases assume: a non-Windows
// platform unless the case sets one, and no OS association unless the
// case stubs one itself. Without this the real Windows association
// probe leaks into cases on Windows runners.
func stubbedProbes(p Probes) Probes {
	if p.WindowsAssociation == nil {
		p.WindowsAssociation = func() (*string, *string) { return nil, nil }
	}
	if p.Platform == "" {
		p.Platform = "linux"
	}
	return p
}

func fakeWhich(hits map[string]string) func(string) (string, error) {
	return func(name string) (string, error) {
		if hit, ok := hits[name]; ok {
			return hit, nil
		}
		return "", fmt.Errorf("not found: %s", name)
	}
}

func TestDetectDetailedOrdering(t *testing.T) {
	t.Parallel()
	noFile := func(string) bool { return false }
	tests := []struct {
		name        string
		mode        string
		path        string
		probes      Probes
		wantMode    string
		wantBinary  string
		wantSource  string
		wantDP      string
		wantTracked bool
	}{
		{
			name: "auto association tracked wins over PATH",
			mode: "auto",
			probes: Probes{
				Which:  fakeWhich(map[string]string{"vlc": "/usr/bin/vlc", "mpv": "/usr/bin/mpv"}),
				Exists: noFile,
				MimeQuery: func(m string) string {
					if m == "video/x-matroska" {
						return "mpv.desktop"
					}
					return ""
				},
			},
			wantMode: "mpv", wantBinary: "/usr/bin/mpv", wantSource: "association", wantDP: "mpv", wantTracked: true,
		},
		{
			name: "auto association untracked short-circuits",
			mode: "auto",
			probes: Probes{
				Which:  fakeWhich(map[string]string{"vlc": "/usr/bin/vlc"}),
				Exists: noFile,
				MimeQuery: func(m string) string {
					if m == "video/x-matroska" {
						return "potplayer.desktop"
					}
					return ""
				},
			},
			wantDP: "potplayer", wantSource: "association",
		},
		{
			name: "named mode skips association",
			mode: "vlc",
			probes: Probes{
				Which:  fakeWhich(map[string]string{"vlc": "/usr/bin/vlc", "mpv": "/usr/bin/mpv"}),
				Exists: noFile,
				MimeQuery: func(string) string {
					return "mpv.desktop"
				},
			},
			wantMode: "vlc", wantBinary: "/usr/bin/vlc", wantSource: "path", wantTracked: true,
		},
		{
			name: "windows probe hit after PATH miss",
			mode: "auto",
			probes: Probes{
				Which: fakeWhich(map[string]string{}),
				Exists: func(p string) bool {
					return strings.HasSuffix(p, `VideoLAN\VLC\vlc.exe`) || strings.HasSuffix(p, "VideoLAN/VLC/vlc.exe")
				},
				Platform: "windows",
				EnvLookup: func(k string) (string, bool) {
					if k == "ProgramFiles" {
						return `C:\Program Files`, true
					}
					return "", false
				},
			},
			wantMode: "vlc", wantSource: "probe", wantTracked: true,
		},
		{
			name: "bundled mpv after PATH and probes miss",
			mode: "auto",
			probes: Probes{
				Which: fakeWhich(map[string]string{}),
				Exists: func(p string) bool {
					return strings.HasSuffix(p, "mpv/mpv") || strings.HasSuffix(p, `mpv\mpv`)
				},
				FrozenExeDir: "/opt/circleflix",
			},
			wantMode: "mpv", wantBinary: "/opt/circleflix/mpv/mpv", wantSource: "bundled", wantTracked: true,
		},
		{
			name: "explicit path exists beats PATH",
			mode: "mpv",
			path: "/custom/player",
			probes: Probes{
				Which:  fakeWhich(map[string]string{"mpv": "/usr/bin/mpv"}),
				Exists: func(p string) bool { return p == "/custom/player" },
			},
			wantMode: "mpv", wantBinary: "/custom/player", wantSource: "player_path", wantTracked: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := DetectDetailed(tt.mode, tt.path, stubbedProbes(tt.probes))
			mode, binary, source, dp := "", "", "", ""
			if got.Mode != nil {
				mode = *got.Mode
			}
			if got.Binary != nil {
				binary = *got.Binary
			}
			if got.Source != nil {
				source = *got.Source
			}
			if got.DefaultPlayer != nil {
				dp = *got.DefaultPlayer
			}
			if mode != tt.wantMode || source != tt.wantSource || dp != tt.wantDP || got.Tracked != tt.wantTracked {
				t.Errorf("got mode=%q binary=%q source=%q dp=%q tracked=%v; want mode=%q source=%q dp=%q tracked=%v",
					mode, binary, source, dp, got.Tracked, tt.wantMode, tt.wantSource, tt.wantDP, tt.wantTracked)
			}
			if tt.wantBinary != "" && strings.ReplaceAll(binary, "\\", "/") != tt.wantBinary {
				t.Errorf("binary = %q, want %q", binary, tt.wantBinary)
			}
		})
	}
}

func TestDetectDetailedNeverPanicsOnBrokenSeams(t *testing.T) {
	t.Parallel()
	panicAny := func() { panic("seam exploded") }
	tests := []struct {
		name       string
		probes     Probes
		wantMode   string
		wantBinary string
		wantSource string
	}{
		{
			name: "panicking mime degrades to PATH",
			probes: Probes{
				Which:     fakeWhich(map[string]string{"vlc": "/usr/bin/vlc"}),
				Exists:    func(string) bool { return false },
				MimeQuery: func(string) string { panicAny(); return "" },
			},
			wantMode: "vlc", wantBinary: "/usr/bin/vlc", wantSource: "path",
		},
		{
			name: "panicking which degrades to empty",
			probes: Probes{
				Which:     func(string) (string, error) { panicAny(); return "", nil },
				Exists:    func(string) bool { return false },
				MimeQuery: func(string) string { return "" },
			},
		},
		{
			name: "panicking exists degrades to PATH bare-name resolution skipped",
			probes: Probes{
				Which:     fakeWhich(map[string]string{"mpv": "/usr/bin/mpv"}),
				Exists:    func(string) bool { panicAny(); return false },
				MimeQuery: func(string) string { return "" },
			},
			wantMode: "mpv", wantBinary: "/usr/bin/mpv", wantSource: "path",
		},
		{
			name: "panicking windows association degrades to PATH",
			probes: Probes{
				Which:  fakeWhich(map[string]string{"vlc": "/usr/bin/vlc"}),
				Exists: func(string) bool { return false },
				WindowsAssociation: func() (*string, *string) {
					panicAny()
					return nil, nil
				},
				Platform: "windows",
			},
			wantMode: "vlc", wantBinary: "/usr/bin/vlc", wantSource: "path",
		},
		{
			name: "panicking glob and env degrade to empty",
			probes: Probes{
				Which:     fakeWhich(map[string]string{}),
				Exists:    func(string) bool { return false },
				Platform:  "windows",
				Glob:      func(string) []string { panicAny(); return nil },
				EnvLookup: func(string) (string, bool) { panicAny(); return "", false },
				MimeQuery: func(string) string { return "" },
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := DetectDetailed("auto", "/custom/player-path", stubbedProbes(tt.probes))
			mode, binary, source := "", "", ""
			if got.Mode != nil {
				mode = *got.Mode
			}
			if got.Binary != nil {
				binary = *got.Binary
			}
			if got.Source != nil {
				source = *got.Source
			}
			if mode != tt.wantMode || binary != tt.wantBinary || source != tt.wantSource {
				t.Errorf("got mode=%q binary=%q source=%q; want %q/%q/%q", mode, binary, source, tt.wantMode, tt.wantBinary, tt.wantSource)
			}
		})
	}
}
