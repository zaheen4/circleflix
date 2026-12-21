package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/zaheen4/circleflix/internal/config"
	"github.com/zaheen4/circleflix/internal/playback"
)

func strp(s string) *string { return &s }

func TestPlayerDetectionsHandler(t *testing.T) {
	t.Parallel()
	var gotPath string
	s := &Server{deps: Deps{
		Config: &config.Config{StateDir: t.TempDir(), PlayerPath: "/opt/vlc"},
		DetectAllPlayers: func(playerPath string) []playback.PlayerCandidate {
			gotPath = playerPath
			return []playback.PlayerCandidate{
				{Mode: "vlc", Found: true, Binary: strp("/opt/vlc"), Source: strp("player_path")},
				{Mode: "mpv"},
				{Mode: "mpc"},
			}
		},
	}}

	rec := httptest.NewRecorder()
	s.playerDetectionsHandler(rec, httptest.NewRequest(http.MethodGet, "/api/settings/player/detections", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET = %d %s", rec.Code, rec.Body.String())
	}
	if gotPath != "/opt/vlc" {
		t.Errorf("seam received playerPath %q, want saved /opt/vlc", gotPath)
	}
	body := rec.Body.String()
	for _, want := range []string{`"mode":"vlc"`, `"found":true`, `"binary":"/opt/vlc"`, `"source":"player_path"`, `"mode":"mpv"`, `"found":false`} {
		if !strings.Contains(body, want) {
			t.Errorf("response missing %s: %s", want, body)
		}
	}

	rec = httptest.NewRecorder()
	s.playerDetectionsHandler(rec, httptest.NewRequest(http.MethodPost, "/api/settings/player/detections", nil))
	if rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("POST = %d, want 405", rec.Code)
	}
}

func TestPlayerDetectionsHandlerCachesUntilFresh(t *testing.T) {
	t.Parallel()
	calls := 0
	s := &Server{deps: Deps{
		Config: &config.Config{StateDir: t.TempDir(), PlayerPath: "/opt/vlc", PlayerMode: "auto"},
		DetectAllPlayers: func(playerPath string) []playback.PlayerCandidate {
			calls++
			return []playback.PlayerCandidate{{Mode: "vlc"}}
		},
		DetectPlayer: func(mode, playerPath string) playback.Detected {
			return playback.Detected{Mode: strp("vlc")}
		},
	}}

	get := func(url string) {
		t.Helper()
		rec := httptest.NewRecorder()
		s.playerDetectionsHandler(rec, httptest.NewRequest(http.MethodGet, url, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s = %d %s", url, rec.Code, rec.Body.String())
		}
	}
	get("/api/settings/player/detections")
	get("/api/settings/player/detections")
	if calls != 1 {
		t.Errorf("two plain GETs probed %d times, want 1 (60s cache)", calls)
	}
	get("/api/settings/player/detections?fresh=1")
	if calls != 2 {
		t.Errorf("fresh GET probed %d times total, want 2", calls)
	}
	get("/api/settings/player/detections")
	if calls != 2 {
		t.Errorf("plain GET after fresh probed %d times total, want 2 (fresh repopulates cache)", calls)
	}
}
