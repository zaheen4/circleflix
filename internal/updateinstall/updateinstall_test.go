package updateinstall

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func updateTestServer(t *testing.T, asset []byte, sumsBody string) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/zaheen4/circleflix/releases/latest", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/zaheen4/circleflix/releases/tag/v0.7.0", http.StatusFound)
	})
	mux.HandleFunc("/zaheen4/circleflix/releases/download/v0.7.0/CircleFlix-linux-amd64", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(asset)
	})
	mux.HandleFunc("/zaheen4/circleflix/releases/download/v0.7.0/SHA256SUMS.txt", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(sumsBody))
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func sumsFor(asset []byte) string {
	sum := sha256.Sum256(asset)
	return hex.EncodeToString(sum[:]) + "  CircleFlix-linux-amd64\n"
}

func testOptions(t *testing.T, srv *httptest.Server) (Options, string) {
	t.Helper()
	dir := t.TempDir()
	exe := filepath.Join(dir, "circleflix")
	if err := os.WriteFile(exe, []byte("old-binary"), 0o755); err != nil {
		t.Fatal(err)
	}
	restarted := filepath.Join(dir, "restarted.txt")
	return Options{
		CurrentVersion: "0.6.1",
		BaseURL:        srv.URL,
		ExePath:        exe,
		GOOS:           "linux",
		RestartCmd:     []string{"touch", restarted},
	}, restarted
}

func TestResolveLatestViaRedirect(t *testing.T) {
	t.Parallel()
	srv := updateTestServer(t, []byte("new"), sumsFor([]byte("new")))
	o, _ := testOptions(t, srv)
	got, err := ResolveLatest(context.Background(), o)
	if err != nil {
		t.Fatal(err)
	}
	if got != "0.7.0" {
		t.Errorf("latest = %q, want 0.7.0", got)
	}
}

func TestInstallVerifiesSwapsAndBacksUp(t *testing.T) {
	t.Parallel()
	asset := []byte("new-binary-bytes")
	srv := updateTestServer(t, asset, sumsFor(asset))
	o, restarted := testOptions(t, srv)

	res, err := Install(context.Background(), o, "v0.7.0")
	if err != nil {
		t.Fatal(err)
	}
	if res.From != "0.6.1" || res.To != "0.7.0" {
		t.Errorf("result = %+v", res)
	}
	got, err := os.ReadFile(o.ExePath)
	if err != nil || string(got) != string(asset) {
		t.Errorf("installed exe = %q (err %v)", got, err)
	}
	backup, err := os.ReadFile(res.BackupPath)
	if err != nil || string(backup) != "old-binary" {
		t.Errorf("backup = %q (err %v)", backup, err)
	}
	if !strings.HasSuffix(res.BackupPath, "circleflix.bak-0.7.0") {
		t.Errorf("backup path = %q", res.BackupPath)
	}
	// Restart is detached; poll briefly for the marker.
	for i := 0; i < 50; i++ {
		if _, err := os.Stat(restarted); err == nil {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Error("restart command never ran")
}

func TestInstallChecksumMismatchLeavesOldBinary(t *testing.T) {
	t.Parallel()
	srv := updateTestServer(t, []byte("tampered"), sumsFor([]byte("original")))
	o, _ := testOptions(t, srv)
	_, err := Install(context.Background(), o, "0.7.0")
	if err == nil || !strings.Contains(err.Error(), "checksum mismatch") {
		t.Fatalf("err = %v, want checksum mismatch", err)
	}
	got, rerr := os.ReadFile(o.ExePath)
	if rerr != nil || string(got) != "old-binary" {
		t.Errorf("exe after mismatch = %q (err %v)", got, rerr)
	}
	if matches, _ := filepath.Glob(filepath.Join(filepath.Dir(o.ExePath), "circleflix.bak-*")); len(matches) != 0 {
		t.Errorf("backup created on mismatch: %v", matches)
	}
}

func TestInstallMissingChecksumEntryRefuses(t *testing.T) {
	t.Parallel()
	srv := updateTestServer(t, []byte("new"), fmt.Sprintf("%s  OtherAsset\n", strings.Repeat("a", 64)))
	o, _ := testOptions(t, srv)
	_, err := Install(context.Background(), o, "0.7.0")
	if err == nil || !strings.Contains(err.Error(), "no entry") {
		t.Fatalf("err = %v, want missing checksum entry refusal", err)
	}
}

func TestAssetNameFor(t *testing.T) {
	t.Parallel()
	cases := []struct {
		goos, version, want string
	}{
		{"linux", "0.6.5", "CircleFlix-linux-amd64"},
		{"windows", "0.6.5", "CircleFlix-Setup-0.6.5.exe"},
		{"darwin", "0.6.5", "CircleFlix-linux-amd64"},
	}
	for _, tc := range cases {
		if got := AssetNameFor(tc.goos, tc.version); got != tc.want {
			t.Errorf("AssetNameFor(%q, %q) = %q, want %q", tc.goos, tc.version, got, tc.want)
		}
	}
}

func updateTestServerWindows(t *testing.T, asset []byte) *httptest.Server {
	t.Helper()
	sum := sha256.Sum256(asset)
	sumsBody := hex.EncodeToString(sum[:]) + "  CircleFlix-Setup-0.7.0.exe\n"
	mux := http.NewServeMux()
	mux.HandleFunc("/zaheen4/circleflix/releases/download/v0.7.0/CircleFlix-Setup-0.7.0.exe", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(asset)
	})
	mux.HandleFunc("/zaheen4/circleflix/releases/download/v0.7.0/SHA256SUMS.txt", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(sumsBody))
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func TestInstallWindowsLaunchesSetup(t *testing.T) {
	t.Parallel()
	asset := []byte("fake-setup-bytes")
	srv := updateTestServerWindows(t, asset)
	dir := t.TempDir()
	exe := filepath.Join(dir, "CircleFlix.exe")
	if err := os.WriteFile(exe, []byte("old"), 0o755); err != nil {
		t.Fatal(err)
	}
	var launchedPath string
	var launchedBytes []byte
	var lastDownloaded int64 = -1
	o := Options{
		CurrentVersion: "0.6.1",
		BaseURL:        srv.URL,
		ExePath:        exe,
		GOOS:           "windows",
		SetupInstallLocation: func() (string, bool) {
			return dir, true
		},
		LaunchSetup: func(path string) error {
			launchedPath = path
			b, err := os.ReadFile(path)
			launchedBytes = b
			return err
		},
		OnProgress: func(downloaded, total int64) {
			lastDownloaded = downloaded
		},
	}
	res, err := Install(context.Background(), o, "0.7.0")
	if err != nil {
		t.Fatal(err)
	}
	if res.Asset != "CircleFlix-Setup-0.7.0.exe" || res.BackupPath != "" {
		t.Errorf("result = %+v, want setup asset and no backup", res)
	}
	if launchedPath == "" {
		t.Fatal("installer was not launched")
	}
	if string(launchedBytes) != string(asset) {
		t.Errorf("launched installer bytes = %q, want %q", launchedBytes, asset)
	}
	if lastDownloaded != int64(len(asset)) {
		t.Errorf("final progress downloaded = %d, want %d", lastDownloaded, len(asset))
	}
	// The running executable is untouched: the installer owns the swap.
	got, err := os.ReadFile(exe)
	if err != nil || string(got) != "old" {
		t.Errorf("exe after launch = %q (err %v)", got, err)
	}
}

func TestSupportedWindowsGuards(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	exe := filepath.Join(dir, "CircleFlix.exe")
	if err := os.WriteFile(exe, []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	matching := func() (string, bool) { return dir, true }
	other := func() (string, bool) { return filepath.Join(dir, "elsewhere"), true }

	if err := Supported(Options{GOOS: "windows", CurrentVersion: "0.6.1", ExePath: exe, SetupInstallLocation: matching}); err != nil {
		t.Errorf("Supported(setup install) = %v, want nil", err)
	}
	if err := Supported(Options{GOOS: "windows", CurrentVersion: "0.6.1", ExePath: exe, SetupInstallLocation: other}); err == nil || !strings.Contains(err.Error(), "Setup install") {
		t.Errorf("Supported(not setup) = %v, want Setup-install refusal", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "portable.txt"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := Supported(Options{GOOS: "windows", CurrentVersion: "0.6.1", ExePath: exe, SetupInstallLocation: matching}); err == nil || !strings.Contains(err.Error(), "portable") {
		t.Errorf("Supported(portable) = %v, want portable refusal", err)
	}
}

func TestSupportedGuards(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		opts Options
	}{
		{name: "windows", opts: Options{GOOS: "windows", CurrentVersion: "0.6.1", ExePath: "/tmp/circleflix"}},
		{name: "dev", opts: Options{GOOS: "linux", CurrentVersion: "dev", ExePath: "/tmp/circleflix"}},
	}
	for _, tc := range cases {
		if err := Supported(tc.opts); err == nil {
			t.Errorf("%s: Supported = nil, want error", tc.name)
		}
	}
}
