package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestDueForUpdateCheck(t *testing.T) {
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	stored := func(age time.Duration) string {
		return now.Add(-age).UTC().Format("2006-01-02T15:04:05.999999+00:00")
	}
	tests := []struct {
		name string
		last string
		want bool
	}{
		{"never checked", "", true},
		{"unparseable", "not-a-time", true},
		{"6 days ago", stored(6 * 24 * time.Hour), false},
		{"just under 7 days", stored(7*24*time.Hour - time.Minute), false},
		{"exactly 7 days", stored(7 * 24 * time.Hour), true},
		{"8 days ago", stored(8 * 24 * time.Hour), true},
		{"future timestamp", stored(-time.Hour), false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := dueForUpdateCheck(tt.last, now); got != tt.want {
				t.Errorf("dueForUpdateCheck(%q) = %v, want %v", tt.last, got, tt.want)
			}
		})
	}
}

func TestAutoUpdateCheckGating(t *testing.T) {
	// Not parallel: overrides the package-level github bases.
	origAPI, origWeb := githubAPIBase, githubWebBase
	defer func() { githubAPIBase, githubWebBase = origAPI, origWeb }()
	var calls atomic.Int32
	var upstream *httptest.Server
	upstream = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if !strings.HasPrefix(r.URL.Path, "/repos/") {
			// Web redirect probe: /<slug>/releases/latest -> tag page.
			w.Header().Set("Location", upstream.URL+"/releases/tag/v9.9.9")
			w.WriteHeader(http.StatusFound)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"tag_name": "v9.9.9", "html_url": "https://example.invalid/release"})
	}))
	defer upstream.Close()
	githubAPIBase = upstream.URL
	githubWebBase = upstream.URL

	seedState := func(t *testing.T, srv *Server, age time.Duration) {
		t.Helper()
		path := srv.deps.Config.UpdateCheckPath()
		if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
			t.Fatal(err)
		}
		data, err := json.Marshal(map[string]any{
			"last_checked_at": time.Now().Add(-age).UTC().Format("2006-01-02T15:04:05.999999+00:00"),
			"latest_version":  "9.9.9",
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
	}

	t.Run("disabled never fetches", func(t *testing.T) {
		srv, _, cfg, _ := settingsTestServer(t)
		cfg.UpdateCheckEnabled = false
		calls.Store(0)
		srv.AutoUpdateCheck(context.Background())
		if got := calls.Load(); got != 0 {
			t.Errorf("fetches = %d, want 0 when disabled", got)
		}
		if _, err := os.Stat(cfg.UpdateCheckPath()); !os.IsNotExist(err) {
			t.Errorf("state file exists (%v), want none written when disabled", err)
		}
	})

	t.Run("enabled with no prior state fetches once and persists", func(t *testing.T) {
		srv, _, cfg, _ := settingsTestServer(t)
		srv.deps.AppVersion = "0.2.0" // released build: dev sentinel would skip the fetch
		calls.Store(0)
		srv.AutoUpdateCheck(context.Background())
		if got := calls.Load(); got != 1 {
			t.Fatalf("fetches = %d, want 1 on first run", got)
		}
		data, err := os.ReadFile(cfg.UpdateCheckPath())
		if err != nil {
			t.Fatalf("state file not written: %v", err)
		}
		if !strings.Contains(string(data), "9.9.9") {
			t.Errorf("state = %s, want latest persisted", data)
		}
	})

	t.Run("enabled within a week does not fetch", func(t *testing.T) {
		srv, _, _, _ := settingsTestServer(t)
		srv.deps.AppVersion = "0.2.0"
		seedState(t, srv, 24*time.Hour)
		calls.Store(0)
		srv.AutoUpdateCheck(context.Background())
		if got := calls.Load(); got != 0 {
			t.Errorf("fetches = %d, want 0 within the weekly gate", got)
		}
	})

	t.Run("enabled after a week fetches again", func(t *testing.T) {
		srv, _, _, _ := settingsTestServer(t)
		srv.deps.AppVersion = "0.2.0"
		seedState(t, srv, 8*24*time.Hour)
		calls.Store(0)
		srv.AutoUpdateCheck(context.Background())
		if got := calls.Load(); got != 1 {
			t.Errorf("fetches = %d, want 1 after the weekly gate expires", got)
		}
	})
}
