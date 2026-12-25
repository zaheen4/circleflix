package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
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
	if runtime.GOOS != "windows" {
		if perm := info.Mode().Perm(); perm != 0o600 {
			t.Errorf("config.json perm = %o, want 600", perm)
		}
	}
	loaded, err := config.Load(opts)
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
	loaded, err := config.Load(opts)
	if err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(fixture.home, "Videos", "Shows")
	if loaded.LibraryPath != want {
		t.Errorf("library = %q, want expanded %q", loaded.LibraryPath, want)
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
	var savedCfg struct {
		LibraryPath string `json:"library_path"`
	}
	if err := json.Unmarshal(data, &savedCfg); err != nil {
		t.Fatalf("config.json unmarshal: %v", err)
	}
	if savedCfg.LibraryPath != saved {
		t.Errorf("config.json library_path = %q, want saved %q (raw: %s)", savedCfg.LibraryPath, saved, data)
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
	// Point the config dir under a regular file so creating it fails
	// on every OS and privilege level (chmod tricks do not survive
	// Windows or root).
	blocker := filepath.Join(fixture.root, "blocker")
	if err := os.WriteFile(blocker, []byte("not a directory"), 0o644); err != nil {
		t.Fatal(err)
	}
	badOpts := config.Options{
		LookupEnv: func(key string) (string, bool) {
			switch key {
			case "CIRCLEFLIX_CONFIG_DIR":
				return filepath.Join(blocker, "config"), true
			case "CIRCLEFLIX_STATE_DIR":
				return fixture.stateDir, true
			}
			return "", false
		},
		HomeDir: fixture.home,
		ExeDir:  filepath.Join(fixture.root, "exe"),
		GOOS:    "linux",
	}
	code, _, _ := runConfigureCaptured(t, []string{"--library", filepath.Join(fixture.root, "second-library")}, badOpts)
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

func TestConfigureOnboardedSeeding(t *testing.T) {
	t.Parallel()
	fixture := newConfigureFixture(t)
	opts := fixture.options(nil)

	// Fresh installs start not onboarded.
	code, stdout, stderr := runConfigureCaptured(t, []string{"--print-onboarded"}, opts)
	if code != 0 || stdout != "false\n" {
		t.Fatalf("fresh print-onboarded = %d %q (stderr %q), want 0 \"false\\n\"", code, stdout, stderr)
	}
	// Upgrade seeding marks complete without touching the library.
	code, stdout, stderr = runConfigureCaptured(t, []string{"--onboarded"}, opts)
	if code != 0 || stdout != "onboarded=true\n" {
		t.Fatalf("seed onboarded = %d %q (stderr %q)", code, stdout, stderr)
	}
	loaded, err := config.Load(opts)
	if err != nil {
		t.Fatal(err)
	}
	if !loaded.Onboarded {
		t.Error("loaded onboarded = false after seeding")
	}
	// Explicit false reopens setup (Settings → Run setup again path).
	code, stdout, stderr = runConfigureCaptured(t, []string{"--onboarded=false"}, opts)
	if code != 0 || stdout != "onboarded=false\n" {
		t.Fatalf("clear onboarded = %d %q (stderr %q)", code, stdout, stderr)
	}
	// Print flags refuse to combine with seeding flags.
	code, _, stderr = runConfigureCaptured(t, []string{"--onboarded", "--print-onboarded"}, opts)
	if code != 2 || !strings.Contains(stderr, "mutually exclusive") {
		t.Fatalf("combined print+seed = %d (stderr %q), want 2", code, stderr)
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
