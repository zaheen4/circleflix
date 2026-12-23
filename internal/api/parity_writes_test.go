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
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/zaheen4/circleflix/internal/config"
	"github.com/zaheen4/circleflix/internal/db"
	"github.com/zaheen4/circleflix/internal/db/sqlc"
	"github.com/zaheen4/circleflix/internal/downloads"
	"github.com/zaheen4/circleflix/internal/playback"
)

type parityEnv struct {
	root    string
	cfg     *config.Config
	db      *sql.DB
	queries *sqlc.Queries
	worker  *downloads.Worker
	handler http.Handler
}

func newParityEnv(t *testing.T) *parityEnv {
	t.Helper()
	root := t.TempDir()
	cfg := &config.Config{
		ConfigDir:   filepath.Join(root, "config"),
		StateDir:    filepath.Join(root, "state"),
		LibraryPath: filepath.Join(root, "library"),
		Port:        18765,
		PlayerMode:  "auto",
		TMDBAPIKey:  "synthetic-key",
	}
	if err := os.MkdirAll(cfg.LibraryPath, 0o755); err != nil {
		t.Fatal(err)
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
	worker := downloads.NewWorker(cfg, queries, &stubEngine{}, downloads.Options{
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), DB: sqldb,
	})
	t.Cleanup(func() { _ = worker.Stop(context.Background()) })
	srv := NewServer(Deps{
		Port: 18765, Config: cfg, Queries: queries, Worker: worker, DB: sqldb,
		// Parity fixtures simulate a released build (never the dev
		// sentinel, which suppresses update checks entirely).
		AppVersion: "0.2.0",
		Logger:     slog.New(slog.NewTextHandler(io.Discard, nil)),
		DetectPlayer: func(mode, playerPath string) playback.Detected {
			if mode == "vlc" {
				return playback.Detected{Tracked: true, Binary: playbackStrp("/usr/bin/vlc"), Source: playbackStrp("path")}
			}
			return playback.Detected{}
		},
	})
	return &parityEnv{root: root, cfg: cfg, db: sqldb, queries: queries, worker: worker, handler: srv.Handler(fstest.MapFS{"index.html": {Data: []byte("x")}})}
}

func (e *parityEnv) seedTV(t *testing.T, titleName string) (sqlc.Title, sqlc.Episode) {
	t.Helper()
	ctx := context.Background()
	title, err := e.queries.InsertTitle(ctx, sqlc.InsertTitleParams{Kind: "tv", Name: titleName, Genres: `["Drama"]`})
	if err != nil {
		t.Fatal(err)
	}
	ep, err := e.queries.InsertEpisode(ctx, sqlc.InsertEpisodeParams{
		TitleID: title.ID, SeasonNumber: sql.NullInt64{Int64: 1, Valid: true},
		Number:   sql.NullInt64{Int64: 1, Valid: true},
		Name:     sql.NullString{String: "Pilot", Valid: true},
		Filename: sql.NullString{String: "ep1.mkv", Valid: true},
		Status:   "downloaded",
	})
	if err != nil {
		t.Fatal(err)
	}
	return title, ep
}

func requestJSON(handler http.Handler, method, path, body string) *httptest.ResponseRecorder {
	var reader io.Reader
	if body != "" {
		reader = strings.NewReader(body)
	}
	req := loopbackRequest(method, path, reader)
	req.Host = "127.0.0.1:18765"
	req.RemoteAddr = loopbackAddr
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func TestHomeShapeAndSuppression(t *testing.T) {
	t.Parallel()
	env := newParityEnv(t)
	ctx := context.Background()
	title, ep := env.seedTV(t, "Watched Show")
	watchedAt := time.Now().UTC()
	if _, err := env.db.ExecContext(ctx, `UPDATE episodes SET watched_at=? WHERE id=?`, watchedAt, ep.ID); err != nil {
		t.Fatal(err)
	}
	// Fully watched title: suppressed from continue_watching.
	rec := requestJSON(env.handler, http.MethodGet, "/api/home", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("home = %d (%s)", rec.Code, rec.Body.String())
	}
	home := decodeBody[HomeOut](t, rec)
	if home.ContinueWatching == nil || home.RecentlyAdded == nil {
		t.Fatalf("home arrays must be non-nil: %s", rec.Body.String())
	}
	if len(home.ContinueWatching) != 0 {
		t.Errorf("continue_watching = %d, want 0 (all watched suppressed)", len(home.ContinueWatching))
	}
	if len(home.RecentlyAdded) != 1 || home.RecentlyAdded[0].ID != title.ID {
		t.Errorf("recently_added = %+v, want the seeded title", home.RecentlyAdded)
	}
	// Started (progress > 0) with a next unwatched episode: listed.
	ep2, err := env.queries.InsertEpisode(ctx, sqlc.InsertEpisodeParams{
		TitleID: title.ID, SeasonNumber: sql.NullInt64{Int64: 1, Valid: true},
		Number:          sql.NullInt64{Int64: 2, Valid: true},
		Name:            sql.NullString{String: "Second", Valid: true},
		ProgressSeconds: 300, RuntimeSeconds: sql.NullInt64{Int64: 1200, Valid: true},
		Status: "downloaded",
	})
	if err != nil {
		t.Fatal(err)
	}
	rec = requestJSON(env.handler, http.MethodGet, "/api/home", "")
	home = decodeBody[HomeOut](t, rec)
	if len(home.ContinueWatching) != 1 {
		t.Fatalf("continue_watching = %d, want 1", len(home.ContinueWatching))
	}
	cw := home.ContinueWatching[0]
	if cw.Episode.ID != ep2.ID {
		t.Errorf("next episode = %d, want %d", cw.Episode.ID, ep2.ID)
	}
	if cw.RuntimeSeconds == nil || *cw.RuntimeSeconds != 1200 {
		t.Errorf("runtime = %v, want 1200", cw.RuntimeSeconds)
	}
	if cw.ProgressFraction == nil || *cw.ProgressFraction != 0.25 {
		t.Errorf("fraction = %v, want 0.25", cw.ProgressFraction)
	}
}

func TestPatchEpisodeRemap(t *testing.T) {
	t.Parallel()
	env := newParityEnv(t)
	ctx := context.Background()
	title, err := env.queries.InsertTitle(ctx, sqlc.InsertTitleParams{Kind: "tv", Name: "Show", Genres: `[]`})
	if err != nil {
		t.Fatal(err)
	}
	ep, err := env.queries.InsertEpisode(ctx, sqlc.InsertEpisodeParams{
		TitleID: title.ID, Name: sql.NullString{String: "unknown.mkv", Valid: true},
		Status: "unmatched",
	})
	if err != nil {
		t.Fatal(err)
	}
	rec := requestJSON(env.handler, http.MethodPatch, fmtPath("/api/episodes/%d", ep.ID), `{"season_number":2,"number":5}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("patch = %d (%s)", rec.Code, rec.Body.String())
	}
	out := decodeBody[EpisodeOut](t, rec)
	if out.SeasonNumber == nil || *out.SeasonNumber != 2 || out.Number == nil || *out.Number != 5 {
		t.Errorf("patched = %+v", out)
	}
	if out.Status != "available" {
		t.Errorf("status = %q, want available after full remap", out.Status)
	}
	if _, err := env.queries.GetSeasonByTitleNumber(ctx, sqlc.GetSeasonByTitleNumberParams{TitleID: title.ID, Number: 2}); err != nil {
		t.Errorf("season tab not created: %v", err)
	}
	// Unknown episode 404.
	rec = requestJSON(env.handler, http.MethodPatch, "/api/episodes/9999", `{"number":1}`)
	if rec.Code != http.StatusNotFound {
		t.Errorf("unknown episode = %d, want 404", rec.Code)
	}
}

func fmtPath(format string, id int64) string {
	return strings.Replace(format, "%d", strconvFormat(id), 1)
}

func strconvFormat(id int64) string {
	data, _ := json.Marshal(id)
	return string(data)
}

func TestPlayerTestEndpoint(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	brokenPath := filepath.Join(root, "broken-player")
	if err := os.WriteFile(brokenPath, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{ConfigDir: root, StateDir: root, LibraryPath: root, Port: 18765, PlayerMode: "auto"}
	srv := NewServer(Deps{
		Port: 18765, Config: cfg,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		DetectPlayer: func(mode, playerPath string) playback.Detected {
			if mode == "vlc" {
				return playback.Detected{Tracked: true, Binary: playbackStrp("/usr/bin/vlc")}
			}
			return playback.Detected{}
		},
		PlayerTestRunner: func(binary string) (string, string, int, error) {
			switch binary {
			case "/usr/bin/vlc":
				return "VLC media player 3.0.24 Vetinari\nmore lines", "", 0, nil
			case brokenPath:
				return "", "boom: cannot exec\nsecond", 5, nil
			default:
				return "", "", 0, nil
			}
		},
	})
	handler := srv.Handler(fstest.MapFS{"index.html": {Data: []byte("x")}})

	rec := requestJSON(handler, http.MethodPost, "/api/settings/player/test", `{"mode":"none"}`)
	out := decodeBody[PlayerTestOut](t, rec)
	if out.OK || out.Error == nil || !strings.Contains(*out.Error, "player is disabled") {
		t.Errorf("none = %+v", out)
	}
	rec = requestJSON(handler, http.MethodPost, "/api/settings/player/test", `{"mode":"vlc"}`)
	out = decodeBody[PlayerTestOut](t, rec)
	if !out.OK || out.VersionFirstLine == nil || *out.VersionFirstLine != "VLC media player 3.0.24 Vetinari" {
		t.Errorf("vlc = %+v", out)
	}
	rec = requestJSON(handler, http.MethodPost, "/api/settings/player/test",
		fmt.Sprintf(`{"mode":"auto","player_path":%q}`, brokenPath))
	out = decodeBody[PlayerTestOut](t, rec)
	if out.OK || out.Error == nil || !strings.Contains(*out.Error, "exited 5") || out.Detail == nil || !strings.Contains(*out.Detail, "boom") {
		t.Errorf("broken = %+v", out)
	}
	rec = requestJSON(handler, http.MethodPost, "/api/settings/player/test", `{"mode":"auto","player_path":"/definitely/missing"}`)
	out = decodeBody[PlayerTestOut](t, rec)
	if out.OK || out.Error == nil || !strings.Contains(*out.Error, "player binary not found") {
		t.Errorf("missing = %+v", out)
	}
	rec = requestJSON(handler, http.MethodPost, "/api/settings/player/test", `{"mode":"bogus"}`)
	out = decodeBody[PlayerTestOut](t, rec)
	if out.OK || out.Error == nil || !strings.Contains(*out.Error, "Invalid player mode") {
		t.Errorf("bogus = %+v", out)
	}
}

func TestPickLibraryFolderSeam(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	cfg := &config.Config{ConfigDir: root, StateDir: root, LibraryPath: root, Port: 18765}
	chosen := filepath.Join(root, "picked")
	srv := NewServer(Deps{
		Port: 18765, Config: cfg,
		Logger:     slog.New(slog.NewTextHandler(io.Discard, nil)),
		PickFolder: func(string) (*string, error) { return &chosen, nil },
	})
	handler := srv.Handler(fstest.MapFS{"index.html": {Data: []byte("x")}})
	rec := requestJSON(handler, http.MethodPost, "/api/settings/library/pick", "{}")
	out := decodeBody[PickFolderOut](t, rec)
	if out.Cancelled || out.Path == nil || *out.Path != chosen {
		t.Errorf("pick = %+v", out)
	}
	srv2 := NewServer(Deps{
		Port: 18765, Config: cfg,
		Logger:     slog.New(slog.NewTextHandler(io.Discard, nil)),
		PickFolder: func(string) (*string, error) { return nil, nil },
	})
	rec = requestJSON(srv2.Handler(fstest.MapFS{"index.html": {Data: []byte("x")}}), http.MethodPost, "/api/settings/library/pick", "{}")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"cancelled":true`) {
		t.Errorf("cancel = %d (%s)", rec.Code, rec.Body.String())
	}
}

func TestUpdateCheckNowPersistsAndDegrades(t *testing.T) {
	// Not parallel: overrides the package-level github bases.
	origAPI, origWeb := githubAPIBase, githubWebBase
	defer func() { githubAPIBase, githubWebBase = origAPI, origWeb }()
	webCalls := 0
	var server *httptest.Server
	server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/repos/") {
			// API fallback path: always fail in this test so the
			// redirect probe is what carries the success case and
			// the second check proves fallback failure surfaces.
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		webCalls++
		if webCalls > 1 {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.Header().Set("Location", server.URL+"/releases/tag/v9.9.9")
		w.WriteHeader(http.StatusFound)
	}))
	defer server.Close()
	githubAPIBase = server.URL
	githubWebBase = server.URL

	env := newParityEnv(t)
	rec := requestJSON(env.handler, http.MethodPost, "/api/settings/update-check/now", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("now = %d (%s)", rec.Code, rec.Body.String())
	}
	out := decodeBody[UpdateCheckOut](t, rec)
	if out.LatestVersion == nil || *out.LatestVersion != "9.9.9" || !out.UpdateAvailable {
		t.Errorf("now payload = %+v", out)
	}
	wantReleaseURL := server.URL + "/releases/tag/v9.9.9"
	if out.CheckedAt == nil || out.ReleaseURL == nil || *out.ReleaseURL != wantReleaseURL {
		t.Errorf("now payload checked_at/release_url = %+v, want release_url %s", out, wantReleaseURL)
	}
	if out.Error != nil {
		t.Errorf("now error = %v, want nil on success", out.Error)
	}
	data, err := os.ReadFile(env.cfg.UpdateCheckPath())
	if err != nil {
		t.Fatalf("state file not written: %v", err)
	}
	if !strings.Contains(string(data), "9.9.9") {
		t.Errorf("state = %s", data)
	}
	// Failure path: 500 from GitHub -> 200 payload with error, prior latest kept.
	rec = requestJSON(env.handler, http.MethodPost, "/api/settings/update-check/now", "")
	out = decodeBody[UpdateCheckOut](t, rec)
	if rec.Code != http.StatusOK || out.Error == nil || !strings.Contains(*out.Error, "Update check failed") {
		t.Errorf("failure payload = %d %+v", rec.Code, out)
	}
	if out.LatestVersion == nil || *out.LatestVersion != "9.9.9" {
		t.Errorf("failure latest = %v, want prior 9.9.9 kept", out.LatestVersion)
	}
}
