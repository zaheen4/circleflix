package api

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
)

// userPrefsMaxBytes bounds the stored preference blob (it is a
// handful of scalars/lists; anything larger is a client bug).
const userPrefsMaxBytes = 64 << 10

// userPrefsHandler serves GET/PUT /api/user-prefs (runtime-only, like
// the SSE streams): the browser-independent player/UI preference
// blob (volume, speed, subtitle size, language lists, sidebar
// state, theme). Stored verbatim as a JSON object in user-prefs.json next
// to the other state files; writes are atomic (tmp + rename).
func (s *Server) userPrefsHandler(w http.ResponseWriter, r *http.Request) {
	if s.deps.Config == nil {
		notFoundStdlib(w, r)
		return
	}
	path := s.deps.Config.UserPrefsPath()
	switch r.Method {
	case http.MethodGet:
		data, err := os.ReadFile(path)
		if errors.Is(err, os.ErrNotExist) {
			writeJSON(w, http.StatusOK, map[string]any{"prefs": map[string]any{}})
			return
		}
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, notFoundBody{Detail: "Internal Server Error"})
			return
		}
		var prefs map[string]json.RawMessage
		if err := json.Unmarshal(data, &prefs); err != nil {
			writeJSON(w, http.StatusInternalServerError, notFoundBody{Detail: "Internal Server Error"})
			return
		}
		if prefs == nil {
			prefs = map[string]json.RawMessage{}
		}
		writeJSON(w, http.StatusOK, map[string]any{"prefs": prefs})
	case http.MethodPut:
		body, err := io.ReadAll(io.LimitReader(r.Body, userPrefsMaxBytes+1))
		if err != nil || len(body) > userPrefsMaxBytes {
			writeJSON(w, http.StatusUnprocessableEntity, notFoundBody{Detail: "User prefs payload too large"})
			return
		}
		var in struct {
			Prefs map[string]json.RawMessage `json:"prefs"`
		}
		if err := json.Unmarshal(body, &in); err != nil || in.Prefs == nil {
			writeJSON(w, http.StatusUnprocessableEntity, notFoundBody{Detail: "prefs must be a JSON object"})
			return
		}
		data, err := json.Marshal(in.Prefs)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, notFoundBody{Detail: "Internal Server Error"})
			return
		}
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			writeJSON(w, http.StatusInternalServerError, notFoundBody{Detail: "Internal Server Error"})
			return
		}
		tmp := path + ".tmp"
		if err := os.WriteFile(tmp, data, 0o644); err != nil {
			writeJSON(w, http.StatusInternalServerError, notFoundBody{Detail: "Internal Server Error"})
			return
		}
		if err := os.Rename(tmp, path); err != nil {
			writeJSON(w, http.StatusInternalServerError, notFoundBody{Detail: "Internal Server Error"})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"prefs": in.Prefs})
	default:
		writeJSON(w, http.StatusMethodNotAllowed, notFoundBody{Detail: "Method not allowed"})
	}
}
