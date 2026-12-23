package api

import (
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/zaheen4/circleflix/internal/config"
	"github.com/zaheen4/circleflix/internal/playback"
)

func settingsTestServer(t *testing.T) (*Server, http.Handler, *config.Config, string) {
	t.Helper()
	root := t.TempDir()
	cfg := &config.Config{
		ConfigDir:          filepath.Join(root, "config"),
		StateDir:           filepath.Join(root, "state"),
		LibraryPath:        filepath.Join(root, "library"),
		Port:               18765,
		PlayerMode:         "auto",
		TMDBAPIKey:         "existing-secret-token-value-1234567890",
		UpdateCheckEnabled: true,
	}
	if err := os.MkdirAll(cfg.LibraryPath, 0o755); err != nil {
		t.Fatal(err)
	}
	srv := NewServer(Deps{
		Port: 18765, Config: cfg,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	return srv, srv.Handler(fstest.MapFS{"index.html": {Data: []byte("x")}}), cfg, root
}

func doJSON(handler http.Handler, method, path, body string) *httptest.ResponseRecorder {
	var reader io.Reader
	if body != "" {
		reader = strings.NewReader(body)
	}
	req := loopbackRequest(method, path, reader)
	req.Host = "127.0.0.1:18765"
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func TestSettingsGetRedactsTMDBKey(t *testing.T) {
	t.Parallel()
	_, handler, _, _ := settingsTestServer(t)
	rec := doJSON(handler, http.MethodGet, "/api/settings", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET settings = %d (%s)", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "existing-secret-token-value") {
		t.Fatal("GET /api/settings echoed the TMDB API key")
	}
	if !strings.Contains(rec.Body.String(), `"tmdb_configured":true`) {
		t.Errorf("body = %s, want tmdb_configured true", rec.Body.String())
	}
	var out SettingsOut
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if !out.TMDBConfigured || out.PlayerPath != nil {
		t.Errorf("out = %+v", out)
	}
}

func TestSettingsPatchPlayerValidation(t *testing.T) {
	t.Parallel()
	_, handler, cfg, _ := settingsTestServer(t)

	rec := doJSON(handler, http.MethodPatch, "/api/settings/player", `{"mode":"bogus"}`)
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("bogus mode = %d (%s)", rec.Code, rec.Body.String())
	}
	want := `Invalid player mode 'bogus': expected one of ['auto', 'mpc', 'mpv', 'none', 'vlc']`
	if !strings.Contains(rec.Body.String(), want) {
		t.Errorf("body = %s, want detail %q", rec.Body.String(), want)
	}

	rec = doJSON(handler, http.MethodPatch, "/api/settings/player", `{}`)
	if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "Nothing to update") {
		t.Errorf("empty patch = %d (%s)", rec.Code, rec.Body.String())
	}

	rec = doJSON(handler, http.MethodPatch, "/api/settings/player", `{"mode":"VLC"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("valid patch = %d (%s)", rec.Code, rec.Body.String())
	}
	if cfg.PlayerMode != "auto" {
		t.Errorf("live cfg mutated to %q; Python restart semantics keep stale singleton", cfg.PlayerMode)
	}
	// Persisted file carries the new mode.
	data, err := os.ReadFile(filepath.Join(cfg.ConfigDir, "config.json"))
	if err != nil {
		t.Fatalf("read persisted config: %v", err)
	}
	if !strings.Contains(string(data), `"player_mode": "vlc"`) {
		t.Errorf("persisted config = %s, want vlc", data)
	}
}

// TestSettingsPatchesDoNotClobberEachOther pins the lost-update fix:
// restart-required saves go to disk without mutating the live singleton,
// so a later panel's Save (which rewrites the whole file) must start
// from the on-disk values, not the stale live ones.
func TestSettingsPatchesDoNotClobberEachOther(t *testing.T) {
	t.Parallel()
	_, handler, cfg, _ := settingsTestServer(t)

	rec := doJSON(handler, http.MethodPatch, "/api/settings/player", `{"mode":"mpv"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("patch player = %d (%s)", rec.Code, rec.Body.String())
	}
	token := "eyJ" + strings.Repeat("b", 60)
	rec = doJSON(handler, http.MethodPatch, "/api/settings/tmdb", `{"api_key":"`+token+`"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("patch tmdb = %d (%s)", rec.Code, rec.Body.String())
	}
	rec = doJSON(handler, http.MethodPatch, "/api/settings/tmdb", `{"api_key":""}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("clear tmdb = %d (%s)", rec.Code, rec.Body.String())
	}

	data, err := os.ReadFile(filepath.Join(cfg.ConfigDir, "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), `"player_mode": "mpv"`) {
		t.Errorf("persisted config lost the player change: %s", data)
	}
	if strings.Contains(string(data), token) {
		t.Errorf("persisted config still holds the cleared token: %s", data)
	}
	// Live singleton stays stale by design (restart semantics).
	if cfg.PlayerMode != "auto" {
		t.Errorf("live cfg mutated to %q, want stale auto", cfg.PlayerMode)
	}
}

func TestSettingsPatchTMDBValidation(t *testing.T) {
	t.Parallel()
	_, handler, cfg, _ := settingsTestServer(t)
	rec := doJSON(handler, http.MethodPatch, "/api/settings/tmdb", `{"api_key":"short"}`)
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("short key = %d (%s)", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "TMDB API key looks incomplete") {
		t.Errorf("body = %s", rec.Body.String())
	}
	// A v3-shaped key (32 hex chars, no eyJ prefix) gets the specific
	// Read Access Token guidance instead of a silent save.
	rec = doJSON(handler, http.MethodPatch, "/api/settings/tmdb",
		`{"api_key":"`+strings.Repeat("a", 40)+`"}`)
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("v3-shaped key = %d (%s), want 422", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "Read Access Token") {
		t.Errorf("body = %s, want Read Access Token guidance", rec.Body.String())
	}
	rec = doJSON(handler, http.MethodPatch, "/api/settings/tmdb", `{"api_key":"`+"eyJ"+strings.Repeat("a", 40)+`"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("valid key = %d (%s)", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "eyJ"+strings.Repeat("a", 40)) {
		t.Fatal("PATCH tmdb echoed the API key in response")
	}
	if !strings.Contains(rec.Body.String(), `"configured":true`) {
		t.Errorf("body = %s, want configured true", rec.Body.String())
	}
	data, err := os.ReadFile(filepath.Join(cfg.ConfigDir, "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "eyJ"+strings.Repeat("a", 40)) {
		t.Errorf("persisted config does not contain the new key")
	}
}

func TestSettingsPatchLibraryContainment(t *testing.T) {
	t.Parallel()
	_, handler, cfg, root := settingsTestServer(t)
	inside := filepath.Join(cfg.StateDir, "library")
	rec := doJSON(handler, http.MethodPatch, "/api/settings/library",
		fmt.Sprintf(`{"path":%q}`, inside))
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("library inside state = %d (%s)", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "cannot be inside the config/state directory") {
		t.Errorf("body = %s", rec.Body.String())
	}
	good := filepath.Join(root, "new-library")
	rec = doJSON(handler, http.MethodPatch, "/api/settings/library", fmt.Sprintf(`{"path":%q}`, good))
	if rec.Code != http.StatusOK {
		t.Fatalf("valid library = %d (%s)", rec.Code, rec.Body.String())
	}
	if cfg.LibraryPath == good {
		t.Error("live cfg mutated; Python restart semantics keep stale singleton")
	}
}

func TestSettingsPatchUpdateCheckAppliesLive(t *testing.T) {
	t.Parallel()
	_, handler, cfg, _ := settingsTestServer(t)
	rec := doJSON(handler, http.MethodPatch, "/api/settings/update-check", `{"enabled":false}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("patch = %d (%s)", rec.Code, rec.Body.String())
	}
	if cfg.UpdateCheckEnabled {
		t.Error("update_check_enabled not applied to live singleton (Python applies immediately)")
	}
	if !strings.Contains(rec.Body.String(), `"restart_required":false`) {
		t.Errorf("body = %s", rec.Body.String())
	}
	data, err := os.ReadFile(filepath.Join(cfg.ConfigDir, "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), `"update_check_enabled": true`) {
		t.Errorf("persisted config still true: %s", data)
	}
}

// TestDetectPlayerCached: settings snapshots memoize player
// detection per (mode, path) — repeat GETs must not re-probe.
func TestDetectPlayerCached(t *testing.T) {
	t.Parallel()
	srv, handler, cfg, _ := settingsTestServer(t)
	calls := 0
	srv.deps.DetectPlayer = func(mode, playerPath string) playback.Detected {
		calls++
		return playback.Detected{Binary: playbackStrp("/usr/bin/vlc"), Source: playbackStrp("path")}
	}
	for i := 0; i < 3; i++ {
		rec := doJSON(handler, http.MethodGet, "/api/settings", "")
		if rec.Code != http.StatusOK {
			t.Fatalf("GET settings %d = %d (%s)", i, rec.Code, rec.Body.String())
		}
	}
	if calls != 1 {
		t.Errorf("DetectPlayer calls after 3 GETs = %d, want 1 (cached)", calls)
	}
	// A changed mode re-detects.
	cfg.PlayerMode = "vlc"
	rec := doJSON(handler, http.MethodGet, "/api/settings", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET settings after mode change = %d", rec.Code)
	}
	if calls != 2 {
		t.Errorf("DetectPlayer calls after mode change = %d, want 2", calls)
	}
}
