package playback

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

// Detected mirrors playback.PlayerDetection. Mode is the tracked
// protocol (vlc|mpv|mpc) or nil for the untracked fallback; it is not
// part of the settings `detected` wire block.
type Detected struct {
	Mode          *string `json:"-"`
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

// Probes carries every discovery seam (mirroring detect_player_detailed's
// keyword seams). Nil fields get production defaults.
type Probes struct {
	Which              func(string) (string, error)
	Exists             func(string) bool
	MimeQuery          func(mimetype string) string
	WindowsAssociation func() (classification *string, exe *string)
	EnvLookup          func(string) (string, bool)
	Platform           string
	FrozenExeDir       string
	Glob               func(pattern string) []string
}

func (p Probes) withDefaults() Probes {
	if p.Which == nil {
		p.Which = exec.LookPath
	}
	if p.Exists == nil {
		p.Exists = isFile
	}
	if p.MimeQuery == nil {
		p.MimeQuery = defaultMimeQuery
	}
	if p.WindowsAssociation == nil {
		p.WindowsAssociation = defaultWindowsAssociation
	}
	if p.EnvLookup == nil {
		p.EnvLookup = os.LookupEnv
	}
	if p.Platform == "" {
		p.Platform = runtime.GOOS
	}
	if p.Glob == nil {
		p.Glob = func(pattern string) []string {
			matches, _ := filepath.Glob(pattern)
			return matches
		}
	}
	return p
}

// Safe seam wrappers: a panicking probe degrades to that stage being
// skipped (Python guards each seam; DetectDetailed also recovers whole-call).
func (p Probes) safeWhich(name string) (hit string, err error) {
	defer func() {
		if recover() != nil {
			hit, err = "", errProbePanicked
		}
	}()
	return p.Which(name)
}

func (p Probes) safeExists(path string) (ok bool) {
	defer func() {
		if recover() != nil {
			ok = false
		}
	}()
	return p.Exists(path)
}

func (p Probes) safeMime(mimetype string) (result string) {
	defer func() {
		if recover() != nil {
			result = ""
		}
	}()
	return p.MimeQuery(mimetype)
}

func (p Probes) safeWindowsAssociation() (classification *string, exe *string) {
	defer func() {
		if recover() != nil {
			classification, exe = nil, nil
		}
	}()
	return p.WindowsAssociation()
}

func (p Probes) safeGlob(pattern string) (matches []string) {
	defer func() {
		if recover() != nil {
			matches = nil
		}
	}()
	return p.Glob(pattern)
}

func (p Probes) safeEnvLookup(key string) (result string, found bool) {
	defer func() {
		if recover() != nil {
			result, found = "", false
		}
	}()
	result, found = p.EnvLookup(key)
	return result, found
}

// defaultMimeQuery runs `xdg-mime query default <mimetype>` (5s bound).
func defaultMimeQuery(mimetype string) string {
	ctx, cancel := contextWithTimeout(5 * time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "xdg-mime", "query", "default", mimetype).Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

var errProbePanicked = &probePanicError{}

type probePanicError struct{}

func (e *probePanicError) Error() string { return "player probe panicked" }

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

func isTrackedMode(s *string) bool {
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

type probeCandidate struct {
	Mode string
	Path string
}

// windowsProbeCandidates mirrors _windows_probe_candidates (env-derived
// roots only; glob patterns preserved for the caller to expand).
func windowsProbeCandidates(envLookup func(string) (string, bool)) []probeCandidate {
	candidates := []probeCandidate{}
	add := func(mode, path string) { candidates = append(candidates, probeCandidate{mode, path}) }
	var roots []string
	for _, name := range []string{"ProgramFiles", "ProgramFiles(x86)"} {
		if v, ok := envLookup(name); ok && v != "" {
			roots = append(roots, v)
		}
	}
	for _, root := range roots {
		add("vlc", filepath.Join(root, "VideoLAN", "VLC", "vlc.exe"))
		add("mpv", filepath.Join(root, "mpv", "mpv.exe"))
		add("mpc", filepath.Join(root, "MPC-HC", "mpc-hc64.exe"))
		add("mpc", filepath.Join(root, "MPC-HC", "mpc-hc.exe"))
		add("mpc", filepath.Join(root, "MPC-BE", "mpc-be64.exe"))
		add("mpc", filepath.Join(root, "MPC-BE", "mpc-be.exe"))
	}
	if local, ok := envLookup("LOCALAPPDATA"); ok && local != "" {
		add("vlc", filepath.Join(local, "Programs", "VideoLAN", "VLC", "vlc.exe"))
		add("mpv", filepath.Join(local, "Programs", "mpv", "mpv.exe"))
		add("mpc", filepath.Join(local, "Programs", "MPC-HC", "mpc-hc64.exe"))
		add("mpc", filepath.Join(local, "Programs", "mpc-be", "mpc-be64.exe"))
		winget := filepath.Join(local, "Microsoft", "WinGet", "Packages")
		add("vlc", filepath.Join(winget, "VideoLAN.VLC_*", "vlc.exe"))
		add("mpv", filepath.Join(winget, "*mpv*", "mpv.exe"))
		add("mpc", filepath.Join(winget, "*MPC*", "mpc-hc64.exe"))
	}
	if profile, ok := envLookup("USERPROFILE"); ok && profile != "" {
		scoop := filepath.Join(profile, "scoop", "apps")
		add("vlc", filepath.Join(scoop, "vlc", "current", "vlc.exe"))
		add("mpv", filepath.Join(scoop, "mpv", "current", "mpv.exe"))
		add("mpc", filepath.Join(scoop, "mpc-hc", "current", "mpc-hc64.exe"))
	}
	return candidates
}

// DetectDetailed mirrors playback.detect_player_detailed's full chain.
// It never panics: the whole call is recovered to the empty detection
// (Python playback.py:305-343), and each probe seam is individually
// guarded so one broken seam degrades to that stage being skipped.
func DetectDetailed(preference, playerPath string, probes Probes) (result Detected) {
	defer func() {
		if recover() != nil {
			result = Detected{}
		}
	}()
	return detectDetailed(preference, playerPath, probes)
}

func detectDetailed(preference, playerPath string, probes Probes) Detected {
	p := probes.withDefaults()
	isWindows := strings.HasPrefix(strings.ToLower(p.Platform), "win")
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
		resolved = resolvePlayerPath(playerPath, p)
		if resolved != nil {
			classification = classifyHint(*resolved)
		}
	}

	whichFirst := func(mode string) *string {
		for _, name := range pathCandidates[mode] {
			if hit, err := p.safeWhich(name); err == nil && hit != "" {
				return &hit
			}
		}
		return nil
	}
	probeHit := func(modeFilter *string) (string, string, bool) {
		if !isWindows {
			return "", "", false
		}
		for _, cand := range windowsProbeCandidates(p.safeEnvLookup) {
			if modeFilter != nil && cand.Mode != *modeFilter {
				continue
			}
			if strings.Contains(cand.Path, "*") {
				matches := p.safeGlob(cand.Path)
				// Python sorts glob hits.
				for i := 0; i < len(matches); i++ {
					for j := i + 1; j < len(matches); j++ {
						if matches[j] < matches[i] {
							matches[i], matches[j] = matches[j], matches[i]
						}
					}
				}
				for _, hit := range matches {
					if p.safeExists(hit) {
						return cand.Mode, hit, true
					}
				}
			} else if p.safeExists(cand.Path) {
				return cand.Mode, cand.Path, true
			}
		}
		return "", "", false
	}
	bundledHit := func(modeFilter *string) (string, string, bool) {
		if modeFilter != nil && *modeFilter != "mpv" {
			return "", "", false
		}
		if p.FrozenExeDir == "" {
			return "", "", false
		}
		name := "mpv"
		if isWindows {
			name = "mpv.exe"
		}
		candidate := filepath.Join(p.FrozenExeDir, "mpv", name)
		if p.safeExists(candidate) {
			return "mpv", candidate, true
		}
		return "", "", false
	}

	if isTrackedMode(&pref) {
		if resolved != nil {
			return Detected{Mode: &pref, Tracked: true, Binary: resolved, Source: strp("player_path")}
		}
		if found := whichFirst(pref); found != nil {
			return Detected{Mode: &pref, Tracked: true, Binary: found, Source: strp("path")}
		}
		if mode, hit, ok := probeHit(&pref); ok {
			return Detected{Mode: &mode, Tracked: true, Binary: &hit, Source: strp("probe")}
		}
		if mode, hit, ok := bundledHit(&pref); ok {
			return Detected{Mode: &mode, Tracked: true, Binary: &hit, Source: strp("bundled")}
		}
		return Detected{}
	}

	// auto: explicit path first (tracked classifications only)
	var untrackedFallback *Detected
	if resolved != nil {
		if isTrackedMode(classification) {
			return Detected{Mode: classification, DefaultPlayer: classification, Tracked: true, Binary: resolved, Source: strp("player_path")}
		}
		dp := "other"
		if classification != nil {
			dp = *classification
		}
		untrackedFallback = &Detected{DefaultPlayer: &dp, Binary: resolved, Source: strp("player_path")}
	}

	// OS default association
	var assocClassification *string
	var assocBinary *string
	if isWindows {
		assocClassification, assocBinary = p.safeWindowsAssociation()
	} else {
		var firstUntracked *string
		for _, mimetype := range []string{"video/x-matroska", "video/mp4"} {
			value := strings.ToLower(p.safeMime(mimetype))
			classified := classifyHint(value)
			if isTrackedMode(classified) {
				assocClassification = classified
				break
			}
			if strings.TrimSpace(value) != "" && firstUntracked == nil {
				if classified != nil {
					firstUntracked = classified
				} else {
					s := "other"
					firstUntracked = &s
				}
			}
		}
		if assocClassification == nil {
			assocClassification = firstUntracked
		}
	}
	if isTrackedMode(assocClassification) {
		var binary *string
		if assocBinary != nil && p.safeExists(*assocBinary) {
			binary = assocBinary
		} else {
			binary = whichFirst(*assocClassification)
		}
		if binary != nil {
			return Detected{Mode: assocClassification, DefaultPlayer: assocClassification, Tracked: true, Binary: binary, Source: strp("association")}
		}
	} else if assocClassification != nil {
		return Detected{DefaultPlayer: assocClassification, Binary: assocBinary, Source: strp("association")}
	}

	for _, mode := range TrackedModes {
		if found := whichFirst(mode); found != nil {
			m := mode
			return Detected{Mode: &m, Tracked: true, Binary: found, Source: strp("path")}
		}
	}
	if mode, hit, ok := probeHit(nil); ok {
		return Detected{Mode: &mode, Tracked: true, Binary: &hit, Source: strp("probe")}
	}
	if mode, hit, ok := bundledHit(nil); ok {
		return Detected{Mode: &mode, Tracked: true, Binary: &hit, Source: strp("bundled")}
	}
	if untrackedFallback != nil {
		return *untrackedFallback
	}
	return Detected{}
}

// PlayerCandidate is one tracked mode's probe result for the
// Settings detections list (one row per TrackedModes entry).
type PlayerCandidate struct {
	Mode   string  `json:"mode"`
	Found  bool    `json:"found"`
	Binary *string `json:"binary"`
	Source *string `json:"source"`
}

// DetectAll probes every tracked mode independently using the same
// seams as detectDetailed's tracked stages, in the same order:
// explicit player_path (when it classifies as that mode), PATH
// lookup (both OSes; exec.LookPath honours PATHEXT on Windows),
// Windows install-location probes (Windows only), then the bundled
// mpv beside the executable. It never panics: a broken probe degrades
// that mode to not-found, and a whole-call panic returns all modes
// not-found so the list UI always renders one row per mode.
func DetectAll(playerPath string, probes Probes) (result []PlayerCandidate) {
	defer func() {
		if recover() != nil {
			result = notFoundCandidates()
		}
	}()
	p := probes.withDefaults()
	isWindows := strings.HasPrefix(strings.ToLower(p.Platform), "win")

	var resolved *string
	var classification *string
	if strings.TrimSpace(playerPath) != "" {
		resolved = resolvePlayerPath(playerPath, p)
		if resolved != nil {
			classification = classifyHint(*resolved)
		}
	}

	whichFirst := func(mode string) *string {
		for _, name := range pathCandidates[mode] {
			if hit, err := p.safeWhich(name); err == nil && hit != "" {
				return &hit
			}
		}
		return nil
	}
	probeHit := func(modeFilter *string) (string, bool) {
		if !isWindows {
			return "", false
		}
		for _, cand := range windowsProbeCandidates(p.safeEnvLookup) {
			if modeFilter != nil && cand.Mode != *modeFilter {
				continue
			}
			if strings.Contains(cand.Path, "*") {
				matches := p.safeGlob(cand.Path)
				for i := 0; i < len(matches); i++ {
					for j := i + 1; j < len(matches); j++ {
						if matches[j] < matches[i] {
							matches[i], matches[j] = matches[j], matches[i]
						}
					}
				}
				for _, hit := range matches {
					if p.safeExists(hit) {
						return hit, true
					}
				}
			} else if p.safeExists(cand.Path) {
				return cand.Path, true
			}
		}
		return "", false
	}
	bundledHit := func() (*string, bool) {
		if p.FrozenExeDir == "" {
			return nil, false
		}
		name := "mpv"
		if isWindows {
			name = "mpv.exe"
		}
		candidate := filepath.Join(p.FrozenExeDir, "mpv", name)
		if p.safeExists(candidate) {
			return &candidate, true
		}
		return nil, false
	}

	result = make([]PlayerCandidate, 0, len(TrackedModes))
	for _, mode := range TrackedModes {
		m := mode
		cand := PlayerCandidate{Mode: mode}
		found := func(binary *string, source string) {
			cand.Found = true
			cand.Binary = binary
			cand.Source = &source
		}
		switch {
		case resolved != nil && classification != nil && *classification == mode:
			found(resolved, "player_path")
		default:
			if hit := whichFirst(mode); hit != nil {
				found(hit, "path")
			} else if hit, ok := probeHit(&m); ok {
				found(&hit, "probe")
			} else if mode == "mpv" {
				if hit, ok := bundledHit(); ok {
					found(hit, "bundled")
				}
			}
		}
		result = append(result, cand)
	}
	return result
}

func notFoundCandidates() []PlayerCandidate {
	out := make([]PlayerCandidate, 0, len(TrackedModes))
	for _, mode := range TrackedModes {
		out = append(out, PlayerCandidate{Mode: mode})
	}
	return out
}

// DetectPlayer mirrors the explicit-path/PATH stages (Phase 2 seam kept
// for the settings surface): association is disabled here.
func DetectPlayer(preference, playerPath string, lookPath func(string) (string, error)) Detected {
	if lookPath == nil {
		lookPath = exec.LookPath
	}
	return DetectDetailed(preference, playerPath, Probes{
		Which: lookPath,
		Exists: func(p string) bool {
			if _, err := lookPath(p); err == nil {
				return true
			}
			return isFile(p)
		},
		MimeQuery:          func(string) string { return "" },
		WindowsAssociation: func() (*string, *string) { return nil, nil },
	})
}

// DetectMode mirrors playback.detect_player's (mode, binary) return.
func DetectMode(preference, playerPath string, probes Probes) (*string, *string) {
	d := DetectDetailed(preference, playerPath, probes)
	if d.Mode == nil {
		return nil, nil
	}
	return d.Mode, d.Binary
}

func resolvePlayerPath(playerPath string, p Probes) *string {
	raw := strings.TrimSpace(playerPath)
	if raw == "" {
		return nil
	}
	if p.safeExists(raw) {
		return &raw
	}
	if !strings.Contains(raw, "/") && !strings.Contains(raw, "\\") {
		if found, err := p.safeWhich(raw); err == nil && found != "" {
			return &found
		}
	}
	return nil
}

func isFile(p string) bool {
	st, err := os.Stat(p)
	return err == nil && !st.IsDir()
}

func strp(s string) *string { return &s }
