package playback

import (
	"os"
	"os/exec"
	"strings"
)

// Detected mirrors the settings `detected` block (SettingsDetectedOut).
// Phase 2 implements the explicit-path and PATH stages of
// playback.detect_player_detailed; the OS-association stage (xdg-mime /
// Windows registry) and bundled-exe probes land with the playback phase.
type Detected struct {
	DefaultPlayer *string `json:"default_player"`
	Tracked       bool    `json:"tracked"`
	Binary        *string `json:"binary"`
	Source        *string `json:"source"`
}

// TrackedModes mirrors playback.TRACKED_PLAYER_MODES order.
var TrackedModes = []string{"vlc", "mpv", "mpc"}

var pathCandidates = map[string][]string{
	"vlc": {"vlc"},
	"mpv": {"mpv"},
	"mpc": {"mpc-hc64", "mpc-hc", "mpc-be64", "mpc-be"},
}

func classifyHint(text string) *string {
	hint := strings.ToLower(strings.ReplaceAll(text, "_", "-"))
	switch {
	case strings.Contains(hint, "potplayer"):
		s := "potplayer"
		return &s
	case strings.Contains(hint, "smplayer"):
		s := "smplayer"
		return &s
	case strings.Contains(hint, "wmplayer") || strings.Contains(hint, "windows media player"):
		s := "wmplayer"
		return &s
	case strings.Contains(hint, "mediaplayerclassic") || strings.Contains(hint, "mpc-hc") ||
		strings.Contains(hint, "mpc-be") || strings.Contains(hint, "mpchc") ||
		strings.Contains(hint, "mpcbe") || strings.Contains(hint, "mpc.exe"):
		s := "mpc"
		return &s
	case strings.Contains(hint, "vlc"):
		s := "vlc"
		return &s
	case strings.Contains(hint, "mpv"):
		s := "mpv"
		return &s
	default:
		return nil
	}
}

// DetectPlayer mirrors the explicit-path/PATH stages of
// playback.detect_player_detailed. lookPath is injectable for tests.
func DetectPlayer(preference, playerPath string, lookPath func(string) (string, error)) Detected {
	if lookPath == nil {
		lookPath = exec.LookPath
	}
	pref := strings.ToLower(strings.TrimSpace(preference))
	if pref == "" {
		pref = "auto"
	}
	if pref == "none" {
		return Detected{}
	}

	var resolved *string
	var classification *string
	if strings.TrimSpace(playerPath) != "" {
		if r := resolvePlayerPath(playerPath, lookPath); r != nil {
			resolved = r
			classification = classifyHint(*r)
		}
	}

	whichFirst := func(mode string) *string {
		for _, name := range pathCandidates[mode] {
			if hit, err := lookPath(name); err == nil && hit != "" {
				return &hit
			}
		}
		return nil
	}

	isTracked := func(s *string) bool {
		if s == nil {
			return false
		}
		for _, m := range TrackedModes {
			if m == *s {
				return true
			}
		}
		return false
	}

	if isTracked(&pref) {
		if resolved != nil {
			return Detected{Tracked: true, Binary: resolved, Source: strp("player_path")}
		}
		if found := whichFirst(pref); found != nil {
			return Detected{Tracked: true, Binary: found, Source: strp("path")}
		}
		return Detected{}
	}

	// auto: classifiable explicit path wins; unclassifiable explicit path
	// is the untracked fallback when nothing tracked is found on PATH.
	var fallback *Detected
	if resolved != nil {
		if isTracked(classification) {
			return Detected{
				DefaultPlayer: classification,
				Tracked:       true,
				Binary:        resolved,
				Source:        strp("player_path"),
			}
		}
		dp := "other"
		if classification != nil {
			dp = *classification
		}
		fallback = &Detected{DefaultPlayer: &dp, Binary: resolved, Source: strp("player_path")}
	}
	for _, mode := range TrackedModes {
		if found := whichFirst(mode); found != nil {
			return Detected{Tracked: true, Binary: found, Source: strp("path")}
		}
	}
	if fallback != nil {
		return *fallback
	}
	return Detected{}
}

func resolvePlayerPath(playerPath string, lookPath func(string) (string, error)) *string {
	p := strings.TrimSpace(playerPath)
	if p == "" {
		return nil
	}
	if hit, err := lookPath(p); err == nil && hit != "" {
		return &hit
	}
	// Path-like values resolve by existence; bare names only via PATH.
	if strings.Contains(p, "/") || strings.Contains(p, "\\") || (len(p) >= 2 && p[1] == ':') {
		if isFile(p) {
			return &p
		}
	}
	return nil
}

func isFile(p string) bool {
	st, err := os.Stat(p)
	return err == nil && !st.IsDir()
}

func strp(s string) *string { return &s }
