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
