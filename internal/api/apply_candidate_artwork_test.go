package api

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zaheen4/circleflix/internal/db/sqlc"
	"github.com/zaheen4/circleflix/internal/metadata"
)

// createTitleForArtwork posts a title create with the given candidate
// JSON (the caller controls poster/backdrop URLs). The source is a
// direct video-file URL, which the scraper resolves without network.
func createTitleForArtwork(t *testing.T, env *parityEnv, candidate string) *httptest.ResponseRecorder {
	t.Helper()
	body := fmt.Sprintf(`{"source_url":"http://ftp6.circleftp.net/FILE/Example.S01E01.1080p.mkv","metadata_candidate":%s}`, candidate)
	return requestJSON(env.handler, http.MethodPost, "/api/titles", body)
}

func TestCreateTitleDownloadsCandidateArtworkInParallel(t *testing.T) {
	// NOT parallel: the image-transport seam is process-global; a
	// parallel sibling's restore could re-enable the SSRF guard
	// under this test's in-flight artwork downloads.
	restoreTransport := metadata.SetImageTransportForTest(http.DefaultTransport)
	defer restoreTransport()
	const delay = 250 * time.Millisecond
	posterBytes := []byte{0xff, 0xd8, 'p', 'o', 's', 't', 'e', 'r'}
	backdropBytes := []byte{0xff, 0xd8, 'b', 'a', 'c', 'k'}
	var inflight, maxInflight atomic.Int32
	imgServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cur := inflight.Add(1)
		for {
			seen := maxInflight.Load()
			if cur <= seen || maxInflight.CompareAndSwap(seen, cur) {
				break
			}
		}
		defer inflight.Add(-1)
		time.Sleep(delay)
		w.Header().Set("Content-Type", "image/jpeg")
		switch r.URL.Path {
		case "/poster.jpg":
			_, _ = w.Write(posterBytes)
		case "/backdrop.jpg":
			_, _ = w.Write(backdropBytes)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer imgServer.Close()

	env := newParityEnv(t)
	candidate := fmt.Sprintf(`{"external_source":"tvmaze","external_id":1871,"name":"Example Show","poster_url":%q,"backdrop_url":%q}`,
		imgServer.URL+"/poster.jpg", imgServer.URL+"/backdrop.jpg")

	rec := createTitleForArtwork(t, env, candidate)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create = %d (%s)", rec.Code, rec.Body.String())
	}
	// Deterministic overlap check (no wall-clock budget): with the
	// 250ms handler delay, sequential downloads could never have both
	// requests in flight at once on the loopback fixture.
	if got := maxInflight.Load(); got != 2 {
		t.Errorf("max concurrent artwork downloads = %d, want 2 (parallel)", got)
	}

	out := decodeBody[TitleDetailOut](t, rec)
	if out.PosterRelpath == nil || *out.PosterRelpath != "posters/tvmaze-1871.jpg" {
		t.Errorf("poster_relpath = %v, want posters/tvmaze-1871.jpg", out.PosterRelpath)
	}
	if out.BackdropRelpath == nil || *out.BackdropRelpath != "posters/tvmaze-1871-backdrop.jpg" {
		t.Errorf("backdrop_relpath = %v, want posters/tvmaze-1871-backdrop.jpg", out.BackdropRelpath)
	}
	poster, err := os.ReadFile(filepath.Join(env.cfg.PostersDir(), "tvmaze-1871.jpg"))
	if err != nil {
		t.Fatalf("poster file not written: %v", err)
	}
	if string(poster) != string(posterBytes) {
		t.Errorf("poster bytes = %q, want fixture", poster)
	}
	backdrop, err := os.ReadFile(filepath.Join(env.cfg.PostersDir(), "tvmaze-1871-backdrop.jpg"))
	if err != nil {
		t.Fatalf("backdrop file not written: %v", err)
	}
	if string(backdrop) != string(backdropBytes) {
		t.Errorf("backdrop bytes = %q, want fixture", backdrop)
	}
}

func TestCreateTitleArtworkFailureIsolation(t *testing.T) {
	// NOT parallel: the image-transport seam is process-global; a
	// parallel sibling's restore could re-enable the SSRF guard
	// under this test's in-flight artwork downloads.
	restoreTransport := metadata.SetImageTransportForTest(http.DefaultTransport)
	defer restoreTransport()
	backdropBytes := []byte{0xff, 0xd8, 'b', 'a', 'c', 'k'}
	imgServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/poster.jpg":
			w.WriteHeader(http.StatusInternalServerError)
		case "/backdrop.jpg":
			w.Header().Set("Content-Type", "image/jpeg")
			_, _ = w.Write(backdropBytes)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer imgServer.Close()

	env := newParityEnv(t)
	candidate := fmt.Sprintf(`{"external_source":"tmdb","external_id":555,"name":"Example Show","poster_url":%q,"backdrop_url":%q}`,
		imgServer.URL+"/poster.jpg", imgServer.URL+"/backdrop.jpg")
	rec := createTitleForArtwork(t, env, candidate)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create = %d (%s); poster failure must not fail the create", rec.Code, rec.Body.String())
	}

	out := decodeBody[TitleDetailOut](t, rec)
	if out.PosterRelpath != nil {
		t.Errorf("poster_relpath = %v, want null (poster download failed)", *out.PosterRelpath)
	}
	if out.BackdropRelpath == nil || *out.BackdropRelpath != "posters/tmdb-555-backdrop.jpg" {
		t.Errorf("backdrop_relpath = %v, want posters/tmdb-555-backdrop.jpg", out.BackdropRelpath)
	}
	if _, err := os.Stat(filepath.Join(env.cfg.PostersDir(), "tmdb-555.jpg")); !os.IsNotExist(err) {
		t.Errorf("poster file stat err = %v, want not-exist", err)
	}
	backdrop, err := os.ReadFile(filepath.Join(env.cfg.PostersDir(), "tmdb-555-backdrop.jpg"))
	if err != nil {
		t.Fatalf("backdrop file not written: %v", err)
	}
	if string(backdrop) != string(backdropBytes) {
		t.Errorf("backdrop bytes = %q, want fixture", backdrop)
	}
}

func TestCreateTitleWithoutArtworkURLsSkipsDownloads(t *testing.T) {
	t.Parallel()
	var hits atomic.Int32
	imgServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "image/jpeg")
		_, _ = w.Write([]byte{0xff, 0xd8})
	}))
	defer imgServer.Close()

	env := newParityEnv(t)
	candidate := `{"external_source":"tvmaze","external_id":99,"name":"Example Show"}`
	rec := createTitleForArtwork(t, env, candidate)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create = %d (%s)", rec.Code, rec.Body.String())
	}

	out := decodeBody[TitleDetailOut](t, rec)
	if out.PosterRelpath != nil || out.BackdropRelpath != nil {
		t.Errorf("relpaths = poster %v backdrop %v, want both null", out.PosterRelpath, out.BackdropRelpath)
	}
	if got := hits.Load(); got != 0 {
		t.Errorf("image requests = %d, want 0 (no URLs on candidate)", got)
	}
	if !strings.Contains(rec.Body.String(), `"poster_relpath":null`) {
		t.Errorf("response body missing null poster_relpath: %s", rec.Body.String())
	}
}

// TestMatchPreservesArtworkOnDownloadFailure pins Python
// apply_metadata semantics on the shared /match path: a failed
// candidate poster download must not erase the existing poster.
func TestMatchPreservesArtworkOnDownloadFailure(t *testing.T) {
	t.Parallel()
	imgServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer imgServer.Close()

	env := newParityEnv(t)
	ctx := context.Background()
	title, _ := env.seedTV(t, "Existing Show")
	if err := env.queries.UpdateTitlePosterRelpath(ctx, sqlc.UpdateTitlePosterRelpathParams{
		PosterRelpath: sql.NullString{String: "posters/tvmaze-1871.jpg", Valid: true}, ID: title.ID,
	}); err != nil {
		t.Fatal(err)
	}
	body := fmt.Sprintf(`{"candidate":{"external_source":"tvmaze","external_id":1871,"name":"Existing Show","poster_url":%q}}`,
		imgServer.URL+"/poster.jpg")
	rec := requestJSON(env.handler, http.MethodPost, fmt.Sprintf("/api/titles/%d/match", title.ID), body)
	if rec.Code != http.StatusOK {
		t.Fatalf("match = %d (%s)", rec.Code, rec.Body.String())
	}
	out := decodeBody[TitleDetailOut](t, rec)
	if out.PosterRelpath == nil || *out.PosterRelpath != "posters/tvmaze-1871.jpg" {
		t.Errorf("poster_relpath = %v, want preserved posters/tvmaze-1871.jpg", out.PosterRelpath)
	}
}
