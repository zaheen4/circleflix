package config

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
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
		name         string
		env          map[string]string
		dotenv       string
		settingsJSON string
		wantPort     int
		wantPlayer   string
		wantSource   Source // expected conversion source for port ("" if none)
	}{
		{
			name:       "defaults only",
			wantPort:   18765,
			wantPlayer: "auto",
		},
		{
			name:         "settings json alias keys",
			settingsJSON: `{"CIRCLEFLIX_PORT": 21001, "CIRCLEFLIX_PLAYER": "MPV"}`,
			wantPort:     21001,
			wantPlayer:   "mpv",
			wantSource:   SourceSettingsJSON,
		},
		{
			name:         "settings json field names",
			settingsJSON: `{"port": 21002, "player": "vlc"}`,
			wantPort:     21002,
			wantPlayer:   "vlc",
			wantSource:   SourceSettingsJSON,
		},
		{
			name:       "dotenv only",
			dotenv:     "CIRCLEFLIX_PORT=21003\nCIRCLEFLIX_PLAYER=mpc\n",
			wantPort:   21003,
			wantPlayer: "mpc",
			wantSource: SourceDotEnv,
		},
		{
			name:       "env only",
			env:        map[string]string{"CIRCLEFLIX_PORT": "21004", "CIRCLEFLIX_PLAYER": " VLC "},
			wantPort:   21004,
			wantPlayer: "vlc",
			// No legacy files: no conversion happens, env applies at Load.
			wantSource: "",
		},
		{
			name:         "precedence env over dotenv over settings",
			env:          map[string]string{"CIRCLEFLIX_PORT": "21011"},
			dotenv:       "CIRCLEFLIX_PORT=21013\n",
			settingsJSON: `{"CIRCLEFLIX_PORT": 21012}`,
			wantPort:     21011,
			wantPlayer:   "auto",
			wantSource:   SourceEnv,
		},
		{
			name:         "precedence dotenv over settings",
			dotenv:       "CIRCLEFLIX_PORT=21023\n",
			settingsJSON: `{"CIRCLEFLIX_PORT": 21022}`,
			wantPort:     21023,
			wantPlayer:   "auto",
			wantSource:   SourceDotEnv,
		},
		{
			name:       "bogus player coerces to auto",
			env:        map[string]string{"CIRCLEFLIX_PLAYER": "totem"},
			wantPort:   18765,
			wantPlayer: "auto",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			d := newTestDirs(t)
			if tt.dotenv != "" {
				writeFile(t, filepath.Join(d.configDir, ".env"), tt.dotenv)
			}
			if tt.settingsJSON != "" {
				writeFile(t, filepath.Join(d.configDir, "settings.json"), tt.settingsJSON)
			}
			cfg, report, err := Load(d.options(tt.env))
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
			if tt.wantSource != "" {
				if !report.Converted {
					t.Fatalf("expected conversion, got report %+v", report)
				}
				if got := report.Sources["port"]; got != tt.wantSource {
					t.Errorf("port source = %q, want %q (all: %v)", got, tt.wantSource, report.Sources)
				}
			}
		})
	}
}

func TestInstallerDotenvShadowsSettingsJSON(t *testing.T) {
	t.Parallel()
	d := newTestDirs(t)
	seededLib := filepath.Join(d.root, "installer-seeded-library")
	inappLib := filepath.Join(d.root, "inapp-library")
	writeFile(t, filepath.Join(d.configDir, ".env"), "CIRCLEFLIX_LIBRARY="+seededLib+"\n")
	writeFile(t, filepath.Join(d.configDir, "settings.json"),
		`{"CIRCLEFLIX_LIBRARY": "`+inappLib+`", "CIRCLEFLIX_PORT": 21041}`)

	cfg, _, err := Load(d.options(nil))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.LibraryPath != seededLib {
		t.Errorf("LibraryPath = %q, want installer-seeded %q", cfg.LibraryPath, seededLib)
	}
	if cfg.Port != 21041 {
		t.Errorf("Port = %d, want 21041 (settings.json applies per-field)", cfg.Port)
	}
}

func TestLibraryAliasPrecedence(t *testing.T) {
	t.Parallel()
	d := newTestDirs(t)
	first := filepath.Join(d.root, "alias-library")
	second := filepath.Join(d.root, "alias-library-path")
	cfg, _, err := Load(d.options(map[string]string{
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

func TestMalformedSettingsJSONFailsFast(t *testing.T) {
	t.Parallel()
	d := newTestDirs(t)
	writeFile(t, filepath.Join(d.configDir, "settings.json"), "{ not json")

	_, _, err := Load(d.options(nil))
	if err == nil {
		t.Fatal("Load with malformed settings.json: want error, got nil")
	}
	if _, statErr := os.Stat(filepath.Join(d.configDir, "config.json")); !os.IsNotExist(statErr) {
		t.Errorf("config.json written despite malformed settings.json (stat err = %v)", statErr)
	}
	if _, statErr := os.Stat(filepath.Join(d.configDir, "settings.json.bak-go-migration")); !os.IsNotExist(statErr) {
		t.Errorf("backup written despite malformed settings.json (stat err = %v)", statErr)
	}
}

func TestConversionBackupsAndPreservation(t *testing.T) {
	t.Parallel()
	d := newTestDirs(t)
	settingsContent := `{"CIRCLEFLIX_PORT": 21051, "CIRCLEFLIX_TMDB_API_KEY": "test-token", "unknown_key": 1}` + "\n"
	dotenvContent := "CIRCLEFLIX_PLAYER=mpv\nCIRCLEFLIX_PORT=21052\n"
	writeFile(t, filepath.Join(d.configDir, "settings.json"), settingsContent)
	writeFile(t, filepath.Join(d.configDir, ".env"), dotenvContent)

	cfg, report, err := Load(d.options(nil))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if !report.Converted {
		t.Fatalf("report.Converted = false, want true (%+v)", report)
	}
	if cfg.Port != 21052 || cfg.PlayerMode != "mpv" || cfg.TMDBAPIKey != "test-token" {
		t.Errorf("converted cfg = port %d player %q tmdb %q", cfg.Port, cfg.PlayerMode, cfg.TMDBAPIKey)
	}
	if got := report.Sources["port"]; got != SourceDotEnv {
		t.Errorf("port source = %q, want .env", got)
	}
	if got := report.Sources["tmdb_api_key"]; got != SourceSettingsJSON {
		t.Errorf("tmdb source = %q, want settings.json", got)
	}
	for _, k := range []string{"port", "player_mode", "tmdb_api_key"} {
		found := false
		for _, got := range report.Keys {
			if got == k {
				found = true
			}
		}
		if !found {
			t.Errorf("report.Keys %v missing %q", report.Keys, k)
		}
	}

	// config.json written, mode 0600, sparse (no unknown_key, no dirs).
	configPath := filepath.Join(d.configDir, "config.json")
	info, err := os.Stat(configPath)
	if err != nil {
		t.Fatalf("stat config.json: %v", err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Errorf("config.json perm = %o, want 600", perm)
	}
	data, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	var written map[string]any
	if err := json.Unmarshal(data, &written); err != nil {
		t.Fatalf("config.json not valid JSON: %v", err)
	}
	if _, ok := written["unknown_key"]; ok {
		t.Errorf("config.json contains unsupported unknown_key: %s", data)
	}
	if _, ok := written["config_dir"]; ok {
		t.Errorf("config.json contains config_dir (dirs must not be converted): %s", data)
	}
	if written["port"] != float64(21052) {
		t.Errorf("config.json port = %v, want 21052", written["port"])
	}

	// Backups created with identical content; originals preserved exactly.
	for name, want := range map[string]string{
		"settings.json":                  settingsContent,
		".env":                           dotenvContent,
		"settings.json.bak-go-migration": settingsContent,
		".env.bak-go-migration":          dotenvContent,
	} {
		got, err := os.ReadFile(filepath.Join(d.configDir, name))
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		if string(got) != want {
			t.Errorf("%s = %q, want %q (originals/backups must be preserved byte-for-byte)", name, got, want)
		}
	}
	if len(report.Backups) != 2 {
		t.Errorf("report.Backups = %v, want 2 entries", report.Backups)
	}

	// Second Load: config.json now exists, no reconversion, legacy edits ignored.
	writeFile(t, filepath.Join(d.configDir, ".env"), "CIRCLEFLIX_PORT=21999\n")
	cfg2, report2, err := Load(d.options(nil))
	if err != nil {
		t.Fatalf("second Load: %v", err)
	}
	if report2.Converted {
		t.Errorf("second Load reconverted: %+v", report2)
	}
	if cfg2.Port != 21052 {
		t.Errorf("second Load Port = %d, want 21052 from config.json", cfg2.Port)
	}
}

func TestEnvOverridesAfterConfigJSON(t *testing.T) {
	t.Parallel()
	d := newTestDirs(t)
	writeFile(t, filepath.Join(d.configDir, "settings.json"), `{"CIRCLEFLIX_PORT": 21061}`)
	if _, _, err := Load(d.options(nil)); err != nil {
		t.Fatalf("conversion Load: %v", err)
	}
	cfg, _, err := Load(d.options(map[string]string{"CIRCLEFLIX_PORT": "21062", "TMDB_API_KEY": "env-token"}))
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
	cfg, _, err := Load(d.options(nil))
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
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Errorf("config.json perm = %o, want 600", perm)
	}
	loaded, _, err := Load(d.options(nil))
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

// TestSaveDoesNotPersistResolvedDirs pins F-08: config_dir/state_dir/
// db_path are Load-time resolution outputs and must never be written
// to config.json, or a moved portable folder resurrects the old
// absolute paths on the next load.
func TestSaveDoesNotPersistResolvedDirs(t *testing.T) {
	t.Parallel()
	d := newTestDirs(t)
	cfg, _, err := Load(d.options(nil))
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
	moved, _, err := Load(d2.options(nil))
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
	cfg, _, err := Load(d.options(nil))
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
	loaded, _, err := Load(d.options(nil))
	if err != nil {
		t.Fatalf("reload: %v", err)
	}
	if loaded.DBPath != custom {
		t.Errorf("DBPath after round-trip = %q, want custom %q", loaded.DBPath, custom)
	}
}

// TestLegacyConversionDBPathRule pins the same rule for the sparse
// legacy-conversion write: a settings.json db_path equal to the
// default-layout path is not converted into config.json, while a
// custom one is preserved (and honored on the next load).
func TestLegacyConversionDBPathRule(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name       string
		setValue   func(d testDirs) string
		wantInFile bool
	}{
		{
			name:       "default-layout db_path not converted",
			setValue:   func(d testDirs) string { return filepath.Join(d.stateDir, "circleflix.db") },
			wantInFile: false,
		},
		{
			name:       "custom db_path converted",
			setValue:   func(d testDirs) string { return filepath.Join(d.root, "elsewhere", "mine.db") },
			wantInFile: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d := newTestDirs(t)
			want := tc.setValue(d)
			writeFile(t, filepath.Join(d.configDir, "settings.json"),
				`{"db_path": `+jsonQuote(want)+`, "port": 21007}`)
			cfg, _, err := Load(d.options(nil))
			if err != nil {
				t.Fatalf("Load: %v", err)
			}
			if cfg.DBPath != want {
				t.Fatalf("DBPath = %q, want %q", cfg.DBPath, want)
			}
			data, err := os.ReadFile(filepath.Join(d.configDir, "config.json"))
			if err != nil {
				t.Fatal(err)
			}
			var persisted map[string]any
			if err := json.Unmarshal(data, &persisted); err != nil {
				t.Fatal(err)
			}
			_, present := persisted["db_path"]
			if present != tc.wantInFile {
				t.Errorf("config.json db_path present = %v, want %v (file: %s)", present, tc.wantInFile, data)
			}
			if present && persisted["db_path"] != want {
				t.Errorf("persisted db_path = %v, want %q", persisted["db_path"], want)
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
			cfg, _, err := Load(opts)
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
		cfg, _, err := Load(opts)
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
	cfg, _, err := Load(opts)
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
	_, _, err := Load(d.options(map[string]string{"CIRCLEFLIX_PORT": "not-a-port"}))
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
			cfg, _, err := Load(d.options(tt.env))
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

func TestLegacyFixtureConversion(t *testing.T) {
	t.Parallel()
	fixtureDir := filepath.Join("..", "..", "testdata", "parity", "legacy-db")
	settingsData, err := os.ReadFile(filepath.Join(fixtureDir, "settings-legacy.json"))
	if err != nil {
		t.Skipf("legacy fixtures not delivered yet: %v", err)
	}
	dotenvData, err := os.ReadFile(filepath.Join(fixtureDir, "dotEnv-legacy.txt"))
	if err != nil {
		t.Skipf("legacy fixtures not delivered yet: %v", err)
	}

	d := newTestDirs(t)
	writeFile(t, filepath.Join(d.configDir, "settings.json"), string(settingsData))
	writeFile(t, filepath.Join(d.configDir, ".env"), string(dotenvData))

	cfg, report, err := Load(d.options(nil))
	if err != nil {
		t.Fatalf("Load legacy fixtures: %v", err)
	}
	// expected.json effective values: library from .env (shadows settings),
	// player/port from settings.json, tmdb key from .env (synthetic fake;
	// asserted by SHA-256 from expected.json, never printed).
	if cfg.LibraryPath != "/srv/circleflix/library-dotenv" {
		t.Errorf("LibraryPath = %q, want /srv/circleflix/library-dotenv", cfg.LibraryPath)
	}
	if cfg.PlayerMode != "mpv" || cfg.Port != 18799 {
		t.Errorf("player/port = %q/%d, want mpv/18799", cfg.PlayerMode, cfg.Port)
	}
	sum := sha256.Sum256([]byte(cfg.TMDBAPIKey))
	if got := hex.EncodeToString(sum[:]); got != "882e656ea986d4b4ac6532320ae8bc4c56df54c8e5bcd639b6a7bd7fd9a11854" {
		t.Errorf("tmdb key sha256 = %s, want fixture hash from expected.json", got)
	}
	wantSources := map[string]Source{
		"library_path": SourceDotEnv,
		"player_mode":  SourceSettingsJSON,
		"port":         SourceSettingsJSON,
		"tmdb_api_key": SourceDotEnv,
	}
	for key, want := range wantSources {
		if got := report.Sources[key]; got != want {
			t.Errorf("source[%s] = %q, want %q", key, got, want)
		}
	}
}

func TestMalformedLegacyFixtureFailsClosed(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile(filepath.Join("..", "..", "testdata", "parity", "legacy-db", "malformed-settings.json"))
	if err != nil {
		t.Skipf("legacy fixtures not delivered yet: %v", err)
	}
	d := newTestDirs(t)
	writeFile(t, filepath.Join(d.configDir, "settings.json"), string(data))
	if _, _, err := Load(d.options(nil)); err == nil {
		t.Fatal("malformed legacy settings.json: want startup error, got nil")
	}
}
