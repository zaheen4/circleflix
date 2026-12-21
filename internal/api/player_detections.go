package api

import (
	"net/http"
	"time"

	"github.com/zaheen4/circleflix/internal/playback"
)

// playerDetectionsHandler serves GET /api/settings/player/detections
// (runtime-only, like /api/user-prefs): a live probe of every tracked
// player mode (VLC, mpv, MPC) using the same seams as startup
// detection — PATH lookup on both OSes, Windows install-location
// probes on Windows, and the bundled mpv beside the executable.
// The saved player_path participates (a classified custom binary
// counts as found for its mode, source "player_path").
//
// Results are memoized for detectPlayerTTL keyed by player path, so
// opening Settings repeatedly does not re-probe the filesystem each
// time. ?fresh=1 (the settings Re-detect button) always re-probes
// and also refreshes the effective-detection cache, so the headline
// player cannot lag the refreshed list.
func (s *Server) playerDetectionsHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, notFoundBody{Detail: "Method not allowed"})
		return
	}
	playerPath := ""
	mode := "auto"
	if s.deps.Config != nil {
		playerPath = s.deps.Config.PlayerPath
		mode = s.deps.Config.PlayerMode
	}
	fresh := r.URL.Query().Get("fresh") == "1"

	s.detectMu.Lock()
	if !fresh && s.detectAllOK && s.detectAllKey == playerPath &&
		time.Since(s.detectAllAt) < detectPlayerTTL {
		cached := s.detectAllVal
		s.detectMu.Unlock()
		writeJSON(w, http.StatusOK, map[string]any{"candidates": cached})
		return
	}
	s.detectAllSeq++
	mySeq := s.detectAllSeq
	s.detectMu.Unlock()

	detect := s.deps.DetectAllPlayers
	if detect == nil {
		detect = func(p string) []playback.PlayerCandidate {
			return playback.DetectAll(p, playback.Probes{FrozenExeDir: executableDir()})
		}
	}
	candidates := detect(playerPath)

	s.detectMu.Lock()
	if mySeq >= s.detectAllStoredSeq {
		s.detectAllKey, s.detectAllVal, s.detectAllOK, s.detectAllAt =
			playerPath, candidates, true, time.Now()
		s.detectAllStoredSeq = mySeq
	}
	s.detectMu.Unlock()

	if fresh && s.deps.DetectPlayer != nil {
		s.detectPlayerFresh(mode, playerPath)
	}
	writeJSON(w, http.StatusOK, map[string]any{"candidates": candidates})
}
