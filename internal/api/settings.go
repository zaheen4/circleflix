package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"

	"github.com/danielgtaylor/huma/v2"

	"github.com/zaheen4/circleflix/internal/config"
)

// SettingsOut mirrors schemas.SettingsOut. The TMDB key is never
// included; only tmdb_configured is reported.
type SettingsOut struct {
	PlayerMode     string         `json:"player_mode"`
	PlayerPath     *string        `json:"player_path" nullable:"true"`
	Detected       DetectedOut    `json:"detected"`
	LibraryPath    string         `json:"library_path"`
	LibraryInfo    LibraryInfoOut `json:"library_info"`
	TMDBConfigured bool           `json:"tmdb_configured"`
	Onboarded      bool           `json:"onboarded"`
	QueuePaused    bool           `json:"queue_paused"`
	AppVersion     string         `json:"app_version"`
	Platform       string         `json:"platform"`
	Arch           string         `json:"arch"`
	ConfigDir      string         `json:"config_dir"`
	StateDir       string         `json:"state_dir"`
	DBPath         string         `json:"db_path"`
	LogFile        string         `json:"log_file"`
}

// DetectedOut mirrors schemas.SettingsDetectedOut.
type DetectedOut struct {
	DefaultPlayer *string `json:"default_player"`
	Tracked       bool    `json:"tracked"`
	Binary        *string `json:"binary"`
	Source        *string `json:"source"`
}

// LibraryInfoOut mirrors schemas.LibraryInfoOut.
type LibraryInfoOut struct {
	Exists    bool   `json:"exists"`
	IsDir     bool   `json:"is_dir"`
	FreeBytes *int64 `json:"free_bytes"`
	Writable  bool   `json:"writable"`
}

type settingsOutput struct {
	Body SettingsOut
}

func libraryInfo(libraryPath string) LibraryInfoOut {
	target := resolvePath(expandHome(libraryPath))
	info := LibraryInfoOut{}
	if st, err := os.Stat(target); err == nil {
		info.Exists = true
		info.IsDir = st.IsDir()
	} else if _, lerr := os.Lstat(target); lerr == nil {
		// Exists-but-unstattable: all-neutral.
		return info
	}
	ancestor := existingAncestor(target)
	if free, _, err := diskUsage(ancestor); err == nil {
		info.FreeBytes = &free
	}
	if ast, err := os.Stat(ancestor); err == nil && !ast.IsDir() {
		info.Writable = false
		return info
	}
	probe := ancestor
	if info.IsDir {
		probe = target
	}
	info.Writable = isWritableDir(probe)
	return info
}

func (s *Server) settingsSnapshot() SettingsOut {
	cfg := s.deps.Config
	detected := s.detectPlayerCached(cfg.PlayerMode, cfg.PlayerPath)
	var playerPath *string
	if cfg.PlayerPath != "" {
		playerPath = &cfg.PlayerPath
	}
	queuePaused := false
	if s.deps.QueuePaused != nil {
		queuePaused = s.deps.QueuePaused()
	}
	return SettingsOut{
		PlayerMode:     cfg.PlayerMode,
		PlayerPath:     playerPath,
		Detected:       DetectedOut{DefaultPlayer: detected.DefaultPlayer, Tracked: detected.Tracked, Binary: detected.Binary, Source: detected.Source},
		LibraryPath:    cfg.LibraryPath,
		LibraryInfo:    libraryInfo(cfg.LibraryPath),
		TMDBConfigured: cfg.TMDBConfigured(),
		Onboarded:      cfg.Onboarded,
		QueuePaused:    queuePaused,
		AppVersion:     s.deps.AppVersion,
		Platform:       s.deps.Platform,
		Arch:           humanArch(runtime.GOARCH),
		ConfigDir:      cfg.ConfigDir,
		StateDir:       cfg.StateDir,
		DBPath:         cfg.DBPath,
		LogFile:        filepath.Join(cfg.StateDir, "logs", "circleflix.log"),
	}
}

// humanArch renders a GOARCH value for user-facing display. The
// platform string alone ("win32") is a legacy identifier that says
// nothing about bitness, so the architecture travels as its own
// field.
func humanArch(goarch string) string {
	switch goarch {
	case "amd64":
		return "64-bit"
	case "arm64":
		return "64-bit (ARM)"
	case "386":
		return "32-bit"
	case "arm":
		return "32-bit (ARM)"
	default:
		return goarch
	}
}

func pythonRepr(s string) string {
	return "'" + strings.ReplaceAll(strings.ReplaceAll(s, "\\", "\\\\"), "'", "\\'") + "'"
}

var allowedModes = map[string]bool{"auto": true, "vlc": true, "mpv": true, "none": true}

func validatePlayerPathAtSave(pathValue string) error {
	hasSeparator := strings.Contains(pathValue, "/") || strings.Contains(pathValue, "\\")
	hasDrive := len(pathValue) >= 2 && pathValue[1] == ':' && isAlphaByte(pathValue[0])
	if hasSeparator || hasDrive {
		info, err := os.Stat(pathValue)
		if err != nil || info.IsDir() {
			return errUnprocessable("Player executable not found at that path.")
		}
		if runtime.GOOS != "windows" && info.Mode().Perm()&0o100 == 0 {
			return errUnprocessable("Player executable at that path is not executable.")
		}
		return nil
	}
	if _, err := exec.LookPath(pathValue); err != nil {
		return errUnprocessable("Player executable not found on PATH.")
	}
	return nil
}

func isAlphaByte(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
}

type playerPatchInput struct {
	Body struct {
		Mode       *string `json:"mode,omitempty" nullable:"true"`
		PlayerPath *string `json:"player_path,omitempty" nullable:"true"`
	}
	RawBody []byte `raw:"true"`
}

type playerPatchOutput struct {
	Body PlayerPatchOut
}

// PlayerPatchOut mirrors PATCH /api/settings/player's response dict.
type PlayerPatchOut struct {
	OK              bool    `json:"ok"`
	RestartRequired bool    `json:"restart_required"`
	PlayerMode      *string `json:"player_mode" nullable:"true"`
	PlayerPath      *string `json:"player_path" nullable:"true"`
}

type libraryPatchInput struct {
	Body struct {
		Path string `json:"path" doc:"New library directory path"`
	}
}

type libraryPatchOutput struct {
	Body LibraryPatchOut
}

// LibraryPatchOut mirrors PATCH /api/settings/library's response dict.
type LibraryPatchOut struct {
	OK              bool   `json:"ok"`
	RestartRequired bool   `json:"restart_required"`
	LibraryPath     string `json:"library_path"`
}

type tmdbPatchInput struct {
	Body struct {
		APIKey string `json:"api_key" doc:"Write-only TMDB API key (empty clears)"`
	}
}

type tmdbPatchOutput struct {
	Body TMDBPatchOut
}

// TMDBPatchOut mirrors PATCH /api/settings/tmdb's response dict.
type TMDBPatchOut struct {
	OK              bool `json:"ok"`
	RestartRequired bool `json:"restart_required"`
	Configured      bool `json:"configured"`
}

type updateCheckPatchInput struct {
	Body struct {
		Enabled bool `json:"enabled" doc:"Enable the weekly update check"`
	}
}

type updateCheckPatchOutput struct {
	Body UpdateCheckPatchOut
}

// UpdateCheckPatchOut mirrors PATCH /api/settings/update-check's response.
type UpdateCheckPatchOut struct {
	OK              bool `json:"ok"`
	Enabled         bool `json:"enabled"`
	RestartRequired bool `json:"restart_required"`
}

var tmdbKeyRe = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)

// configForSave returns the live config overlaid with whatever is
// currently persisted in config.json. PATCH handlers save a whole
// clone of the live singleton, which intentionally stays stale for
// restart-required settings — without the overlay, saving panel B
// after panel A (same session, before any restart) silently reverts
// A's change on disk. Only keys actually present in the file overlay,
// so env-derived live values survive when the file omits them.
func (s *Server) configForSave() config.Config {
	clone := *s.deps.Config
	data, err := os.ReadFile(filepath.Join(clone.ConfigDir, "config.json"))
	if err != nil {
		return clone
	}
	var raw map[string]json.RawMessage
	if json.Unmarshal(data, &raw) != nil {
		return clone
	}
	var persisted config.Config
	if json.Unmarshal(data, &persisted) != nil {
		return clone
	}
	overlay := []struct {
		key string
		set func()
	}{
		{"db_path", func() { clone.DBPath = persisted.DBPath }},
		{"library_path", func() { clone.LibraryPath = persisted.LibraryPath }},
		{"port", func() { clone.Port = persisted.Port }},
		{"player_mode", func() { clone.PlayerMode = persisted.PlayerMode }},
		{"player_path", func() { clone.PlayerPath = persisted.PlayerPath }},
		{"tmdb_api_key", func() { clone.TMDBAPIKey = persisted.TMDBAPIKey }},
		{"lan", func() { clone.LAN = persisted.LAN }},
		{"pause_on_low_battery", func() { clone.PauseOnLowBattery = persisted.PauseOnLowBattery }},
		{"update_check_enabled", func() { clone.UpdateCheckEnabled = persisted.UpdateCheckEnabled }},
		{"onboarded", func() { clone.Onboarded = persisted.Onboarded }},
		{"aria2c_path", func() { clone.Aria2cPath = persisted.Aria2cPath }},
		{"max_download_kbps", func() { clone.MaxDownloadKBPS = persisted.MaxDownloadKBPS }},
		{"max_concurrent_downloads", func() { clone.MaxConcurrentDownloads = persisted.MaxConcurrentDownloads }},
		{"max_connections_per_file", func() { clone.MaxConnectionsPerFile = persisted.MaxConnectionsPerFile }},
		{"notifications_enabled", func() { clone.NotificationsEnabled = persisted.NotificationsEnabled }},
		{"stream_cache_max_bytes", func() { clone.StreamCacheMaxBytes = persisted.StreamCacheMaxBytes }},
		{"stream_cache_max_age_seconds", func() { clone.StreamCacheMaxAgeSeconds = persisted.StreamCacheMaxAgeSeconds }},
		{"ffmpeg_path", func() { clone.FFmpegPath = persisted.FFmpegPath }},
		{"ffprobe_path", func() { clone.FFprobePath = persisted.FFprobePath }},
	}
	for _, o := range overlay {
		if _, present := raw[o.key]; present {
			o.set()
		}
	}
	return clone
}

func registerSettings(api huma.API, s *Server) {
	huma.Register(api, huma.Operation{
		OperationID: "get_settings_api_settings_get",
		Method:      http.MethodGet,
		Path:        "/api/settings",
		Summary:     "Get Settings",
		Tags:        []string{"settings"},
	}, func(ctx context.Context, _ *struct{}) (*settingsOutput, error) {
		return &settingsOutput{Body: s.settingsSnapshot()}, nil
	})

	huma.Register(api, huma.Operation{
		OperationID: "patch_player_settings_api_settings_player_patch",
		Method:      http.MethodPatch,
		Path:        "/api/settings/player",
		Summary:     "Patch Player Settings",
		Tags:        []string{"settings"},
	}, func(ctx context.Context, in *playerPatchInput) (*playerPatchOutput, error) {
		s.settingsMu.Lock()
		defer s.settingsMu.Unlock()
		sent := map[string]bool{}
		if len(in.RawBody) > 0 {
			var raw map[string]json.RawMessage
			if err := json.Unmarshal(in.RawBody, &raw); err == nil {
				for k := range raw {
					sent[k] = true
				}
			}
		}
		modeSent := sent["mode"]
		pathSent := sent["player_path"]
		if !modeSent && !pathSent {
			// Fall back to non-nil pointers when no raw body was captured.
			modeSent = in.Body.Mode != nil
			pathSent = in.Body.PlayerPath != nil
		}
		if !modeSent && !pathSent {
			return nil, errUnprocessable("Nothing to update")
		}
		var modeValue *string
		newMode := ""
		if in.Body.Mode != nil {
			mode := strings.ToLower(strings.TrimSpace(*in.Body.Mode))
			if !allowedModes[mode] {
				return nil, errUnprocessable(fmt.Sprintf("Invalid player mode %s: expected one of ['auto', 'mpv', 'none', 'vlc']", pythonRepr(*in.Body.Mode)))
			}
			modeValue = &mode
			newMode = mode
		}
		var pathValue *string
		newPath := ""
		if pathSent {
			rawPath := ""
			if in.Body.PlayerPath != nil {
				rawPath = strings.TrimSpace(*in.Body.PlayerPath)
			}
			if rawPath != "" {
				expanded := expandHome(rawPath)
				if err := validatePlayerPathAtSave(expanded); err != nil {
					return nil, err
				}
				pathValue = &expanded
				newPath = expanded
			}
		}
		clone := s.configForSave()
		if in.Body.Mode != nil {
			clone.PlayerMode = newMode
		}
		if pathSent {
			clone.PlayerPath = newPath
		}
		if err := clone.Save(); err != nil {
			s.deps.Logger.Error("save player settings failed", "error", err)
			return nil, httpErr(http.StatusInternalServerError, "Internal Server Error")
		}
		s.markRestartRequired()
		return &playerPatchOutput{Body: PlayerPatchOut{
			OK: true, RestartRequired: true, PlayerMode: modeValue, PlayerPath: pathValue,
		}}, nil
	})

	huma.Register(api, huma.Operation{
		OperationID: "patch_library_settings_api_settings_library_patch",
		Method:      http.MethodPatch,
		Path:        "/api/settings/library",
		Summary:     "Patch Library Settings",
		Tags:        []string{"settings"},
	}, func(ctx context.Context, in *libraryPatchInput) (*libraryPatchOutput, error) {
		s.settingsMu.Lock()
		defer s.settingsMu.Unlock()
		rawPath := strings.TrimSpace(in.Body.Path)
		if rawPath == "" {
			return nil, errUnprocessable("Library path is required")
		}
		cfg := s.deps.Config
		resolved := resolvePath(expandHome(rawPath))
		if resolved == "" {
			return nil, errUnprocessable(fmt.Sprintf("Library path cannot be resolved: %s", rawPath))
		}
		// Symlink-loop / unstattable resolved paths read as unresolvable
		// in Python via lstat-vs-stat; Go's resolvePath is total, so the
		// stat checks below carry the remaining validations.
		for _, base := range []string{cfg.ConfigDir, cfg.StateDir} {
			baseResolved := resolvePath(base)
			if baseResolved == "" {
				continue
			}
			if resolved == baseResolved || pathWithin(resolved, baseResolved) {
				return nil, errUnprocessable(fmt.Sprintf("Library path cannot be inside the config/state directory: %s", resolved))
			}
		}
		if info, err := os.Stat(resolved); err == nil && !info.IsDir() {
			return nil, errUnprocessable(fmt.Sprintf("Library path exists and is not a directory: %s", resolved))
		}
		ancestor := existingAncestor(resolved)
		if info, err := os.Stat(ancestor); err != nil || !info.IsDir() {
			return nil, errUnprocessable(fmt.Sprintf("Nearest existing parent of the library path is a file, not a directory: %s", ancestor))
		}
		if !isWritableDir(ancestor) {
			return nil, errUnprocessable(fmt.Sprintf("Nearest existing parent of the library path is not writable: %s", ancestor))
		}
		clone := s.configForSave()
		clone.LibraryPath = resolved
		if err := clone.Save(); err != nil {
			s.deps.Logger.Error("save library settings failed", "error", err)
			return nil, httpErr(http.StatusInternalServerError, "Internal Server Error")
		}
		s.markRestartRequired()
		return &libraryPatchOutput{Body: LibraryPatchOut{
			OK: true, RestartRequired: true, LibraryPath: resolved,
		}}, nil
	})

	huma.Register(api, huma.Operation{
		OperationID: "patch_tmdb_settings_api_settings_tmdb_patch",
		Method:      http.MethodPatch,
		Path:        "/api/settings/tmdb",
		Summary:     "Patch TMDB Settings",
		Tags:        []string{"settings"},
	}, func(ctx context.Context, in *tmdbPatchInput) (*tmdbPatchOutput, error) {
		s.settingsMu.Lock()
		defer s.settingsMu.Unlock()
		apiKey := strings.TrimSpace(in.Body.APIKey)
		if apiKey != "" {
			hasSpace := strings.ContainsAny(apiKey, " \t\n\r")
			if len(apiKey) < 32 || hasSpace || !tmdbKeyRe.MatchString(apiKey) {
				return nil, errUnprocessable("TMDB API key looks incomplete. Paste the full key from your TMDB account settings.")
			}
			if !strings.HasPrefix(apiKey, "eyJ") {
				return nil, errUnprocessable("That looks like a TMDB v3 API key. CircleFlix needs the longer Read Access Token from your TMDB account settings (it starts with “eyJ”).")
			}
		}
		clone := s.configForSave()
		clone.TMDBAPIKey = apiKey
		if err := clone.Save(); err != nil {
			s.deps.Logger.Error("save tmdb settings failed", "error", err)
			return nil, httpErr(http.StatusInternalServerError, "Internal Server Error")
		}
		s.markRestartRequired()
		return &tmdbPatchOutput{Body: TMDBPatchOut{
			OK: true, RestartRequired: true, Configured: apiKey != "",
		}}, nil
	})

	huma.Register(api, huma.Operation{
		OperationID: "get_update_check_api_settings_update_check_get",
		Method:      http.MethodGet,
		Path:        "/api/settings/update-check",
		Summary:     "Get Update Check",
		Tags:        []string{"settings"},
	}, func(ctx context.Context, _ *struct{}) (*updateCheckOutput, error) {
		return &updateCheckOutput{Body: s.updateCheckPayload()}, nil
	})

	huma.Register(api, huma.Operation{
		OperationID: "patch_update_check_api_settings_update_check_patch",
		Method:      http.MethodPatch,
		Path:        "/api/settings/update-check",
		Summary:     "Patch Update Check Settings",
		Tags:        []string{"settings"},
	}, func(ctx context.Context, in *updateCheckPatchInput) (*updateCheckPatchOutput, error) {
		s.settingsMu.Lock()
		defer s.settingsMu.Unlock()
		enabled := in.Body.Enabled
		clone := s.configForSave()
		clone.UpdateCheckEnabled = enabled
		if err := clone.Save(); err != nil {
			s.deps.Logger.Error("save update-check settings failed", "error", err)
			return nil, httpErr(http.StatusInternalServerError, "Internal Server Error")
		}
		// Python updates the running singleton for this toggle only.
		s.deps.Config.UpdateCheckEnabled = enabled
		return &updateCheckPatchOutput{Body: UpdateCheckPatchOut{
			OK: true, Enabled: enabled, RestartRequired: false,
		}}, nil
	})
}

// UpdateCheckOut mirrors update_check.build_payload's GET shape.
// Error is present only on manual-check failure payloads (Python omits
// the key otherwise); the GET route never sets it.
type UpdateCheckOut struct {
	Enabled         bool    `json:"enabled"`
	CurrentVersion  string  `json:"current_version"`
	LatestVersion   *string `json:"latest_version"`
	UpdateAvailable bool    `json:"update_available"`
	CanInstall      bool    `json:"can_install"`
	CheckedAt       *string `json:"checked_at"`
	ReleaseURL      *string `json:"release_url"`
	Error           *string `json:"error,omitempty"`
}

type updateCheckOutput struct {
	Body UpdateCheckOut
}

func versionParts(v string) []int {
	text := strings.ToLower(strings.TrimSpace(v))
	text = strings.TrimPrefix(text, "v")
	segments := strings.FieldsFunc(text, func(r rune) bool {
		return r == '.' || r == '-' || r == '+' || r == '_'
	})
	parts := make([]int, len(segments))
	for i, seg := range segments {
		end := 0
		for end < len(seg) && seg[end] >= '0' && seg[end] <= '9' {
			end++
		}
		if end == 0 {
			parts[i] = 0
			continue
		}
		n, err := strconv.Atoi(seg[:end])
		if err != nil {
			parts[i] = 0
		} else {
			parts[i] = n
		}
	}
	return parts
}

func isNewerVersion(latest *string, current string) bool {
	if current == "dev" {
		return false
	}
	if latest == nil || strings.TrimSpace(*latest) == "" {
		return false
	}
	lp := versionParts(*latest)
	cp := versionParts(current)
	width := len(lp)
	if len(cp) > width {
		width = len(cp)
	}
	for i := 0; i < width; i++ {
		var l, c int
		if i < len(lp) {
			l = lp[i]
		}
		if i < len(cp) {
			c = cp[i]
		}
		if l != c {
			return l > c
		}
	}
	return false
}

func updateRepoSlug() string {
	slug := strings.TrimSpace(os.Getenv("CIRCLEFLIX_UPDATE_REPO"))
	if slug == "" {
		slug = "zaheen4/circleflix"
	}
	for _, prefix := range []string{"https://github.com/", "http://github.com/", "github.com/"} {
		slug = strings.TrimPrefix(slug, prefix)
	}
	return strings.TrimSuffix(strings.Trim(strings.TrimSpace(slug), "/"), ".git")
}

func (s *Server) updateCheckPayload() UpdateCheckOut {
	cfg := s.deps.Config
	var latest, checkedAt *string
	var state struct {
		LastCheckedAt *string `json:"last_checked_at"`
		LatestVersion *string `json:"latest_version"`
	}
	if data, err := os.ReadFile(cfg.UpdateCheckPath()); err == nil {
		if err := json.Unmarshal(data, &state); err == nil {
			latest = state.LatestVersion
			checkedAt = state.LastCheckedAt
		}
	}
	s.settingsMu.Lock()
	enabled := cfg.UpdateCheckEnabled
	s.settingsMu.Unlock()
	var releaseURL *string
	if latest != nil && strings.TrimSpace(*latest) != "" {
		tag := strings.TrimSpace(*latest)
		if !strings.HasPrefix(tag, "v") {
			tag = "v" + tag
		}
		u := "https://github.com/" + updateRepoSlug() + "/releases/tag/" + tag
		releaseURL = &u
	}
	return UpdateCheckOut{
		Enabled:         enabled,
		CurrentVersion:  s.deps.AppVersion,
		LatestVersion:   latest,
		UpdateAvailable: isNewerVersion(latest, s.deps.AppVersion),
		CanInstall:      s.canInstallUpdate(),
		CheckedAt:       checkedAt,
		ReleaseURL:      releaseURL,
	}
}
