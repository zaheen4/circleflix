package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zaheen4/circleflix/internal/config"
)

type configureFixture struct {
	root      string
	home      string
	configDir string
	stateDir  string
}

func newConfigureFixture(t *testing.T) configureFixture {
	t.Helper()
	root := t.TempDir()
	return configureFixture{
		root:      root,
		home:      filepath.Join(root, "home"),
		configDir: filepath.Join(root, "config"),
		stateDir:  filepath.Join(root, "state"),
	}
}

// options resolves dirs via the same env-override semantics as production.
func (f configureFixture) options(env map[string]string) config.Options {
	values := map[string]string{
		"CIRCLEFLIX_CONFIG_DIR": f.configDir,
		"CIRCLEFLIX_STATE_DIR":  f.stateDir,
	}
	for k, v := range env {
		values[k] = v
	}
	return config.Options{
		LookupEnv: func(key string) (string, bool) {
			v, ok := values[key]
			return v, ok
		},
		HomeDir: f.home,
		ExeDir:  filepath.Join(f.root, "exe"),
		GOOS:    "linux",
	}
}

func runConfigureCaptured(t *testing.T, args []string, opts config.Options) (code int, stdout, stderr string) {
	t.Helper()
	var out, errBuf bytes.Buffer
	code = runConfigure(args, opts, &out, &errBuf)
	return code, out.String(), errBuf.String()
}

func TestConfigureUsageErrors(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name       string
		args       []string
		wantCode   int
		wantStderr string
	}{
		{name: "no flags", args: nil, wantCode: 2, wantStderr: "usage: circleflix configure"},
		{name: "unknown flag", args: []string{"--bogus"}, wantCode: 2, wantStderr: "flag provided but not defined: -bogus"},
		{name: "library missing value", args: []string{"--library"}, wantCode: 2, wantStderr: "flag needs an argument"},
		{name: "unexpected positional", args: []string{"extra"}, wantCode: 2, wantStderr: "unexpected argument"},
		{name: "mutually exclusive", args: []string{"--library", "/x", "--print-library"}, wantCode: 2, wantStderr: "mutually exclusive"},
		{name: "empty library", args: []string{"--library", "  "}, wantCode: 2, wantStderr: "non-empty path"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			fixture := newConfigureFixture(t)
			code, stdout, stderr := runConfigureCaptured(t, tt.args, fixture.options(nil))
			if code != tt.wantCode {
				t.Errorf("exit = %d, want %d (stderr %q)", code, tt.wantCode, stderr)
			}
			if !strings.Contains(stderr, tt.wantStderr) {
				t.Errorf("stderr = %q, want substring %q", stderr, tt.wantStderr)
			}
			if stdout != "" {
				t.Errorf("stdout = %q, want empty on usage errors", stdout)
			}
			// No config file may be written on usage errors.
			if _, err := os.Stat(filepath.Join(fixture.configDir, "config.json")); !os.IsNotExist(err) {
				t.Errorf("config.json written on usage error (stat err %v)", err)
			}
		})
	}
}

func TestConfigureLibraryFreshDirsRoundTrip(t *testing.T) {
	t.Parallel()
	fixture := newConfigureFixture(t)
	opts := fixture.options(nil)
	target := filepath.Join(fixture.root, "my-library")

	code, stdout, stderr := runConfigureCaptured(t, []string{"--library", target}, opts)
	if code != 0 {
		t.Fatalf("exit = %d, want 0 (stderr %q)", code, stderr)
	}
	if !strings.Contains(stdout, "library_path="+target) {
		t.Errorf("stdout = %q, want library_path line", stdout)
	}
	info, err := os.Stat(filepath.Join(fixture.configDir, "config.json"))
	if err != nil {
		t.Fatalf("config.json not written: %v", err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Errorf("config.json perm = %o, want 600", perm)
	}
	loaded, _, err := config.Load(opts)
	if err != nil {
		t.Fatalf("Load after configure: %v", err)
	}
	if loaded.LibraryPath != target {
		t.Errorf("round-tripped library = %q, want %q", loaded.LibraryPath, target)
	}
}

func TestConfigureLibraryExpandsTilde(t *testing.T) {
	t.Parallel()
	fixture := newConfigureFixture(t)
	opts := fixture.options(nil)
	code, _, stderr := runConfigureCaptured(t, []string{"--library", "~/Videos/Shows"}, opts)
	if code != 0 {
		t.Fatalf("exit = %d (stderr %q)", code, stderr)
	}
	loaded, _, err := config.Load(opts)
	if err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(fixture.home, "Videos", "Shows")
	if loaded.LibraryPath != want {
		t.Errorf("library = %q, want expanded %q", loaded.LibraryPath, want)
	}
}

func TestConfigureLegacyConversionAndOverride(t *testing.T) {
	t.Parallel()
	fixture := newConfigureFixture(t)
	legacyDir := filepath.Join("..", "..", "testdata", "parity", "legacy-db")
	settingsData, err := os.ReadFile(filepath.Join(legacyDir, "settings-legacy.json"))
	if err != nil {
		t.Skipf("legacy fixtures unavailable: %v", err)
	}
	dotenvData, err := os.ReadFile(filepath.Join(legacyDir, "dotEnv-legacy.txt"))
	if err != nil {
		t.Skipf("legacy fixtures unavailable: %v", err)
	}
	if err := os.MkdirAll(fixture.configDir, 0o755); err != nil {
		t.Fatal(err)
	}
	settingsPath := filepath.Join(fixture.configDir, "settings.json")
	dotenvPath := filepath.Join(fixture.configDir, ".env")
	if err := os.WriteFile(settingsPath, settingsData, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dotenvPath, dotenvData, 0o644); err != nil {
		t.Fatal(err)
	}

	opts := fixture.options(nil)
	override := filepath.Join(fixture.root, "override-library")
	code, _, stderr := runConfigureCaptured(t, []string{"--library", override}, opts)
	if code != 0 {
		t.Fatalf("exit = %d, want 0 (stderr %q)", code, stderr)
	}

	// Backups created; originals byte-preserved.
	for _, pair := range []struct{ original, backup string }{
		{settingsPath, settingsPath + ".bak-go-migration"},
		{dotenvPath, dotenvPath + ".bak-go-migration"},
	} {
		original, err := os.ReadFile(pair.original)
		if err != nil {
			t.Fatalf("original %s: %v", pair.original, err)
		}
		backup, err := os.ReadFile(pair.backup)
		if err != nil {
			t.Fatalf("backup %s: %v", pair.backup, err)
		}
		if !bytes.Equal(original, backup) {
			t.Errorf("%s differs from its backup after conversion", filepath.Base(pair.original))
		}
	}
	settingsAfter, _ := os.ReadFile(settingsPath)
	if !bytes.Equal(settingsAfter, settingsData) {
		t.Error("settings.json original was modified")
	}
	dotenvAfter, _ := os.ReadFile(dotenvPath)
	if !bytes.Equal(dotenvAfter, dotenvData) {
		t.Error(".env original was modified")
	}

	// The flag override wins in the saved config.
	loaded, _, err := config.Load(opts)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.LibraryPath != override {
		t.Errorf("saved library = %q, want override %q", loaded.LibraryPath, override)
	}

	// --print-library prints the override.
	code, stdout, stderr := runConfigureCaptured(t, []string{"--print-library"}, opts)
	if code != 0 {
		t.Fatalf("print exit = %d (stderr %q)", code, stderr)
	}
	if stdout != override+"\n" {
		t.Errorf("print stdout = %q, want %q", stdout, override+"\n")
	}
}

func TestConfigurePrintLibraryAfterConfigure(t *testing.T) {
	t.Parallel()
	fixture := newConfigureFixture(t)
	opts := fixture.options(nil)
	target := filepath.Join(fixture.root, "printed-library")
	if code, _, stderr := runConfigureCaptured(t, []string{"--library", target}, opts); code != 0 {
		t.Fatalf("configure exit = %d (stderr %q)", code, stderr)
	}
	code, stdout, stderr := runConfigureCaptured(t, []string{"--print-library"}, opts)
	if code != 0 {
		t.Fatalf("print exit = %d (stderr %q)", code, stderr)
	}
	if stdout != target+"\n" {
		t.Errorf("stdout = %q, want %q", stdout, target+"\n")
	}
}

func TestConfigureEnvOverridesFileAtLoad(t *testing.T) {
	// Env > file stays the documented precedence: the env value is what
	// --print-library reports, while config.json keeps the saved path.
	t.Parallel()
	fixture := newConfigureFixture(t)
	saved := filepath.Join(fixture.root, "saved-library")
	if code, _, stderr := runConfigureCaptured(t, []string{"--library", saved}, fixture.options(nil)); code != 0 {
		t.Fatalf("configure exit = %d (stderr %q)", code, stderr)
	}
	envLibrary := filepath.Join(fixture.root, "env-library")
	opts := fixture.options(map[string]string{"CIRCLEFLIX_LIBRARY": envLibrary})
	code, stdout, stderr := runConfigureCaptured(t, []string{"--print-library"}, opts)
	if code != 0 {
		t.Fatalf("print exit = %d (stderr %q)", code, stderr)
	}
	if stdout != envLibrary+"\n" {
		t.Errorf("print with env = %q, want env value %q", stdout, envLibrary+"\n")
	}
	data, err := os.ReadFile(filepath.Join(fixture.configDir, "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), saved) {
		t.Errorf("config.json lost the saved path %q: %s", saved, data)
	}
}

func TestConfigureSaveFailureNoPartialWrite(t *testing.T) {
	t.Parallel()
	fixture := newConfigureFixture(t)
	opts := fixture.options(nil)
	first := filepath.Join(fixture.root, "first-library")
	if code, _, stderr := runConfigureCaptured(t, []string{"--library", first}, opts); code != 0 {
		t.Fatalf("initial configure exit = %d (stderr %q)", code, stderr)
	}
	before, err := os.ReadFile(filepath.Join(fixture.configDir, "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	// Make the config dir unwritable so the atomic temp-file creation fails.
	if err := os.Chmod(fixture.configDir, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(fixture.configDir, 0o755) })
	code, _, _ := runConfigureCaptured(t, []string{"--library", filepath.Join(fixture.root, "second-library")}, opts)
	if os.Geteuid() == 0 {
		t.Log("running as root: permission failure not enforced")
		return
	}
	if code != 1 {
		t.Fatalf("configure on unwritable dir exit = %d, want 1", code)
	}
	after, err := os.ReadFile(filepath.Join(fixture.configDir, "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, after) {
		t.Error("failed Save left a partial/modified config.json")
	}
}

// TestAppVersion pins build-time version normalization: release tags
// arrive as vX.Y.Z (ldflags), the API reports bare X.Y.Z, and the
// unstamped default keeps the Python package version.
func TestAppVersion(t *testing.T) {
	orig := version
	defer func() { version = orig }()
	tests := []struct {
		stamped string
		want    string
	}{
		{stamped: "0.2.0", want: "0.2.0"},
		{stamped: "v0.3.0", want: "0.3.0"},
		{stamped: "v1.2.3", want: "1.2.3"},
		{stamped: "0.2.0-29-ga193867", want: "0.2.0-29-ga193867"},
	}
	for _, tc := range tests {
		version = tc.stamped
		if got := appVersion(); got != tc.want {
			t.Errorf("appVersion() with version=%q = %q, want %q", tc.stamped, got, tc.want)
		}
	}
}
