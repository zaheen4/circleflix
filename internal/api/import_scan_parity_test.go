package api

import (
	"context"
	"database/sql"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/zaheen4/circleflix/internal/config"
	"github.com/zaheen4/circleflix/internal/db"
	"github.com/zaheen4/circleflix/internal/db/sqlc"
	"github.com/zaheen4/circleflix/internal/downloads"
)

// TestImportScanTVSuggestionsNoPanicScoreParity reproduces a QA
// blocker: a valid scan whose SxxExx file suggests TV episodes used to
// panic on the untyped sort key (int vs float64). Expects Python's 200
// shape with suggestion score 2 for a filename sharing two title tokens.
func TestImportScanTVSuggestionsNoPanicScoreParity(t *testing.T) {
	origHome := importsHome
	home := t.TempDir()
	importsHome = func() string { return home }
	defer func() { importsHome = origHome }()

	scanDir := filepath.Join(home, "Downloads", "Videos", "Parity")
	if err := os.MkdirAll(scanDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(scanDir, "Parity.Show.S01E02.1080p.mkv"), []byte("video"), 0o644); err != nil {
		t.Fatal(err)
	}

	handler, _, _, _ := goldenServer(t)
	rec := requestJSON(handler, http.MethodPost, "/api/import/scan", `{}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("scan = %d (%s), want 200 (QA blocker: panic)", rec.Code, rec.Body.String())
	}
	scan := decodeBody[ImportScanOut](t, rec)
	if len(scan.Items) != 1 {
		t.Fatalf("items = %d, want 1: %s", len(scan.Items), rec.Body.String())
	}
	item := scan.Items[0]
	if item.ParsedEpisode == nil || item.ParsedEpisode.Season != 1 || item.ParsedEpisode.Episode != 2 {
		t.Fatalf("parsed_episode = %+v, want {1 2}", item.ParsedEpisode)
	}
	if item.ParentName != "Parity" {
		t.Errorf("parent_name = %q, want Parity", item.ParentName)
	}
	if len(item.Suggestions) == 0 {
		t.Fatalf("suggestions empty: %s", rec.Body.String())
	}
	top := item.Suggestions[0]
	if top.TitleName != "Parity Show" || top.TitleID != 1 {
		t.Errorf("top suggestion = %+v, want Parity Show (title 1)", top)
	}
	// Scores are percents: both title tokens ("Parity", "Show") are in
	// the filename tokens, so the match is a full 100 (the old raw
	// token-count score was 2).
	if top.Score != 100 {
		t.Errorf("score = %d, want 100 (full title-token match)", top.Score)
	}
	if top.SeasonNumber == nil || *top.SeasonNumber != 1 || top.Number == nil || *top.Number != 2 {
		t.Errorf("suggestion season/number = %v/%v, want 1/2", top.SeasonNumber, top.Number)
	}
	if top.FileURLFilename != "Parity.Show.S01E02.1080p.mkv" {
		t.Errorf("file_url_filename = %q", top.FileURLFilename)
	}
}

// TestStatsDerivedDestFallback pins library._downloaded_scope_totals'
// derived-canonical-dest fallback: an episode with a file at the layout
// path but no complete job still counts its bytes, partitioned by
// watched_at; an episode with neither file nor job contributes 0.
func TestStatsDerivedDestFallback(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	cfg := &config.Config{
		ConfigDir:   filepath.Join(root, "config"),
		StateDir:    filepath.Join(root, "state"),
		LibraryPath: filepath.Join(root, "library"),
		Port:        18765,
	}
	if err := os.MkdirAll(cfg.LibraryPath, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "state"), 0o755); err != nil {
		t.Fatal(err)
	}
	sqldb, err := db.Open(context.Background(), filepath.Join(root, "state", "stats.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sqldb.Close() })
	queries := sqlc.New(sqldb)
	srv := NewServer(Deps{
		Port: 18765, Config: cfg, Queries: queries, DB: sqldb,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	ctx := context.Background()
	libraryRoot := resolvePath(cfg.LibraryPath)

	seed := func(name string, watched bool) (sqlc.Title, sqlc.Episode) {
		title, err := queries.InsertTitle(ctx, sqlc.InsertTitleParams{Kind: "tv", Name: name, Genres: `[]`})
		if err != nil {
			t.Fatal(err)
		}
		ep, err := queries.InsertEpisode(ctx, sqlc.InsertEpisodeParams{
			TitleID: title.ID, SeasonNumber: sql.NullInt64{Int64: 1, Valid: true},
			Number:    sql.NullInt64{Int64: 1, Valid: true},
			Filename:  sql.NullString{String: name + ".S01E01.mkv", Valid: true},
			SizeBytes: sql.NullInt64{Int64: 5000, Valid: true},
			Status:    "downloaded",
		})
		if err != nil {
			t.Fatal(err)
		}
		if watched {
			if _, err := sqldb.ExecContext(ctx, `UPDATE episodes SET watched_at=? WHERE id=?`, "2026-01-01 00:00:00", ep.ID); err != nil {
				t.Fatal(err)
			}
		}
		return title, ep
	}
	writeDerived := func(title sqlc.Title, ep sqlc.Episode, size int) string {
		dest := downloads.DestPathFor(cfg.LibraryPath, title.Name, int64PtrNullable(title.Year), title.Kind,
			ep.ID, strPtr(ep.Filename), strPtr(ep.Name), strPtr(ep.FileUrl), int64PtrNullable(ep.SeasonNumber))
		if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(dest, make([]byte, size), 0o644); err != nil {
			t.Fatal(err)
		}
		return dest
	}

	// Unwatched episode with a derived-layout file and no job.
	titleA, epA := seed("Derived Show", false)
	writeDerived(titleA, epA, 5000)
	// Unwatched episode with neither file nor job: counted, 0 bytes.
	_, _ = seed("Nothing Show", false)
	// Watched episode with a derived-layout file: watched partition only.
	titleC, epC := seed("Watched Show", true)
	writeDerived(titleC, epC, 700)

	count, bytes, err := srv.downloadedScopeTotals(ctx, libraryRoot, false)
	if err != nil {
		t.Fatal(err)
	}
	if count != 2 {
		t.Errorf("unwatched count = %d, want 2", count)
	}
	if bytes != 5000 {
		t.Errorf("unwatched bytes = %d, want 5000 (derived file only; nothing-episode 0)", bytes)
	}
	count, bytes, err = srv.downloadedScopeTotals(ctx, libraryRoot, true)
	if err != nil {
		t.Fatal(err)
	}
	if count != 1 || bytes != 700 {
		t.Errorf("watched count/bytes = %d/%d, want 1/700", count, bytes)
	}
}

// TestTitlesEmptyQueryParamsInvalid pins Python's absent-vs-empty
// distinction for /api/titles: ?filter= and ?sort= are 400 with the
// Invalid detail naming the empty value, ?kind= is 422, while absent
// params keep their defaults (200).
func TestTitlesEmptyQueryParamsInvalid(t *testing.T) {
	handler, _, _, _ := goldenServer(t)
	tests := []struct {
		name       string
		path       string
		wantCode   int
		wantDetail string
	}{
		{name: "absent defaults", path: "/api/titles", wantCode: http.StatusOK},
		{name: "empty filter", path: "/api/titles?filter=", wantCode: http.StatusBadRequest, wantDetail: "Invalid filter ''; expected one of ('all', 'unwatched', 'downloaded')"},
		{name: "empty sort", path: "/api/titles?sort=", wantCode: http.StatusBadRequest, wantDetail: "Invalid sort ''; expected one of ('recent', 'az', 'year_desc', 'year_asc', 'rating_desc')"},
		{name: "empty kind", path: "/api/titles?kind=", wantCode: http.StatusUnprocessableEntity, wantDetail: "Invalid kind ''; expected one of ('tv', 'movie')"},
		{name: "bogus filter", path: "/api/titles?filter=bogus", wantCode: http.StatusBadRequest, wantDetail: "Invalid filter 'bogus'; expected one of ('all', 'unwatched', 'downloaded')"},
		{name: "valid filter", path: "/api/titles?filter=all", wantCode: http.StatusOK},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			rec := requestJSON(handler, http.MethodGet, tc.path, "")
			if rec.Code != tc.wantCode {
				t.Fatalf("GET %s = %d (%s), want %d", tc.path, rec.Code, rec.Body.String(), tc.wantCode)
			}
			if tc.wantDetail != "" {
				body := decodeBody[map[string]string](t, rec)
				if body["detail"] != tc.wantDetail {
					t.Errorf("detail = %q, want %q", body["detail"], tc.wantDetail)
				}
			}
		})
	}
}
