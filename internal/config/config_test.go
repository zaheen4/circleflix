package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

type testDirs struct {
	root      string
	home      string
	configDir string
	stateDir  string
	exeDir    string
}

func newTestDirs(t *testing.T) testDirs {
	t.Helper()
	root := t.TempDir()
	return testDirs{
		root:      root,
		home:      filepath.Join(root, "home"),
		configDir: filepath.Join(root, "config"),
		stateDir:  filepath.Join(root, "state"),
		exeDir:    filepath.Join(root, "exe"),
	}
}

func (d testDirs) options(env map[string]string) Options {
	withDirs := map[string]string{
		"CIRCLEFLIX_CONFIG_DIR": d.configDir,
		"CIRCLEFLIX_STATE_DIR":  d.stateDir,
	}
	for k, v := range env {
		withDirs[k] = v
	}
	return Options{
		LookupEnv: func(key string) (string, bool) {
			v, ok := withDirs[key]
			return v, ok
		},
		HomeDir: d.home,
		ExeDir:  d.exeDir,
		GOOS:    "linux",
	}
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestLoadDefaultsAndPrecedence(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name       string
		env        map[string]string
		configJSON string
		wantPort   int
		wantPlayer string
	}{
		{
			name:       "defaults only",
			wantPort:   18765,
			wantPlayer: "auto",
		},
		{
			name:       "config alias keys",
			configJSON: `{"CIRCLEFLIX_PORT": 21001, "CIRCLEFLIX_PLAYER": "MPV"}`,
			wantPort:   21001,
			wantPlayer: "mpv",
		},
		{
			name:       "config field names",
			configJSON: `{"port": 21002, "player": "vlc"}`,
			wantPort:   21002,
			wantPlayer: "vlc",
		},
		{
			name:       "env only",
			env:        map[string]string{"CIRCLEFLIX_PORT": "21004", "CIRCLEFLIX_PLAYER": " VLC "},
			wantPort:   21004,
			wantPlayer: "vlc",
		},
		{
			name:       "precedence env over config",
			env:        map[string]string{"CIRCLEFLIX_PORT": "21011"},
			configJSON: `{"CIRCLEFLIX_PORT": 21012}`,
			wantPort:   21011,
			wantPlayer: "auto",
		},
		{
			name:       "bogus player coerces to auto",
			env:        map[string]string{"CIRCLEFLIX_PLAYER": "totem"},
			wantPort:   18765,
			wantPlayer: "auto",
		},
		{
			name:       "removed mpc mode coerces to auto",
			env:        map[string]string{"CIRCLEFLIX_PLAYER": "mpc"},
			wantPort:   18765,
			wantPlayer: "auto",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			d := newTestDirs(t)
			if tt.configJSON != "" {
				writeFile(t, filepath.Join(d.configDir, "config.json"), tt.configJSON)
			}
			cfg, err := Load(d.options(tt.env))
			if err != nil {
				t.Fatalf("Load: %v", err)
			}
			if cfg.Port != tt.wantPort {
				t.Errorf("Port = %d, want %d", cfg.Port, tt.wantPort)
			}
			if cfg.PlayerMode != tt.wantPlayer {
				t.Errorf("PlayerMode = %q, want %q", cfg.PlayerMode, tt.wantPlayer)
			}
			wantLib := filepath.Join(d.home, "Videos", "CircleLibrary")
			if cfg.LibraryPath != wantLib {
				t.Errorf("LibraryPath = %q, want default %q", cfg.LibraryPath, wantLib)
			}
			if cfg.DBPath != filepath.Join(d.stateDir, "circleflix.db") {
				t.Errorf("DBPath = %q, want %q", cfg.DBPath, filepath.Join(d.stateDir, "circleflix.db"))
			}
		})
	}
}

// Legacy .env/settings.json files are ignored entirely: Load reads
// only config.json (+ env), writes nothing, and never modifies them.
func TestLegacyFilesIgnored(t *testing.T) {
	t.Parallel()
	d := newTestDirs(t)
	seededLib := filepath.Join(d.root, "seeded-library")
	writeFile(t, filepath.Join(d.configDir, ".env"), "CIRCLEFLIX_LIBRARY="+seededLib+"\n")
	writeFile(t, filepath.Join(d.configDir, "settings.json"),
		`{"CIRCLEFLIX_LIBRARY": "`+seededLib+`", "CIRCLEFLIX_PORT": 21041}`)

	cfg, err := Load(d.options(nil))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Port != 18765 {
		t.Errorf("Port = %d, want default 18765 (settings.json ignored)", cfg.Port)
	}
	if want := filepath.Join(d.home, "Videos", "CircleLibrary"); cfg.LibraryPath != want {
		t.Errorf("LibraryPath = %q, want default %q (.env ignored)", cfg.LibraryPath, want)
	}
	if _, statErr := os.Stat(filepath.Join(d.configDir, "config.json")); !os.IsNotExist(statErr) {
		t.Errorf("config.json written by Load (stat err = %v), want none", statErr)
	}
}

func TestLibraryAliasPrecedence(t *testing.T) {
	t.Parallel()
	d := newTestDirs(t)
	first := filepath.Join(d.root, "alias-library")
	second := filepath.Join(d.root, "alias-library-path")
	cfg, err := Load(d.options(map[string]string{
		"CIRCLEFLIX_LIBRARY":      first,
		"CIRCLEFLIX_LIBRARY_PATH": second,
	}))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.LibraryPath != first {
		t.Errorf("LibraryPath = %q, want first alias %q", cfg.LibraryPath, first)
	}
}

func TestMalformedConfigJSONFailsFast(t *testing.T) {
	t.Parallel()
	d := newTestDirs(t)
	writeFile(t, filepath.Join(d.configDir, "config.json"), "{ not json")

	if _, err := Load(d.options(nil)); err == nil {
		t.Fatal("Load with malformed config.json: want error, got nil")
	}
}

func TestEnvOverridesAfterConfigJSON(t *testing.T) {
	t.Parallel()
	d := newTestDirs(t)
	writeFile(t, filepath.Join(d.configDir, "config.json"), `{"CIRCLEFLIX_PORT": 21061}`)
	cfg, err := Load(d.options(map[string]string{"CIRCLEFLIX_PORT": "21062", "TMDB_API_KEY": "env-token"}))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Port != 21062 {
		t.Errorf("Port = %d, want env override 21062 over config.json 21061", cfg.Port)
	}
	if cfg.TMDBAPIKey != "env-token" {
		t.Errorf("TMDBAPIKey from TMDB_API_KEY alias = %q", cfg.TMDBAPIKey)
	}
}

func TestSaveRoundTrip(t *testing.T) {
	t.Parallel()
	d := newTestDirs(t)
	cfg, err := Load(d.options(nil))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	cfg.LibraryPath = filepath.Join(d.root, "saved-library")
	cfg.TMDBAPIKey = "saved-token"
	if err := cfg.Save(); err != nil {
		t.Fatalf("Save: %v", err)
	}
	info, err := os.Stat(filepath.Join(d.configDir, "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" {
		if perm := info.Mode().Perm(); perm != 0o600 {
			t.Errorf("config.json perm = %o, want 600", perm)
		}
	}
	loaded, err := Load(d.options(nil))
	if err != nil {
		t.Fatalf("reload: %v", err)
	}
	if loaded.LibraryPath != cfg.LibraryPath || loaded.TMDBAPIKey != "saved-token" {
		t.Errorf("round-trip = library %q tmdb %q", loaded.LibraryPath, loaded.TMDBAPIKey)
	}
	if !loaded.TMDBConfigured() {
		t.Error("TMDBConfigured = false, want true")
	}
}

// TestSaveDoesNotPersistResolvedDirs pins: config_dir/state_dir/
// db_path are Load-time resolution outputs and must never be written
// to config.json, or a moved portable folder resurrects the old
// absolute paths on the next load.
func TestSaveDoesNotPersistResolvedDirs(t *testing.T) {
	t.Parallel()
	d := newTestDirs(t)
	cfg, err := Load(d.options(nil))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	cfg.LibraryPath = filepath.Join(d.root, "library")
	if err := cfg.Save(); err != nil {
		t.Fatalf("Save: %v", err)
	}
	data, err := os.ReadFile(filepath.Join(d.configDir, "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	var persisted map[string]any
	if err := json.Unmarshal(data, &persisted); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"config_dir", "state_dir", "db_path"} {
		if _, ok := persisted[key]; ok {
			t.Errorf("config.json contains %q, want resolved dirs never persisted", key)
		}
	}
	if persisted["library_path"] != cfg.LibraryPath {
		t.Errorf("library_path = %v, want %q (user settings still persist)", persisted["library_path"], cfg.LibraryPath)
	}

	// Portable-move simulation: copy config.json into a fresh layout
	// and confirm resolution follows the new dirs, not the saved ones.
	d2 := newTestDirs(t)
	if err := os.MkdirAll(d2.configDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(d2.configDir, "config.json"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	moved, err := Load(d2.options(nil))
	if err != nil {
		t.Fatalf("Load after move: %v", err)
	}
	if moved.StateDir != d2.stateDir {
		t.Errorf("StateDir after move = %q, want %q", moved.StateDir, d2.stateDir)
	}
	if moved.DBPath != filepath.Join(d2.stateDir, "circleflix.db") {
		t.Errorf("DBPath after move = %q, want under new state dir", moved.DBPath)
	}
	if moved.LibraryPath != cfg.LibraryPath {
		t.Errorf("LibraryPath after move = %q, want preserved %q", moved.LibraryPath, cfg.LibraryPath)
	}
}

// TestSavePreservesCustomDBPath pins M2: a db_path differing from
// the default-layout path is a deliberate user setting and must
// survive Load -> Save -> Load; only the default-layout value is
// dropped as a resolution output.
func TestSavePreservesCustomDBPath(t *testing.T) {
	t.Parallel()
	d := newTestDirs(t)
	cfg, err := Load(d.options(nil))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	custom := filepath.Join(d.root, "custom", "my-library.db")
	cfg.DBPath = custom
	if err := cfg.Save(); err != nil {
		t.Fatalf("Save: %v", err)
	}
	data, err := os.ReadFile(filepath.Join(d.configDir, "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	var persisted map[string]any
	if err := json.Unmarshal(data, &persisted); err != nil {
		t.Fatal(err)
	}
	if persisted["db_path"] != custom {
		t.Errorf("persisted db_path = %v, want custom %q preserved", persisted["db_path"], custom)
	}
	loaded, err := Load(d.options(nil))
	if err != nil {
		t.Fatalf("reload: %v", err)
	}
	if loaded.DBPath != custom {
		t.Errorf("DBPath after round-trip = %q, want custom %q", loaded.DBPath, custom)
	}
}

// A db_path in config.json is honored on Load (custom locations are
// a deliberate user setting); Save-side persistence of the same rule
// is covered by TestSavePreservesCustomDBPath.
func TestConfigJSONDBPathHonored(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name     string
		setValue func(d testDirs) string
	}{
		{
			name:     "default-layout db_path",
			setValue: func(d testDirs) string { return filepath.Join(d.stateDir, "circleflix.db") },
		},
		{
			name:     "custom db_path",
			setValue: func(d testDirs) string { return filepath.Join(d.root, "elsewhere", "mine.db") },
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d := newTestDirs(t)
			want := tc.setValue(d)
			writeFile(t, filepath.Join(d.configDir, "config.json"),
				`{"db_path": `+jsonQuote(want)+`, "port": 21007}`)
			cfg, err := Load(d.options(nil))
			if err != nil {
				t.Fatalf("Load: %v", err)
			}
			if cfg.DBPath != want {
				t.Fatalf("DBPath = %q, want %q", cfg.DBPath, want)
			}
			if cfg.Port != 21007 {
				t.Errorf("Port = %d, want 21007", cfg.Port)
			}
		})
	}
}
func jsonQuote(s string) string {
	data, _ := json.Marshal(s)
	return string(data)
}

func TestPortableDirs(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name        string
		env         map[string]string
		portableTxt bool
	}{
		{
			name: "portable via env var",
			env:  map[string]string{"CIRCLEFLIX_PORTABLE": "1"},
		},
		{
			name:        "portable via portable.txt",
			portableTxt: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			d := newTestDirs(t)
			if tt.portableTxt {
				writeFile(t, filepath.Join(d.exeDir, "portable.txt"), "")
			}
			opts := d.options(tt.env)
			// Remove dir env overrides to exercise portable resolution.
			orig := opts.LookupEnv
			opts.LookupEnv = func(key string) (string, bool) {
				if key == "CIRCLEFLIX_CONFIG_DIR" || key == "CIRCLEFLIX_STATE_DIR" {
					return "", false
				}
				return orig(key)
			}
			cfg, err := Load(opts)
			if err != nil {
				t.Fatalf("Load: %v", err)
			}
			wantConfig := filepath.Join(d.exeDir, "data")
			wantState := filepath.Join(d.exeDir, "data", "state")
			if cfg.ConfigDir != wantConfig {
				t.Errorf("ConfigDir = %q, want %q", cfg.ConfigDir, wantConfig)
			}
			if cfg.StateDir != wantState {
				t.Errorf("StateDir = %q, want %q", cfg.StateDir, wantState)
			}
		})
	}

	t.Run("config env overrides portable", func(t *testing.T) {
		t.Parallel()
		d := newTestDirs(t)
		explicit := filepath.Join(d.root, "explicit-config")
		opts := d.options(map[string]string{
			"CIRCLEFLIX_PORTABLE":   "1",
			"CIRCLEFLIX_CONFIG_DIR": explicit,
		})
		orig := opts.LookupEnv
		opts.LookupEnv = func(key string) (string, bool) {
			if key == "CIRCLEFLIX_STATE_DIR" {
				return "", false
			}
			return orig(key)
		}
		cfg, err := Load(opts)
		if err != nil {
			t.Fatalf("Load: %v", err)
		}
		if cfg.ConfigDir != explicit {
			t.Errorf("ConfigDir = %q, want explicit %q", cfg.ConfigDir, explicit)
		}
		if want := filepath.Join(d.exeDir, "data", "state"); cfg.StateDir != want {
			t.Errorf("StateDir = %q, want portable %q", cfg.StateDir, want)
		}
	})
}

func TestWindowsPlatformDirs(t *testing.T) {
	t.Parallel()
	d := newTestDirs(t)
	appdata := filepath.Join(d.root, "Roaming")
	local := filepath.Join(d.root, "Local")
	opts := Options{
		LookupEnv: func(key string) (string, bool) {
			switch key {
			case "APPDATA":
				return appdata, true
			case "LOCALAPPDATA":
				return local, true
			}
			return "", false
		},
		HomeDir: d.home,
		ExeDir:  d.exeDir,
		GOOS:    "windows",
	}
	cfg, err := Load(opts)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if got, want := cfg.ConfigDir, filepath.Join(appdata, "CircleFlix"); got != want {
		t.Errorf("ConfigDir = %q, want %q", got, want)
	}
	if got, want := cfg.StateDir, filepath.Join(local, "CircleFlix"); got != want {
		t.Errorf("StateDir = %q, want %q", got, want)
	}
	if !strings.HasSuffix(cfg.ConfigDir, "CircleFlix") {
		t.Errorf("ConfigDir suffix = %q", cfg.ConfigDir)
	}
}

func TestInvalidEnvIntegerErrors(t *testing.T) {
	t.Parallel()
	d := newTestDirs(t)
	_, err := Load(d.options(map[string]string{"CIRCLEFLIX_PORT": "not-a-port"}))
	if err == nil {
		t.Fatal("want error for CIRCLEFLIX_PORT=not-a-port")
	}
	if !strings.Contains(err.Error(), "CIRCLEFLIX_PORT") {
		t.Errorf("error %q does not name CIRCLEFLIX_PORT", err)
	}
}

func TestStreamCacheAndNotificationEnvParsing(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name       string
		env        map[string]string
		wantBytes  int64
		wantAge    int64
		wantNotify bool
	}{
		{name: "defaults", wantAge: 604800, wantNotify: true},
		{name: "valid values", env: map[string]string{
			"CIRCLEFLIX_STREAM_CACHE_MAX_BYTES":       "12345",
			"CIRCLEFLIX_STREAM_CACHE_MAX_AGE_SECONDS": "3600",
			"CIRCLEFLIX_NOTIFICATIONS":                "off",
		}, wantBytes: 12345, wantAge: 3600, wantNotify: false},
		{name: "invalid stream values fall back", env: map[string]string{
			"CIRCLEFLIX_STREAM_CACHE_MAX_BYTES":       "junk",
			"CIRCLEFLIX_STREAM_CACHE_MAX_AGE_SECONDS": "0",
			"CIRCLEFLIX_NOTIFICATIONS":                "yes",
		}, wantAge: 604800, wantNotify: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			d := newTestDirs(t)
			cfg, err := Load(d.options(tt.env))
			if err != nil {
				t.Fatalf("Load: %v", err)
			}
			if cfg.StreamCacheMaxBytes != tt.wantBytes {
				t.Errorf("StreamCacheMaxBytes = %d, want %d", cfg.StreamCacheMaxBytes, tt.wantBytes)
			}
			if cfg.StreamCacheMaxAgeSeconds != tt.wantAge {
				t.Errorf("StreamCacheMaxAgeSeconds = %d, want %d", cfg.StreamCacheMaxAgeSeconds, tt.wantAge)
			}
			if cfg.NotificationsEnabled != tt.wantNotify {
				t.Errorf("NotificationsEnabled = %v, want %v", cfg.NotificationsEnabled, tt.wantNotify)
			}
		})
	}
}
