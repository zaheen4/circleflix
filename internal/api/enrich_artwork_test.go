package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zaheen4/circleflix/internal/config"
	"github.com/zaheen4/circleflix/internal/db"
	"github.com/zaheen4/circleflix/internal/db/sqlc"
	"github.com/zaheen4/circleflix/internal/metadata"
)

// TestLazyEnrichmentDownloadsThumbsAndBackdrop pins the lazy-enrichment port:
// lazy enrichment downloads episode stills (ep-<tvmaze-id>.jpg) and
// backfills the TMDB backdrop (resolving tmdb_id via the TVmaze
// IMDb id), alongside the scalar episode enrichment.
func TestLazyEnrichmentDownloadsThumbsAndBackdrop(t *testing.T) {
	restoreTransport := metadata.SetImageTransportForTest(http.DefaultTransport)
	defer restoreTransport()
	stillBytes := []byte{0xff, 0xd8, 's', 't', 'i', 'l', 'l'}
	backdropBytes := []byte{0xff, 0xd8, 'b', 'd'}
	imgServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/jpeg")
		switch r.URL.Path {
		case "/still.jpg":
			_, _ = w.Write(stillBytes)
		case "/bd.jpg":
			_, _ = w.Write(backdropBytes)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer imgServer.Close()

	tvServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/shows/99":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": 99, "name": "Enrich Artwork Show", "genres": []string{"Drama"},
				"rating":    map[string]any{"average": 8.5},
				"externals": map[string]any{"imdb": "tt1234567"},
			})
		case "/shows/99/episodes":
			_ = json.NewEncoder(w).Encode([]map[string]any{{
				"id": 4242, "season": 1, "number": 1, "name": "Pilot",
				"airdate": "2024-01-01", "runtime": 42,
				"image": map[string]any{"medium": imgServer.URL + "/still.jpg"},
			}})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer tvServer.Close()

	tmdbServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"tv_results": []map[string]any{{"id": 777, "backdrop_path": imgServer.URL + "/bd.jpg"}},
		})
	}))
	defer tmdbServer.Close()

	root := t.TempDir()
	cfg := &config.Config{
		ConfigDir:   filepath.Join(root, "config"),
		StateDir:    filepath.Join(root, "state"),
		LibraryPath: filepath.Join(root, "library"),
		Port:        18765,
		PlayerMode:  "none",
	}
	dbPath := filepath.Join(root, "state", "test.db")
	if err := os.MkdirAll(filepath.Dir(dbPath), 0o755); err != nil {
		t.Fatal(err)
	}
	sqldb, err := db.Open(context.Background(), dbPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sqldb.Close() })
	queries := sqlc.New(sqldb)
	ctx := context.Background()
	title, err := queries.InsertTitle(ctx, sqlc.InsertTitleParams{
		Kind: "tv", Name: "Enrich Artwork Show", Genres: `[]`,
		TvmazeID: sql.NullInt64{Int64: 99, Valid: true},
	})
	if err != nil {
		t.Fatal(err)
	}
	ep, err := queries.InsertEpisode(ctx, sqlc.InsertEpisodeParams{
		TitleID:      title.ID,
		SeasonNumber: sql.NullInt64{Int64: 1, Valid: true},
		Number:       sql.NullInt64{Int64: 1, Valid: true},
		Name:         sql.NullString{String: "S01E01", Valid: true},
		Status:       "available",
	})
	if err != nil {
		t.Fatal(err)
	}

	srv := NewServer(Deps{
		Port: 18765, Config: cfg, Queries: queries, DB: sqldb,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		TVmaze: &metadata.TVmazeClient{BaseURL: tvServer.URL},
		TMDB:   &metadata.TMDBClient{BaseURL: tmdbServer.URL, APIKey: "test-key"},
	})
	srv.runLazyEnrichment(ctx, title.ID)

	gotTitle, err := queries.GetTitle(ctx, title.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !gotTitle.BackdropRelpath.Valid || gotTitle.BackdropRelpath.String != "posters/tmdb-777-backdrop.jpg" {
		t.Errorf("backdrop_relpath = %v, want posters/tmdb-777-backdrop.jpg", gotTitle.BackdropRelpath)
	}
	if !gotTitle.TmdbID.Valid || gotTitle.TmdbID.Int64 != 777 {
		t.Errorf("tmdb_id = %v, want 777 (resolved via IMDb find)", gotTitle.TmdbID)
	}
	bd, err := os.ReadFile(filepath.Join(root, "state", "posters", "tmdb-777-backdrop.jpg"))
	if err != nil {
		t.Fatalf("backdrop file not written: %v", err)
	}
	if string(bd) != string(backdropBytes) {
		t.Errorf("backdrop bytes = %q, want fixture", bd)
	}

	gotEp, err := queries.GetEpisode(ctx, ep.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !gotEp.ThumbRelpath.Valid || gotEp.ThumbRelpath.String != "posters/ep-4242.jpg" {
		t.Errorf("thumb_relpath = %v, want posters/ep-4242.jpg", gotEp.ThumbRelpath)
	}
	if !gotEp.RuntimeSeconds.Valid || gotEp.RuntimeSeconds.Int64 != 42*60 {
		t.Errorf("runtime = %v, want 2520 (scalar enrich intact)", gotEp.RuntimeSeconds)
	}
	still, err := os.ReadFile(filepath.Join(root, "state", "posters", "ep-4242.jpg"))
	if err != nil {
		t.Fatalf("still file not written: %v", err)
	}
	if string(still) != string(stillBytes) {
		t.Errorf("still bytes = %q, want fixture", still)
	}

	// Second run is a no-op for artwork: backdrop present, thumb
	// already names the expected still.
	srv.runLazyEnrichment(ctx, title.ID)
	gotTitle, _ = queries.GetTitle(ctx, title.ID)
	if gotTitle.BackdropRelpath.String != "posters/tmdb-777-backdrop.jpg" {
		t.Errorf("second run changed backdrop: %v", gotTitle.BackdropRelpath)
	}
}

// TestLazyEnrichmentThumbsBoundedParallel pins the Go-native still
// batch: downloads overlap (goroutine pool) but never exceed the
// 4-worker bound, and every still lands with its relpath persisted.
func TestLazyEnrichmentThumbsBoundedParallel(t *testing.T) {
	restoreTransport := metadata.SetImageTransportForTest(http.DefaultTransport)
	defer restoreTransport()
	var cur, maxCur atomic.Int32
	imgServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := cur.Add(1)
		for {
			m := maxCur.Load()
			if n <= m || maxCur.CompareAndSwap(m, n) {
				break
			}
		}
		time.Sleep(150 * time.Millisecond)
		cur.Add(-1)
		w.Header().Set("Content-Type", "image/jpeg")
		_, _ = w.Write([]byte{0xff, 0xd8, 'x'})
	}))
	defer imgServer.Close()

	epsJSON := []map[string]any{}
	for i := 1; i <= 6; i++ {
		epsJSON = append(epsJSON, map[string]any{
			"id": 5000 + i, "season": 1, "number": i, "name": "Ep",
			"runtime": 30,
			"image":   map[string]any{"medium": imgServer.URL + "/still.jpg"},
		})
	}
	tvServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/shows/99/episodes" {
			_ = json.NewEncoder(w).Encode(epsJSON)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer tvServer.Close()

	root := t.TempDir()
	cfg := &config.Config{
		ConfigDir:   filepath.Join(root, "config"),
		StateDir:    filepath.Join(root, "state"),
		LibraryPath: filepath.Join(root, "library"),
		Port:        18765,
		PlayerMode:  "none",
	}
	dbPath := filepath.Join(root, "state", "test.db")
	if err := os.MkdirAll(filepath.Dir(dbPath), 0o755); err != nil {
		t.Fatal(err)
	}
	sqldb, err := db.Open(context.Background(), dbPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sqldb.Close() })
	queries := sqlc.New(sqldb)
	ctx := context.Background()
	title, err := queries.InsertTitle(ctx, sqlc.InsertTitleParams{
		Kind: "tv", Name: "Parallel Show", Genres: `["Drama"]`,
		Rating:   sql.NullFloat64{Float64: 8, Valid: true},
		TvmazeID: sql.NullInt64{Int64: 99, Valid: true},
	})
	if err != nil {
		t.Fatal(err)
	}
	epIDs := make([]int64, 0, 6)
	for i := 1; i <= 6; i++ {
		ep, err := queries.InsertEpisode(ctx, sqlc.InsertEpisodeParams{
			TitleID:      title.ID,
			SeasonNumber: sql.NullInt64{Int64: 1, Valid: true},
			Number:       sql.NullInt64{Int64: int64(i), Valid: true},
			Status:       "available",
		})
		if err != nil {
			t.Fatal(err)
		}
		epIDs = append(epIDs, ep.ID)
	}

	srv := NewServer(Deps{
		Port: 18765, Config: cfg, Queries: queries, DB: sqldb,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		TVmaze: &metadata.TVmazeClient{BaseURL: tvServer.URL},
	})
	start := time.Now()
	srv.runLazyEnrichment(ctx, title.ID)
	elapsed := time.Since(start)

	if got := maxCur.Load(); got < 2 || got > 4 {
		t.Errorf("max concurrent still downloads = %d, want between 2 and 4 (bounded pool)", got)
	}
	if elapsed > 900*time.Millisecond {
		t.Errorf("6 stills at 150ms each took %v, want < 900ms (sequential would be ~900ms+)", elapsed)
	}
	for i, epID := range epIDs {
		got, err := queries.GetEpisode(ctx, epID)
		if err != nil {
			t.Fatal(err)
		}
		want := fmt.Sprintf("posters/ep-%d.jpg", 5001+i)
		if !got.ThumbRelpath.Valid || got.ThumbRelpath.String != want {
			t.Errorf("episode %d thumb = %v, want %s", epID, got.ThumbRelpath, want)
		}
	}
}
