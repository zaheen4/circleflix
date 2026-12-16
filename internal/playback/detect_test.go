package playback

import (
	"fmt"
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
