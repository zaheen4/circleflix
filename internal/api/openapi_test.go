package api

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"testing/fstest"

	"github.com/zaheen4/circleflix/internal/config"
	"github.com/zaheen4/circleflix/internal/db"
	"github.com/zaheen4/circleflix/internal/db/sqlc"
	"github.com/zaheen4/circleflix/internal/downloads"
)

// Regenerate testdata/parity/openapi-go.json with:
//
//	CIRCLEFLIX_WRITE_OPENAPI=1 go test ./internal/api/ -run TestWriteOpenAPIArtifact
func TestWriteOpenAPIArtifact(t *testing.T) {
	if os.Getenv("CIRCLEFLIX_WRITE_OPENAPI") != "1" {
		t.Skip("set CIRCLEFLIX_WRITE_OPENAPI=1 to regenerate testdata/parity/openapi-go.json")
	}
	data := generateOpenAPIForTest(t)
	out := filepath.Join("..", "..", "testdata", "parity", "openapi-go.json")
	if err := os.WriteFile(out, data, 0o644); err != nil {
		t.Fatal(err)
	}
	t.Logf("wrote %s (%d bytes)", out, len(data))
}

func TestOpenAPIShape(t *testing.T) {
	t.Parallel()
	data := generateOpenAPIForTest(t)
	var doc struct {
		OpenAPI string `json:"openapi"`
		Info    struct {
			Title   string `json:"title"`
			Version string `json:"version"`
		} `json:"info"`
		Paths map[string]map[string]any `json:"paths"`
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatal(err)
	}
	if doc.OpenAPI != "3.1.0" {
		t.Errorf("openapi = %q, want 3.1.0", doc.OpenAPI)
	}
	if doc.Info.Title != "CircleFlix" {
		t.Errorf("info.title = %q", doc.Info.Title)
	}
	wantPaths := []string{
		"/api/health", "/api/titles", "/api/titles/{title_id}",
		"/api/titles/{title_id}/candidates", "/api/episodes/{episode_id}",
		"/api/library/stats", "/api/downloads", "/api/downloads/limits",
		"/api/downloads/clear-finished", "/api/downloads/pause-all",
		"/api/downloads/resume-all", "/api/downloads/{job_id}/pause",
		"/api/downloads/{job_id}/resume", "/api/downloads/{job_id}/cancel",
		"/api/downloads/{job_id}/retry", "/api/downloads/{job_id}/priority",
		"/api/settings",
		"/api/settings/player", "/api/settings/library", "/api/settings/tmdb",
		"/api/settings/update-check", "/api/sources/resolve",
		"/api/sources/search", "/api/sources/roots", "/api/sources/list",
		"/api/search",
	}
	for _, p := range wantPaths {
		if _, ok := doc.Paths[p]; !ok {
			t.Errorf("openapi missing path %s (have %d paths)", p, len(doc.Paths))
		}
	}
}

func generateOpenAPIForTest(t *testing.T) []byte {
	t.Helper()
	sqldb, err := db.Open(context.Background(), ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sqldb.Close() })
	root := t.TempDir()
	cfg := &config.Config{
		ConfigDir:   filepath.Join(root, "config"),
		StateDir:    filepath.Join(root, "state"),
		LibraryPath: filepath.Join(root, "library"),
		Port:        18765,
		PlayerMode:  "auto",
	}
	queries := sqlc.New(sqldb)
	worker := downloads.NewWorker(cfg, queries, downloads.NewClient(""), downloads.Options{Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), DB: sqldb})
	srv := NewServer(Deps{
		Port: 18765, Config: cfg, Queries: queries,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Worker: worker,
	})
	data, err := srv.GenerateOpenAPI(fstest.MapFS{"index.html": {Data: []byte("x")}})
	if err != nil {
		t.Fatal(err)
	}
	return data
}
