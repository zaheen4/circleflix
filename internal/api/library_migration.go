package api

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"

	"github.com/zaheen4/circleflix/internal/downloads"
)

// libraryMigrationMaxBody bounds the plan payload (two paths).
const libraryMigrationMaxBody = 8 << 10

// libraryMigrationHandler serves the library-move endpoints
// (runtime-only routes, like /api/user-prefs):
//
//	POST /api/library/migration          plan a move (from_path -> to_path)
//	GET  /api/library/migration          current move status
//	POST /api/library/migration/cancel   cancel a running move / drop the plan
//
// The plan is persisted next to the other state files so the move runs
// after the restart that applies the new library path.
func (s *Server) libraryMigrationHandler(w http.ResponseWriter, r *http.Request) {
	if s.deps.Config == nil || s.deps.Worker == nil {
		notFoundStdlib(w, r)
		return
	}
	switch r.Method {
	case http.MethodGet:
		writeJSON(w, http.StatusOK, normalizeMigrationStatus(s.deps.Worker.MigrationStatus()))
	case http.MethodPost:
		body, err := io.ReadAll(io.LimitReader(r.Body, libraryMigrationMaxBody+1))
		if err != nil || len(body) > libraryMigrationMaxBody {
			writeJSON(w, http.StatusUnprocessableEntity, notFoundBody{Detail: "Migration plan payload too large"})
			return
		}
		var in struct {
			FromPath string `json:"from_path"`
			ToPath   string `json:"to_path"`
		}
		if err := json.Unmarshal(body, &in); err != nil {
			writeJSON(w, http.StatusUnprocessableEntity, notFoundBody{Detail: "from_path and to_path are required"})
			return
		}
		from := strings.TrimSpace(in.FromPath)
		to := strings.TrimSpace(in.ToPath)
		if from == "" || to == "" || from == to {
			writeJSON(w, http.StatusUnprocessableEntity, notFoundBody{Detail: "from_path and to_path must differ"})
			return
		}
		plan := downloads.LibraryMigration{FromPath: from, ToPath: to}
		if err := downloads.WritePendingMigration(s.deps.Config.LibraryMigrationPath(), plan); err != nil {
			writeJSON(w, http.StatusInternalServerError, notFoundBody{Detail: "Internal Server Error"})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"state": "pending", "from_path": from, "to_path": to,
		})
	default:
		writeJSON(w, http.StatusMethodNotAllowed, notFoundBody{Detail: "Method not allowed"})
	}
}

func (s *Server) libraryMigrationCancelHandler(w http.ResponseWriter, r *http.Request) {
	if s.deps.Config == nil || s.deps.Worker == nil {
		notFoundStdlib(w, r)
		return
	}
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, notFoundBody{Detail: "Method not allowed"})
		return
	}
	writeJSON(w, http.StatusOK, normalizeMigrationStatus(s.deps.Worker.CancelLibraryMigration()))
}

func normalizeMigrationStatus(st downloads.MigrationStatus) map[string]any {
	failures := st.Failures
	if failures == nil {
		failures = []downloads.MigrationFailure{}
	}
	return map[string]any{
		"state": st.State, "from_path": st.FromPath, "to_path": st.ToPath,
		"total": st.Total, "done": st.Done, "current": st.Current,
		"failures": failures,
	}
}
