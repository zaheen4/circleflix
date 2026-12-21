package config

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
)

// Config is the single-writer Go configuration, persisted as config.json
// in ConfigDir. It mirrors the Python Settings fields (backend/app/config.py)
// plus the env-only knobs the Python code reads outside Settings:
// notifications (app/notify.py), stream-cache caps and ffmpeg/ffprobe
// overrides (app/api/streaming.py).
//
// Save is not safe for concurrent use: callers must serialize writers
// (single-writer file). TMDBAPIKey is a secret: Save writes mode 0600 and
// settings responses must never echo it (report TMDBConfigured instead).
type Config struct {
	ConfigDir   string `json:"config_dir"`
	StateDir    string `json:"state_dir"`
	DBPath      string `json:"db_path"`
	LibraryPath string `json:"library_path"`
	Port        int    `json:"port"`

	// PlayerMode is the Python Settings.player value (API name player_mode):
	// auto|vlc|mpv|mpc|none, normalized like the Python validator.
	PlayerMode string `json:"player_mode"`
	PlayerPath string `json:"player_path,omitempty"`

	TMDBAPIKey string `json:"tmdb_api_key,omitempty"`
	LAN        bool   `json:"lan"`

	PauseOnLowBattery  bool `json:"pause_on_low_battery"`
	UpdateCheckEnabled bool `json:"update_check_enabled"`

	Aria2cPath string `json:"aria2c_path,omitempty"`

	// Initial download limits (Python Settings defaults). The runtime
	// download-limits.json in StateDir overrides these at worker start;
	// that file is Phase-later downloads work, not config.
	MaxDownloadKBPS        int `json:"max_download_kbps"`
	MaxConcurrentDownloads int `json:"max_concurrent_downloads"`
	MaxConnectionsPerFile  int `json:"max_connections_per_file"`

	// NotificationsEnabled mirrors CIRCLEFLIX_NOTIFICATIONS in notify.py:
	// enabled unless the value is 0/false/no/off (case-insensitive).
	NotificationsEnabled bool `json:"notifications_enabled"`

	// StreamCacheMaxBytes 0 means unset: streaming derives a machine cap.
	// StreamCacheMaxAgeSeconds mirrors streaming.py's 7-day sweep default.
	StreamCacheMaxBytes      int64 `json:"stream_cache_max_bytes,omitempty"`
	StreamCacheMaxAgeSeconds int64 `json:"stream_cache_max_age_seconds"`

	FFmpegPath  string `json:"ffmpeg_path,omitempty"`
	FFprobePath string `json:"ffprobe_path,omitempty"`
}

// TMDBConfigured reports whether a TMDB token is set, without exposing it.
func (c *Config) TMDBConfigured() bool { return c.TMDBAPIKey != "" }

// PostersDir mirrors Python Settings.posters_dir.
func (c *Config) PostersDir() string { return filepath.Join(c.StateDir, "posters") }

// ThumbCacheDir mirrors Python Settings.thumb_cache_dir.
func (c *Config) ThumbCacheDir() string { return filepath.Join(c.StateDir, "thumb-cache") }

// DownloadLimitsPath mirrors Python Settings.download_limits_path.
func (c *Config) DownloadLimitsPath() string {
	return filepath.Join(c.StateDir, "download-limits.json")
}

// UpdateCheckPath mirrors Python Settings.update_check_path.
func (c *Config) UpdateCheckPath() string {
	return filepath.Join(c.StateDir, "update-check.json")
}

// UserPrefsPath is the browser-independent store for player/UI
// preferences (volume, speed, language lists) so they survive
// browser changes and site-data clears. Go-only (no Python parity
// counterpart: the Python build kept these in localStorage).
// LibraryMigrationPath is the pending library-move plan written when
// the user changes the library path with "move files" requested; the
// migration runs after the restart that applies the new path.
func (c *Config) LibraryMigrationPath() string {
	return filepath.Join(c.StateDir, "library-migration.json")
}

func (c *Config) UserPrefsPath() string {
	return filepath.Join(c.StateDir, "user-prefs.json")
}

// Host mirrors Python Settings.host.
func (c *Config) Host() string {
	if c.LAN {
		return "0.0.0.0"
	}
	return "127.0.0.1"
}

// Options injects environment/platform inputs for tests. Zero values fall
// back to the process environment, os.UserHomeDir, the executable
// directory, and runtime.GOOS.
type Options struct {
	LookupEnv func(string) (string, bool)
	HomeDir   string
	ExeDir    string
	GOOS      string
}

// ExpandUserPath expands a leading ~ or ~/ using the home directory
// these Options resolve (OS home by default), the same expansion Load
// applies to path settings.
func (o Options) ExpandUserPath(p string) string {
	trimmed := strings.TrimSpace(p)
	home, err := o.home()
	if err != nil {
		return trimmed
	}
	return expandUser(trimmed, home)
}

func (o Options) lookup() func(string) (string, bool) {
	if o.LookupEnv != nil {
		return o.LookupEnv
	}
	return os.LookupEnv
}

func (o Options) home() (string, error) {
	if o.HomeDir != "" {
		return o.HomeDir, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("resolve home directory: %w", err)
	}
	return home, nil
}

func (o Options) goos() string {
	if o.GOOS != "" {
		return o.GOOS
	}
	return runtime.GOOS
}

func (o Options) exeDir() string {
	if o.ExeDir != "" {
		return o.ExeDir
	}
	exe, err := os.Executable()
	if err != nil {
		return ""
	}
	return filepath.Dir(exe)
}

// Source identifies which legacy layer supplied a converted key.
type Source string

const (
	SourceEnv          Source = "env"
	SourceDotEnv       Source = ".env"
	SourceSettingsJSON Source = "settings.json"
	SourceConfigJSON   Source = "config.json"
)

// ConversionReport describes a one-time legacy conversion performed by
// Load. Converted is false when config.json already existed or no legacy
// files were present.
type ConversionReport struct {
	Converted bool
	Keys      []string
	Sources   map[string]Source
	Backups   []string
}

var portableTruthy = map[string]bool{"1": true, "true": true, "yes": true, "on": true}

func isPortable(lookup func(string) (string, bool), exeDir string) bool {
	if v, ok := lookup("CIRCLEFLIX_PORTABLE"); ok && portableTruthy[strings.ToLower(strings.TrimSpace(v))] {
		return true
	}
	if exeDir == "" {
		return false
	}
	_, err := os.Stat(filepath.Join(exeDir, "portable.txt"))
	return err == nil
}

// resolveDirs mirrors resolve_config_dir/resolve_state_dir in config.py:
// env override > portable (<exe>/data[,/state]) > platform default.
func resolveDirs(opts Options, lookup func(string) (string, bool), home string) (string, string) {
	goos := opts.goos()
	exeDir := opts.exeDir()
	portable := isPortable(lookup, exeDir)

	configDir := ""
	if v, ok := lookup("CIRCLEFLIX_CONFIG_DIR"); ok && v != "" {
		configDir = expandUser(v, home)
	} else if portable {
		configDir = filepath.Join(exeDir, "data")
	} else if goos == "windows" {
		base := ""
		if v, ok := lookup("APPDATA"); ok && v != "" {
			base = v
		} else {
			base = filepath.Join(home, "AppData", "Roaming")
		}
		configDir = filepath.Join(base, "CircleFlix")
	} else {
		base := ""
		if v, ok := lookup("XDG_CONFIG_HOME"); ok && v != "" {
			base = v
		} else {
			base = filepath.Join(home, ".config")
		}
		configDir = filepath.Join(base, "circleflix")
	}

	stateDir := ""
	if v, ok := lookup("CIRCLEFLIX_STATE_DIR"); ok && v != "" {
		stateDir = expandUser(v, home)
	} else if portable {
		stateDir = filepath.Join(exeDir, "data", "state")
	} else if goos == "windows" {
		base := ""
		if v, ok := lookup("LOCALAPPDATA"); ok && v != "" {
			base = v
		} else {
			base = filepath.Join(home, "AppData", "Local")
		}
		stateDir = filepath.Join(base, "CircleFlix")
	} else {
		base := ""
		if v, ok := lookup("XDG_STATE_HOME"); ok && v != "" {
			base = v
		} else {
			base = filepath.Join(home, ".local", "state")
		}
		stateDir = filepath.Join(base, "circleflix")
	}
	return configDir, stateDir
}

func expandUser(p, home string) string {
	if p == "~" {
		return home
	}
	if strings.HasPrefix(p, "~/") || strings.HasPrefix(p, `~\`) {
		return filepath.Join(home, p[2:])
	}
	return p
}

const defaultStreamCacheMaxAgeSeconds = 7 * 24 * 60 * 60

func defaults(configDir, stateDir, home string) *Config {
	return &Config{
		ConfigDir:                configDir,
		StateDir:                 stateDir,
		DBPath:                   filepath.Join(stateDir, "circleflix.db"),
		LibraryPath:              filepath.Join(home, "Videos", "CircleLibrary"),
		Port:                     18765,
		PlayerMode:               "auto",
		PauseOnLowBattery:        true,
		UpdateCheckEnabled:       true,
		MaxConcurrentDownloads:   1,
		MaxConnectionsPerFile:    8,
		NotificationsEnabled:     true,
		StreamCacheMaxAgeSeconds: defaultStreamCacheMaxAgeSeconds,
	}
}

// Load resolves the effective Config.
//
// Directory resolution comes first (see resolveDirs) and decides where
// config.json lives. File layering then applies: an existing config.json
// wins outright (legacy files are not read); when config.json is absent
// but legacy .env/settings.json exist in the config dir, a one-time
// conversion computes effective values under the OLD Python precedence
// (OS env > .env > settings.json > defaults) for supported keys only,
// writes them sparsely to config.json (0600, atomic), and copies the
// originals to *.bak-go-migration backups (originals never moved or
// deleted). A malformed settings.json errors before anything is written,
// mirroring Python's fail-fast startup.
//
// Env overrides are applied at Load after the file layer, so
// CIRCLEFLIX_* environment variables always beat config.json values.
// (Directory env vars additionally decide where config.json was loaded
// from, exactly as in Python.)
func Load(opts Options) (*Config, ConversionReport, error) {
	lookup := opts.lookup()
	home, err := opts.home()
	if err != nil {
		return nil, ConversionReport{}, err
	}
	configDir, stateDir := resolveDirs(opts, lookup, home)
	cfg := defaults(configDir, stateDir, home)
	report := ConversionReport{Sources: map[string]Source{}}

	configPath := filepath.Join(configDir, "config.json")
	if fileExists(configPath) {
		data, err := os.ReadFile(configPath)
		if err != nil {
			return nil, ConversionReport{}, fmt.Errorf("read %s: %w", configPath, err)
		}
		values, err := parseJSONObject(data, configPath)
		if err != nil {
			return nil, ConversionReport{}, err
		}
		if err := applyJSONLayer(cfg, home, values); err != nil {
			return nil, ConversionReport{}, fmt.Errorf("apply %s: %w", configPath, err)
		}
	} else if fileExists(filepath.Join(configDir, ".env")) || fileExists(filepath.Join(configDir, "settings.json")) {
		conv, err := convertLegacy(cfg, home, configDir, lookup)
		if err != nil {
			return nil, ConversionReport{}, err
		}
		report = conv
	}
	// Fresh install (no config.json, no legacy files): defaults (+ env
	// below); no file is written until Save is called.

	if err := applyEnvLayer(cfg, home, lookup); err != nil {
		return nil, ConversionReport{}, err
	}
	return cfg, report, nil
}

func fileExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

// Save atomically writes the Config to <ConfigDir>/config.json
// (unique temp file + fsync + rename, mode 0600 because the file may
// contain TMDBAPIKey). Later settings-API writes use this single
// writer. The resolved directory keys (config_dir, state_dir) are
// never persisted: they are Load-time resolution outputs, and
// writing them would pin a portable folder to the paths resolved at
// save time. db_path likewise is only dropped when it equals the
// default-layout path for the current StateDir; a deliberately
// custom db_path differing from the default is a user setting and
// is preserved.
func (c *Config) Save() error {
	if c.ConfigDir == "" {
		return fmt.Errorf("config: cannot Save with empty ConfigDir")
	}
	data, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal config: %w", err)
	}
	var persisted map[string]json.RawMessage
	if err := json.Unmarshal(data, &persisted); err != nil {
		return fmt.Errorf("marshal config: %w", err)
	}
	for _, key := range []string{"config_dir", "state_dir"} {
		delete(persisted, key)
	}
	if c.DBPath == filepath.Join(c.StateDir, "circleflix.db") {
		delete(persisted, "db_path")
	}
	data, err = json.MarshalIndent(persisted, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal config: %w", err)
	}
	data = append(data, '\n')
	path := filepath.Join(c.ConfigDir, "config.json")
	if err := writeFileAtomic(path, data); err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	return nil
}

func writeFileAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("create dir %s: %w", dir, err)
	}
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return fmt.Errorf("create temp file in %s: %w", dir, err)
	}
	tmpName := tmp.Name()
	defer func() { _ = os.Remove(tmpName) }()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write temp config: %w", err)
	}
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("chmod temp config: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("sync temp config: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close temp config: %w", err)
	}
	if err := os.Rename(tmpName, path); err != nil {
		return fmt.Errorf("rename temp config to %s: %w", path, err)
	}
	syncDir(dir)
	return nil
}

func syncDir(dir string) {
	f, err := os.Open(dir)
	if err != nil {
		return
	}
	defer func() { _ = f.Close() }()
	_ = f.Sync()
}

// ---- key registry -------------------------------------------------------

type keyDef struct {
	name        string   // canonical config.json key
	envVars     []string // env aliases in Python AliasChoices order
	jsonNames   []string // extra settings.json/config.json names (field names)
	apply       func(raw string) (handled bool, err error)
	value       func() any
	skipConvert bool // dirs: resolved before files are read, never converted
}

func keyDefs(cfg *Config, home string) []keyDef {
	str := func(dst *string, expand bool) func(string) (bool, error) {
		return func(raw string) (bool, error) {
			v := raw
			if expand {
				v = expandUser(v, home)
			}
			*dst = v
			return true, nil
		}
	}
	trimExpand := func(dst *string) func(string) (bool, error) {
		return func(raw string) (bool, error) {
			v := strings.TrimSpace(raw)
			if v != "" {
				v = expandUser(v, home)
			}
			*dst = v
			return true, nil
		}
	}
	boolean := func(dst *bool) func(string) (bool, error) {
		return func(raw string) (bool, error) {
			v, err := parseBool(raw)
			if err != nil {
				return false, err
			}
			*dst = v
			return true, nil
		}
	}
	integer := func(dst *int, min, max int) func(string) (bool, error) {
		return func(raw string) (bool, error) {
			v, err := parseInt(raw)
			if err != nil {
				return false, err
			}
			if v < min || v > max {
				return false, fmt.Errorf("value %d out of range [%d, %d]", v, min, max)
			}
			*dst = v
			return true, nil
		}
	}
	// Stream-cache env parsing in streaming.py is lenient: invalid or
	// <=0 means "no override" rather than a startup error. handled=false
	// lets lower layers (or the default) apply instead.
	lenientInt64 := func(dst *int64) func(string) (bool, error) {
		return func(raw string) (bool, error) {
			v, err := strconv.ParseInt(strings.TrimSpace(raw), 10, 64)
			if err != nil || v <= 0 {
				return false, nil
			}
			*dst = v
			return true, nil
		}
	}

	return []keyDef{
		{name: "config_dir", envVars: []string{"CIRCLEFLIX_CONFIG_DIR"}, apply: str(&cfg.ConfigDir, true), value: func() any { return cfg.ConfigDir }, skipConvert: true},
		{name: "state_dir", envVars: []string{"CIRCLEFLIX_STATE_DIR"}, apply: str(&cfg.StateDir, true), value: func() any { return cfg.StateDir }, skipConvert: true},
		{name: "db_path", envVars: []string{"CIRCLEFLIX_DB_PATH", "CIRCLEFLIX_DATABASE_PATH", "CIRCLEFLIX_DB"}, apply: str(&cfg.DBPath, true), value: func() any { return cfg.DBPath }},
		{name: "library_path", envVars: []string{"CIRCLEFLIX_LIBRARY", "CIRCLEFLIX_LIBRARY_PATH"}, apply: str(&cfg.LibraryPath, true), value: func() any { return cfg.LibraryPath }},
		{name: "port", envVars: []string{"CIRCLEFLIX_PORT"}, apply: integer(&cfg.Port, 0, 1<<31-1), value: func() any { return cfg.Port }},
		{name: "player_mode", envVars: []string{"CIRCLEFLIX_PLAYER"}, jsonNames: []string{"player"}, apply: func(raw string) (bool, error) {
			cfg.PlayerMode = normalizePlayer(raw)
			return true, nil
		}, value: func() any { return cfg.PlayerMode }},
		{name: "player_path", envVars: []string{"CIRCLEFLIX_PLAYER_PATH"}, apply: trimExpand(&cfg.PlayerPath), value: func() any { return cfg.PlayerPath }},
		{name: "tmdb_api_key", envVars: []string{"CIRCLEFLIX_TMDB_API_KEY", "TMDB_API_KEY"}, apply: str(&cfg.TMDBAPIKey, false), value: func() any { return cfg.TMDBAPIKey }},
		{name: "lan", envVars: []string{"CIRCLEFLIX_LAN"}, apply: boolean(&cfg.LAN), value: func() any { return cfg.LAN }},
		{name: "pause_on_low_battery", envVars: []string{"CIRCLEFLIX_PAUSE_ON_LOW_BATTERY"}, apply: boolean(&cfg.PauseOnLowBattery), value: func() any { return cfg.PauseOnLowBattery }},
		{name: "update_check_enabled", envVars: []string{"CIRCLEFLIX_UPDATE_CHECK_ENABLED"}, apply: boolean(&cfg.UpdateCheckEnabled), value: func() any { return cfg.UpdateCheckEnabled }},
		{name: "aria2c_path", envVars: []string{"CIRCLEFLIX_ARIA2C_PATH"}, apply: trimExpand(&cfg.Aria2cPath), value: func() any { return cfg.Aria2cPath }},
		{name: "max_download_kbps", envVars: []string{"CIRCLEFLIX_MAX_DOWNLOAD_KBPS"}, apply: integer(&cfg.MaxDownloadKBPS, 0, 1<<31-1), value: func() any { return cfg.MaxDownloadKBPS }},
		{name: "max_concurrent_downloads", envVars: []string{"CIRCLEFLIX_MAX_CONCURRENT_DOWNLOADS"}, apply: integer(&cfg.MaxConcurrentDownloads, 1, 4), value: func() any { return cfg.MaxConcurrentDownloads }},
		{name: "max_connections_per_file", envVars: []string{"CIRCLEFLIX_DOWNLOAD_CONNECTIONS_PER_FILE"}, apply: integer(&cfg.MaxConnectionsPerFile, 1, 16), value: func() any { return cfg.MaxConnectionsPerFile }},
		{name: "notifications_enabled", envVars: []string{"CIRCLEFLIX_NOTIFICATIONS"}, jsonNames: []string{"notifications"}, apply: func(raw string) (bool, error) {
			switch strings.ToLower(strings.TrimSpace(raw)) {
			case "0", "false", "no", "off":
				cfg.NotificationsEnabled = false
			default:
				cfg.NotificationsEnabled = true
			}
			return true, nil
		}, value: func() any { return cfg.NotificationsEnabled }},
		{name: "stream_cache_max_bytes", envVars: []string{"CIRCLEFLIX_STREAM_CACHE_MAX_BYTES"}, apply: lenientInt64(&cfg.StreamCacheMaxBytes), value: func() any { return cfg.StreamCacheMaxBytes }},
		{name: "stream_cache_max_age_seconds", envVars: []string{"CIRCLEFLIX_STREAM_CACHE_MAX_AGE_SECONDS"}, apply: lenientInt64(&cfg.StreamCacheMaxAgeSeconds), value: func() any { return cfg.StreamCacheMaxAgeSeconds }},
		{name: "ffmpeg_path", envVars: []string{"CIRCLEFLIX_FFMPEG"}, jsonNames: []string{"ffmpeg"}, apply: trimExpand(&cfg.FFmpegPath), value: func() any { return cfg.FFmpegPath }},
		{name: "ffprobe_path", envVars: []string{"CIRCLEFLIX_FFPROBE"}, jsonNames: []string{"ffprobe"}, apply: trimExpand(&cfg.FFprobePath), value: func() any { return cfg.FFprobePath }},
	}
}

func normalizePlayer(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "auto", "vlc", "mpv", "mpc", "none":
		return strings.ToLower(strings.TrimSpace(raw))
	default:
		return "auto"
	}
}

func parseBool(raw string) (bool, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "1", "true", "yes", "on", "t", "y":
		return true, nil
	case "0", "false", "no", "off", "f", "n":
		return false, nil
	default:
		return false, fmt.Errorf("invalid boolean %q", raw)
	}
}

func parseInt(raw string) (int, error) {
	v, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil {
		return 0, fmt.Errorf("invalid integer %q: %w", raw, err)
	}
	return v, nil
}

// candidates returns the names a def may appear under in a JSON layer:
// env aliases first (Python AliasChoices order), then field/json names.
func (d keyDef) candidates() []string {
	out := make([]string, 0, len(d.envVars)+len(d.jsonNames)+1)
	out = append(out, d.envVars...)
	out = append(out, d.jsonNames...)
	out = append(out, d.name)
	return out
}

func applyJSONLayer(cfg *Config, home string, values map[string]any) error {
	for _, def := range keyDefs(cfg, home) {
		for _, name := range def.candidates() {
			rawVal, ok := values[name]
			if !ok {
				continue
			}
			raw, err := jsonValueToString(rawVal)
			if err != nil {
				return fmt.Errorf("key %s: %w", def.name, err)
			}
			handled, err := def.apply(raw)
			if err != nil {
				return fmt.Errorf("key %s: %w", def.name, err)
			}
			if handled {
				break
			}
		}
	}
	return nil
}

func applyEnvLayer(cfg *Config, home string, lookup func(string) (string, bool)) error {
	for _, def := range keyDefs(cfg, home) {
		for _, envVar := range def.envVars {
			raw, ok := lookup(envVar)
			if !ok {
				continue
			}
			handled, err := def.apply(raw)
			if err != nil {
				return fmt.Errorf("env %s (key %s): %w", envVar, def.name, err)
			}
			if handled {
				break
			}
			// Lenient keys (stream cache) fall through to the next alias.
		}
	}
	return nil
}

// ---- legacy conversion --------------------------------------------------

func convertLegacy(cfg *Config, home, configDir string, lookup func(string) (string, bool)) (ConversionReport, error) {
	report := ConversionReport{Sources: map[string]Source{}}
	settingsPath := filepath.Join(configDir, "settings.json")
	dotenvPath := filepath.Join(configDir, ".env")

	// Parse (and fail on malformed settings.json) before writing anything.
	var settingsValues map[string]any
	if fileExists(settingsPath) {
		data, err := os.ReadFile(settingsPath)
		if err != nil {
			return report, fmt.Errorf("read %s: %w", settingsPath, err)
		}
		settingsValues, err = parseJSONObject(data, settingsPath)
		if err != nil {
			return report, err
		}
	}
	var dotenvValues map[string]string
	if fileExists(dotenvPath) {
		data, err := os.ReadFile(dotenvPath)
		if err != nil {
			return report, fmt.Errorf("read %s: %w", dotenvPath, err)
		}
		dotenvValues = parseDotEnv(string(data))
	}

	converted := map[string]any{}
	for _, def := range keyDefs(cfg, home) {
		if def.skipConvert {
			continue
		}
		layers := []struct {
			source Source
			find   func() (string, bool, error)
		}{
			{SourceEnv, func() (string, bool, error) {
				for _, e := range def.envVars {
					if v, ok := lookup(e); ok {
						return v, true, nil
					}
				}
				return "", false, nil
			}},
			{SourceDotEnv, func() (string, bool, error) {
				for _, e := range def.envVars {
					if v, ok := dotenvValues[e]; ok {
						return v, true, nil
					}
				}
				return "", false, nil
			}},
			{SourceSettingsJSON, func() (string, bool, error) {
				if settingsValues == nil {
					return "", false, nil
				}
				for _, name := range def.candidates() {
					if v, ok := settingsValues[name]; ok {
						s, err := jsonValueToString(v)
						if err != nil {
							return "", false, fmt.Errorf("key %s: %w", name, err)
						}
						return s, true, nil
					}
				}
				return "", false, nil
			}},
		}
		for _, layer := range layers {
			raw, found, findErr := layer.find()
			if findErr != nil {
				return report, fmt.Errorf("convert key %s from %s: %w", def.name, layer.source, findErr)
			}
			if !found {
				continue
			}
			handled, err := def.apply(raw)
			if err != nil {
				return report, fmt.Errorf("convert key %s from %s: %w", def.name, layer.source, err)
			}
			if !handled {
				continue
			}
			v := def.value()
			if v == nil || v == "" {
				break
			}
			converted[def.name] = v
			report.Sources[def.name] = layer.source
			break
		}
	}

	// Same rule as Save: a db_path equal to the default-layout path
	// is a resolution output, not a conversion; a custom value is
	// preserved in the sparse config.json.
	if v, ok := converted["db_path"]; ok {
		if s, ok := v.(string); ok && s == filepath.Join(cfg.StateDir, "circleflix.db") {
			delete(converted, "db_path")
			delete(report.Sources, "db_path")
		}
	}

	// Backups first (copies only; originals are never moved/deleted, and
	// an existing backup is never clobbered), then the sparse config.json.
	for _, src := range []string{settingsPath, dotenvPath} {
		if !fileExists(src) {
			continue
		}
		backup := src + ".bak-go-migration"
		if fileExists(backup) {
			continue
		}
		data, err := os.ReadFile(src)
		if err != nil {
			return report, fmt.Errorf("read %s for backup: %w", src, err)
		}
		if err := writeFileAtomic(backup, data); err != nil {
			return report, fmt.Errorf("write backup %s: %w", backup, err)
		}
		report.Backups = append(report.Backups, backup)
	}

	data, err := json.MarshalIndent(converted, "", "  ")
	if err != nil {
		return report, fmt.Errorf("marshal converted config: %w", err)
	}
	data = append(data, '\n')
	configPath := filepath.Join(configDir, "config.json")
	if err := writeFileAtomic(configPath, data); err != nil {
		return report, fmt.Errorf("write %s: %w", configPath, err)
	}

	report.Converted = true
	for k := range converted {
		report.Keys = append(report.Keys, k)
	}
	sort.Strings(report.Keys)
	sort.Strings(report.Backups)
	return report, nil
}

func parseDotEnv(content string) map[string]string {
	out := map[string]string{}
	for _, line := range strings.Split(content, "\n") {
		line = strings.TrimSpace(strings.TrimSuffix(line, "\r"))
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		line = strings.TrimPrefix(line, "export ")
		key, value, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		key = strings.TrimSpace(key)
		value = strings.TrimSpace(value)
		if len(value) >= 2 {
			if (value[0] == '"' && value[len(value)-1] == '"') || (value[0] == '\'' && value[len(value)-1] == '\'') {
				value = value[1 : len(value)-1]
			}
		}
		out[key] = value
	}
	return out
}

func parseJSONObject(data []byte, path string) (map[string]any, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var values map[string]any
	if err := dec.Decode(&values); err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	if values == nil {
		return nil, fmt.Errorf("parse %s: expected a JSON object", path)
	}
	return values, nil
}

func jsonValueToString(v any) (string, error) {
	switch t := v.(type) {
	case nil:
		return "", nil
	case string:
		return t, nil
	case bool:
		return strconv.FormatBool(t), nil
	case json.Number:
		return t.String(), nil
	default:
		return "", fmt.Errorf("expected string/number/boolean, got %T", v)
	}
}
