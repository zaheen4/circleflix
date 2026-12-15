package api

import (
	"encoding/json"
	"io/fs"
	"log/slog"
	"net/http"
	"path"
	"strings"
)

// HealthResponse mirrors the Python backend's GET /api/health shape
// (backend/app/schemas.py HealthResponse, backend/app/main.py health).
// Port is the actual listening port, which equals the configured port
// unless the server bound an ephemeral port (configured port 0).
type HealthResponse struct {
	Status string `json:"status"`
	Port   int    `json:"port"`
}

// notFoundBody mirrors FastAPI's default 404 body shape.
type notFoundBody struct {
	Detail string `json:"detail"`
}

// NewMux builds the root handler: GET /api/health, a JSON 404 for every
// other /api path, and the embedded frontend (with SPA fallback to
// index.html) for non-API paths. webFS is rooted at the frontend tree.
func NewMux(port int, webFS fs.FS, logger *slog.Logger) http.Handler {
	if logger == nil {
		logger = slog.Default()
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/health", healthHandler(port, logger))
	mux.HandleFunc("/api", notFoundHandler(logger))
	mux.HandleFunc("/api/", notFoundHandler(logger))
	mux.HandleFunc("/", spaHandler(webFS, logger))
	return mux
}

func healthHandler(port int, logger *slog.Logger) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, HealthResponse{Status: "ok", Port: port}, logger)
	}
}

func notFoundHandler(logger *slog.Logger) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusNotFound, notFoundBody{Detail: "Not Found"}, logger)
	}
}

// spaHandler serves files from webFS, falling back to index.html for paths
// with no matching file so client-side routes work on deep links.
func spaHandler(webFS fs.FS, logger *slog.Logger) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			notFoundHandler(logger)(w, r)
			return
		}
		name := strings.TrimPrefix(path.Clean("/"+r.URL.Path), "/")
		if name == "" || !isFile(webFS, name) {
			name = "index.html"
		}
		http.ServeFileFS(w, r, webFS, name)
	}
}

func isFile(fsys fs.FS, name string) bool {
	info, err := fs.Stat(fsys, name)
	return err == nil && !info.IsDir()
}

func writeJSON(w http.ResponseWriter, status int, v any, logger *slog.Logger) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(v); err != nil {
		logger.Error("encode json response", "error", err)
	}
}
