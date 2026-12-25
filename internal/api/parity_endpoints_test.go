package api

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/zaheen4/circleflix/internal/db"

	"github.com/zaheen4/circleflix/internal/config"
	"github.com/zaheen4/circleflix/internal/db/sqlc"
	"github.com/zaheen4/circleflix/internal/downloads"
	"github.com/zaheen4/circleflix/internal/scraper"
)

func TestImportScanAndCommit(t *testing.T) {
	// Not parallel: overrides the package-level importsHome.
	origHome := importsHome
	home := t.TempDir()
	importsHome = func() string { return home }
	defer func() { importsHome = origHome }()

	env := newParityEnv(t)
	scanDir := filepath.Join(home, "Downloads", "Videos", "Show")
	if err := os.MkdirAll(scanDir, 0o755); err != nil {
		t.Fatal(err)
	}
	video := filepath.Join(scanDir, "Show.S01E01.mkv")
	if err := os.WriteFile(video, []byte("video-bytes"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(scanDir, "notes.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	hiddenDir := filepath.Join(scanDir, ".hidden")
	if err := os.MkdirAll(hiddenDir, 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(hiddenDir, "Hidden.S01E01.mkv"), []byte("x"), 0o644)

	rec := requestJSON(env.handler, http.MethodPost, "/api/import/scan", `{}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("scan = %d (%s)", rec.Code, rec.Body.String())
	}
	scan := decodeBody[ImportScanOut](t, rec)
	itemCount := 0
	for _, g := range scan.Groups {
		itemCount += len(g.Items)
		if g.Suggestions == nil {
			t.Error("group suggestions must be an array, not null")
		}
	}
	if itemCount != 1 {
		t.Fatalf("scan items = %d, want 1 (hidden dir pruned, txt skipped): %s", itemCount, rec.Body.String())
	}
	item := scan.Groups[0].Items[0]
	if item.ParsedEpisode == nil || item.ParsedEpisode.Season != 1 || item.ParsedEpisode.Episode != 1 {
		t.Errorf("parsed = %+v, want S01E01", item.ParsedEpisode)
	}

	// Explicit roots outside home are allowed (media drives/NAS)...
	outside := t.TempDir()
	outsideBody, _ := json.Marshal(map[string]string{"path": outside})
	rec = requestJSON(env.handler, http.MethodPost, "/api/import/scan", string(outsideBody))
	if rec.Code != http.StatusOK {
		t.Errorf("outside scan = %d (%s), want 200", rec.Code, rec.Body.String())
	}
	// ...but the library tree itself is denied.
	libraryBody, _ := json.Marshal(map[string]string{"path": env.cfg.LibraryPath})
	rec = requestJSON(env.handler, http.MethodPost, "/api/import/scan", string(libraryBody))
	if rec.Code != http.StatusBadRequest {
		t.Errorf("library scan = %d (%s), want 400", rec.Code, rec.Body.String())
	}
	// Depth bounds are validated.
	depthBody, _ := json.Marshal(map[string]any{"max_depth": 99})
	rec = requestJSON(env.handler, http.MethodPost, "/api/import/scan", string(depthBody))
	if rec.Code != http.StatusBadRequest {
		t.Errorf("depth 99 scan = %d (%s), want 400", rec.Code, rec.Body.String())
	}

	title, ep := env.seedTV(t, "Show")
	_ = title
	body := fmt.Sprintf(`{"items":[{"src_path":%q,"episode_id":%d}]}`, video, ep.ID)
	rec = requestJSON(env.handler, http.MethodPost, "/api/import/commit", body)
	if rec.Code != http.StatusOK {
		t.Fatalf("commit = %d (%s)", rec.Code, rec.Body.String())
	}
	commit := decodeBody[ImportCommitOut](t, rec)
	if len(commit.Results) != 1 || !commit.Results[0].OK {
		t.Fatalf("commit result = %+v", commit.Results)
	}
	if _, err := os.Stat(video); !os.IsNotExist(err) {
		t.Error("source file still present after commit")
	}
	if _, err := os.Stat(*commit.Results[0].DestPath); err != nil {
		t.Errorf("dest missing: %v", err)
	}
	jobs, err := env.queries.ListJobsForEpisode(context.Background(), sql.NullInt64{Int64: ep.ID, Valid: true})
	if err != nil || len(jobs) != 1 || jobs[0].Status != "complete" {
		t.Errorf("import jobs = %v, %v; want one complete", jobs, err)
	}
	gotEp, _ := env.queries.GetEpisode(context.Background(), ep.ID)
	if gotEp.Status != "downloaded" {
		t.Errorf("episode status = %q, want downloaded", gotEp.Status)
	}
	// Commit of a missing source -> per-item error, batch continues.
	rec = requestJSON(env.handler, http.MethodPost, "/api/import/commit",
		fmt.Sprintf(`{"items":[{"src_path":%q,"episode_id":%d}]}`, filepath.Join(home, "nope.mkv"), ep.ID))
	commit = decodeBody[ImportCommitOut](t, rec)
	if rec.Code != http.StatusOK || len(commit.Results) != 1 {
		t.Fatalf("missing-source commit = %d (%s), want one result", rec.Code, rec.Body.String())
	}
	if commit.Results[0].OK || commit.Results[0].Error == nil || *commit.Results[0].Error != "Source file not found" {
		t.Errorf("missing source result = %+v", commit.Results[0])
	}
}

func TestDeleteFilesAndTitleDelete(t *testing.T) {
	t.Parallel()
	env := newParityEnv(t)
	ctx := context.Background()
	title, ep := env.seedTV(t, "Scope Show")
	libraryFile := filepath.Join(env.cfg.LibraryPath, "TV", "Scope Show (2024)", "Season 01", "ep1.mkv")
	if err := os.MkdirAll(filepath.Dir(libraryFile), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(libraryFile, []byte("0123456789"), 0o644); err != nil {
		t.Fatal(err)
	}
	job, err := env.worker.CreateJob(ctx, title, ep)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := env.db.ExecContext(ctx,
		`UPDATE download_jobs SET status='complete', dest_path=? WHERE id=?`, libraryFile, job.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := env.db.ExecContext(ctx,
		`UPDATE episodes SET status='downloaded' WHERE id=?`, ep.ID); err != nil {
		t.Fatal(err)
	}

	// season without title_id -> 422.
	rec := requestJSON(env.handler, http.MethodPost, "/api/library/delete-files", `{"scope":"unwatched","season":1}`)
	if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "season scopes within a title; supply title_id") {
		t.Errorf("season-only = %d (%s)", rec.Code, rec.Body.String())
	}
	// unknown title -> 404.
	rec = requestJSON(env.handler, http.MethodPost, "/api/library/delete-files", `{"scope":"unwatched","title_id":9999}`)
	if rec.Code != http.StatusNotFound {
		t.Errorf("unknown title = %d (%s)", rec.Code, rec.Body.String())
	}
	rec = requestJSON(env.handler, http.MethodPost, "/api/library/delete-files",
		fmt.Sprintf(`{"scope":"unwatched","title_id":%d,"season":1}`, title.ID))
	if rec.Code != http.StatusOK {
		t.Fatalf("delete-files = %d (%s)", rec.Code, rec.Body.String())
	}
	out := decodeBody[DeleteFilesOut](t, rec)
	if out.DeletedFiles != 1 || out.FreedBytes != 10 {
		t.Errorf("delete-files = %+v, want 1 file / 10 bytes", out)
	}
	if len(out.EpisodeIDs) != 1 || out.EpisodeIDs[0] != ep.ID {
		t.Errorf("episode_ids = %v, want [%d]", out.EpisodeIDs, ep.ID)
	}
	if _, err := os.Stat(libraryFile); !os.IsNotExist(err) {
		t.Error("library file not deleted")
	}
	gotEp, _ := env.queries.GetEpisode(ctx, ep.ID)
	if gotEp.Status != "available" {
		t.Errorf("episode status = %q, want available", gotEp.Status)
	}
	if jobs, _ := env.queries.ListJobsForEpisode(ctx, sql.NullInt64{Int64: ep.ID, Valid: true}); len(jobs) != 0 {
		t.Errorf("complete job rows remain: %v", jobs)
	}

	// Title delete with delete_files on a separate title.
	title2, ep2 := env.seedTV(t, "Delete Show")
	file2 := filepath.Join(env.cfg.LibraryPath, "Movies", "x.mkv")
	if err := os.MkdirAll(filepath.Dir(file2), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file2, []byte("abc"), 0o644); err != nil {
		t.Fatal(err)
	}
	job2, err := env.worker.CreateJob(ctx, title2, ep2)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := env.db.ExecContext(ctx,
		`UPDATE download_jobs SET status='complete', dest_path=? WHERE id=?`, file2, job2.ID); err != nil {
		t.Fatal(err)
	}
	rec = requestJSON(env.handler, http.MethodDelete, fmt.Sprintf("/api/titles/%d?delete_files=true", title2.ID), "")
	if rec.Code != http.StatusOK {
		t.Fatalf("delete title = %d (%s)", rec.Code, rec.Body.String())
	}
	del := decodeBody[DeleteTitleOut](t, rec)
	if !del.Deleted || del.FilesDeleted != 1 {
		t.Errorf("delete title = %+v, want deleted/1 file", del)
	}
	if _, err := env.queries.GetTitle(ctx, title2.ID); err == nil {
		t.Error("title row still exists")
	}
	if _, err := os.Stat(file2); !os.IsNotExist(err) {
		t.Error("title library file not deleted")
	}
	// Unknown title delete -> 404.
	rec = requestJSON(env.handler, http.MethodDelete, "/api/titles/9999", "")
	if rec.Code != http.StatusNotFound {
		t.Errorf("unknown delete = %d, want 404", rec.Code)
	}
}

func TestMatchEnrichAndPosterFallback(t *testing.T) {
	t.Parallel()
	rt := roundTripperFunc(func(r *http.Request) (*http.Response, error) {
		response := func(body string) *http.Response {
			return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body))}
		}
		switch {
		case strings.Contains(r.URL.Path, "/posts"):
			return response(`{"posts":[{"id":777,"name":"Match Show","year":"2024","type":"series","image":"poster-777.jpg"}]}`), nil
		case strings.Contains(r.URL.Path, "/uploads/"):
			// Valid 1x1 JPEG: poster existence checks decode the
			// file header, so fixture bytes must be a real image.
			var buf bytes.Buffer
			img := image.NewRGBA(image.Rect(0, 0, 1, 1))
			img.Set(0, 0, color.White)
			_ = jpeg.Encode(&buf, img, nil)
			return response(buf.String()), nil
		default:
			return &http.Response{StatusCode: 404, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(""))}, nil
		}
	})
	root := t.TempDir()
	cfg := &config.Config{
		ConfigDir: filepath.Join(root, "config"), StateDir: filepath.Join(root, "state"),
		LibraryPath: filepath.Join(root, "library"), Port: 18765,
	}
	if err := os.MkdirAll(cfg.LibraryPath, 0o755); err != nil {
		t.Fatal(err)
	}
	sqldb, err := db.Open(context.Background(), filepath.Join(t.TempDir(), "parity.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sqldb.Close() })
	queries := sqlc.New(sqldb)
	worker := downloads.NewWorker(cfg, queries, &stubEngine{}, downloads.Options{
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), DB: sqldb,
	})
	t.Cleanup(func() { _ = worker.Stop(context.Background()) })
	scraperClient := &scraper.Client{HTTP: &http.Client{Transport: rt}}
	srv := NewServer(Deps{
		Port: 18765, Config: cfg, Queries: queries, Worker: worker, DB: sqldb,
		Scraper: scraperClient,
		Logger:  slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	handler := srv.Handler(fstest.MapFS{"index.html": {Data: []byte("x")}})
	ctx := context.Background()
	title, _ := envSeedTV(t, queries, "Match Show")

	// Match applies the candidate's ids + identity.
	rec := requestJSON(handler, http.MethodPost, fmt.Sprintf("/api/titles/%d/match", title.ID),
		`{"candidate":{"external_source":"tvmaze","external_id":1871,"name":"Match Show Canonical","year":2025,"genres":["Drama"]}}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("match = %d (%s)", rec.Code, rec.Body.String())
	}
	matched, _ := queries.GetTitle(ctx, title.ID)
	if !matched.TvmazeID.Valid || matched.TvmazeID.Int64 != 1871 || matched.Name != "Match Show Canonical" || !matched.Year.Valid || matched.Year.Int64 != 2025 {
		t.Errorf("matched title = %+v", matched)
	}
	// Collision: another title already holding that TVmaze id -> 409.
	other, _ := envSeedTV(t, queries, "Other Show")
	if _, err := sqldb.ExecContext(ctx, `UPDATE titles SET tvmaze_id=1871 WHERE id=?`, other.ID); err != nil {
		t.Fatal(err)
	}
	// Clear the matched title's own id: re-matching to an id held by
	// ANOTHER title is what the collision guard rejects.
	if _, err := sqldb.ExecContext(ctx, `UPDATE titles SET tvmaze_id=NULL WHERE id=?`, title.ID); err != nil {
		t.Fatal(err)
	}
	rec = requestJSON(handler, http.MethodPost, fmt.Sprintf("/api/titles/%d/match", title.ID),
		`{"candidate":{"external_source":"tvmaze","external_id":1871,"name":"X"}}`)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "already in your library as Other Show") {
		t.Errorf("collision = %d (%s), want 409", rec.Code, rec.Body.String())
	}

	// Enrich: no TVmaze match -> 409; complete metadata -> already_complete.
	noMatch, _ := envSeedTV(t, queries, "No Match")
	rec = requestJSON(handler, http.MethodPost, fmt.Sprintf("/api/titles/%d/enrich", noMatch.ID), "")
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "title has no TVmaze match yet") {
		t.Errorf("enrich no match = %d (%s)", rec.Code, rec.Body.String())
	}

	// Poster fallback: exact post match -> image written + relpath set.
	posterTitle, posterEp := envSeedTV(t, queries, "Match Show")
	_ = posterEp
	rec = requestJSON(handler, http.MethodPost, fmt.Sprintf("/api/titles/%d/poster-fallback", posterTitle.ID), "")
	if rec.Code != http.StatusOK {
		t.Fatalf("poster-fallback = %d (%s)", rec.Code, rec.Body.String())
	}
	poster := decodeBody[PosterFallbackOut](t, rec)
	if poster.PosterRelpath == nil || *poster.PosterRelpath != "data/posters/circleftp-777.jpg" {
		t.Errorf("poster = %+v", poster)
	}
	if poster.SourcePostID == nil || *poster.SourcePostID != 777 {
		t.Errorf("source post = %v, want 777", poster.SourcePostID)
	}
	if _, err := os.Stat(filepath.Join(cfg.PostersDir(), "circleftp-777.jpg")); err != nil {
		t.Errorf("poster file not written: %v", err)
	}
	// Already-set poster: returned unchanged, source null, no upstream call.
	rec = requestJSON(handler, http.MethodPost, fmt.Sprintf("/api/titles/%d/poster-fallback", posterTitle.ID), "")
	poster = decodeBody[PosterFallbackOut](t, rec)
	if poster.PosterRelpath == nil || poster.SourcePostID != nil {
		t.Errorf("second poster-fallback = %+v, want unchanged relpath + null source", poster)
	}
	// Relpath set but file deleted: fallback heals instead of
	// returning the stale relpath.
	if err := os.Remove(filepath.Join(cfg.PostersDir(), "circleftp-777.jpg")); err != nil {
		t.Fatal(err)
	}
	rec = requestJSON(handler, http.MethodPost, fmt.Sprintf("/api/titles/%d/poster-fallback", posterTitle.ID), "")
	poster = decodeBody[PosterFallbackOut](t, rec)
	if poster.PosterRelpath == nil || *poster.PosterRelpath != "data/posters/circleftp-777.jpg" || poster.SourcePostID == nil || *poster.SourcePostID != 777 {
		t.Errorf("healing poster-fallback = %+v, want re-fetched circleftp-777", poster)
	}
	if _, err := os.Stat(filepath.Join(cfg.PostersDir(), "circleftp-777.jpg")); err != nil {
		t.Errorf("healed poster file not rewritten: %v", err)
	}
}

func envSeedTV(t *testing.T, queries *sqlc.Queries, name string) (sqlc.Title, sqlc.Episode) {
	t.Helper()
	ctx := context.Background()
	title, err := queries.InsertTitle(ctx, sqlc.InsertTitleParams{Kind: "tv", Name: name, Genres: `[]`})
	if err != nil {
		t.Fatal(err)
	}
	ep, err := queries.InsertEpisode(ctx, sqlc.InsertEpisodeParams{
		TitleID: title.ID, SeasonNumber: sql.NullInt64{Int64: 1, Valid: true},
		Number: sql.NullInt64{Int64: 1, Valid: true},
		Name:   sql.NullString{String: "Pilot", Valid: true},
		Status: "available",
	})
	if err != nil {
		t.Fatal(err)
	}
	return title, ep
}
