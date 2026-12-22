package api

import (
	"net/http"

	"github.com/zaheen4/circleflix/internal/config"
)

// markRestartRequired records that a settings PATCH changed values the
// running process only picks up after a restart (player, library
// path, TMDB key). Cleared implicitly by the restart itself.
func (s *Server) markRestartRequired() {
	s.restartRequired.Store(true)
}

// systemStatusHandler serves GET /api/system/status (runtime-only):
// whether saved settings are waiting on a restart, and whether this
// process can restart itself (Deps.Restart wired).
func (s *Server) systemStatusHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, notFoundBody{Detail: "Method not allowed"})
		return
	}
	status := map[string]any{
		"restart_required":  s.restartRequired.Load(),
		"restart_available": s.deps.Restart != nil,
		"db_read_only":      s.deps.ReadOnlyDB,
		"db_schema_version": s.deps.DBSchemaVersion,
		"db_latest_known":   s.deps.DBLatestKnown,
	}
	if s.deps.Config != nil {
		if legacy := config.LegacyConfigFiles(s.deps.Config.ConfigDir); len(legacy) > 0 {
			status["legacy_config_ignored"] = legacy
		}
	}
	writeJSON(w, http.StatusOK, status)
}

// systemRestartHandler serves POST /api/system/restart: relaunches the
// process through the shell lifecycle (same path as the tray Restart
// item), so settings saved for the next start apply immediately.
func (s *Server) systemRestartHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, notFoundBody{Detail: "Method not allowed"})
		return
	}
	if s.deps.Restart == nil {
		writeJSON(w, http.StatusServiceUnavailable, notFoundBody{Detail: "Restart is not available in this mode"})
		return
	}
	restart := s.deps.Restart
	writeJSON(w, http.StatusAccepted, map[string]any{"state": "restarting"})
	go restart()
}
