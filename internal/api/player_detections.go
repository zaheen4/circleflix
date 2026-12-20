package api

import (
	"net/http"

	"github.com/zaheen4/circleflix/internal/playback"
)

// playerDetectionsHandler serves GET /api/settings/player/detections
// (runtime-only, like /api/user-prefs): a live probe of every tracked
// player mode (VLC, mpv, MPC) using the same seams as startup
// detection — PATH lookup on both OSes, Windows install-location
// probes on Windows, and the bundled mpv beside the executable.
// The saved player_path participates (a classified custom binary
// counts as found for its mode, source "player_path").
func (s *Server) playerDetectionsHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, notFoundBody{Detail: "Method not allowed"})
		return
	}
	playerPath := ""
	if s.deps.Config != nil {
		playerPath = s.deps.Config.PlayerPath
	}
	detect := s.deps.DetectAllPlayers
	if detect == nil {
		detect = func(p string) []playback.PlayerCandidate {
			return playback.DetectAll(p, playback.Probes{FrozenExeDir: executableDir()})
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"candidates": detect(playerPath)})
}
