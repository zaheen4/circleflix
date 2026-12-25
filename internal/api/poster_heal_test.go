package api

import (
	"context"
	"database/sql"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zaheen4/circleflix/internal/config"
	"github.com/zaheen4/circleflix/internal/db/sqlc"
	"github.com/zaheen4/circleflix/internal/metadata"
)

// TestHealPosterFromTVmaze covers the in-place poster re-download.
// Not parallel: it installs the process-global image transport seam.
func TestHealPosterFromTVmaze(t *testing.T) {
	restore := metadata.SetImageTransportForTest(roundTripperFunc(func(r *http.Request) (*http.Response, error) {
		response := func(body string) *http.Response {
			return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"image/jpeg"}}, Body: io.NopCloser(strings.NewReader(body))}
		}
		switch {
		case strings.Contains(r.URL.Path, "/shows/"):
			return response(`{"id":555,"name":"Heal Show","image":{"medium":"https://example.test/img-med.jpg","original":"https://example.test/img-orig.jpg"}}`), nil
		case strings.Contains(r.URL.Path, "/img-"):
			return response("healed-image-bytes"), nil
		default:
			return &http.Response{StatusCode: 404, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(""))}, nil
		}
	}))
	defer restore()

	root := t.TempDir()
	cfg := &config.Config{StateDir: filepath.Join(root, "state")}
	if err := os.MkdirAll(cfg.PostersDir(), 0o755); err != nil {
		t.Fatal(err)
	}
	s := &Server{deps: Deps{
		Config: cfg,
		TVmaze: &metadata.TVmazeClient{HTTP: &http.Client{Transport: roundTripperFunc(func(r *http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`{"id":555,"name":"Heal Show","image":{"original":"https://example.test/img-orig.jpg"}}`))}, nil
		})}},
	}}
	title := sqlc.Title{
		TvmazeID:      sql.NullInt64{Int64: 555, Valid: true},
		PosterRelpath: sql.NullString{String: "posters/tvmaze-555.jpg", Valid: true},
	}
	healed, ok := s.healPosterFromTVmaze(context.Background(), title)
	if !ok {
		t.Fatal("healPosterFromTVmaze ok = false, want true")
	}
	if healed != "posters/tvmaze-555.jpg" {
		t.Errorf("healed relpath = %q, want unchanged posters/tvmaze-555.jpg", healed)
	}
	data, err := os.ReadFile(filepath.Join(cfg.PostersDir(), "tvmaze-555.jpg"))
	if err != nil {
		t.Fatalf("healed file missing: %v", err)
	}
	if string(data) != "healed-image-bytes" {
		t.Errorf("healed file = %q, want healed-image-bytes", data)
	}

	// No TVmaze identity: no download attempted.
	noID := sqlc.Title{PosterRelpath: title.PosterRelpath}
	if _, ok := s.healPosterFromTVmaze(context.Background(), noID); ok {
		t.Error("heal without TVmaze id ok = true, want false")
	}
}
