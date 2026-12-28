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
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/zaheen4/circleflix/internal/config"
	"github.com/zaheen4/circleflix/internal/db"
	"github.com/zaheen4/circleflix/internal/db/sqlc"
	"github.com/zaheen4/circleflix/internal/downloads"
	"github.com/zaheen4/circleflix/internal/playback"
	"github.com/zaheen4/circleflix/internal/streaming"
)

type playbackTestEnv struct {
	root      string
	cfg       *config.Config
	db        *sql.DB
	queries   *sqlc.Queries
	worker    *downloads.Worker
	stub      *stubEngine
	handler   http.Handler
	server    *Server
	spawnArgv [][]string
}

var _ = fmt.Sprintf

func newPlaybackEnv(t *testing.T, playbackOpts playback.Options, streamOpts streaming.Options) *playbackTestEnv {
	t.Helper()
	root := t.TempDir()
	cfg := &config.Config{
		ConfigDir:              filepath.Join(root, "config"),
		StateDir:               filepath.Join(root, "state"),
		LibraryPath:            filepath.Join(root, "library"),
		Port:                   18765,
		PlayerMode:             "vlc",
		PauseOnLowBattery:      false,
		MaxConcurrentDownloads: 1,
		MaxConnectionsPerFile:  8,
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
	stub := &stubEngine{}
	worker := downloads.NewWorker(cfg, queries, stub, downloads.Options{
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		DB:     sqldb,
	})
	t.Cleanup(func() { _ = worker.Stop(context.Background()) })
	env := &playbackTestEnv{root: root, cfg: cfg, db: sqldb, queries: queries, worker: worker, stub: stub}
	if playbackOpts.Spawn == nil {
		playbackOpts.Spawn = func(argv []string) (playback.Process, error) {
			env.spawnArgv = append(env.spawnArgv, append([]string{}, argv...))
			return &fakePlayerProc{release: make(chan struct{})}, nil
		}
	}
	if playbackOpts.PollInterval == 0 {
		playbackOpts.PollInterval = 2 * time.Millisecond
	}
	if playbackOpts.TerminateTimeout == 0 {
		playbackOpts.TerminateTimeout = time.Second
	}
	if playbackOpts.Logger == nil {
		playbackOpts.Logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	if playbackOpts.DB == nil {
		playbackOpts.DB = sqldb
	}
	if playbackOpts.Probes.Which == nil {
		playbackOpts.Probes.Which = func(name string) (string, error) {
			switch name {
			case "vlc":
				return "/usr/bin/vlc", nil
			case "mpv":
				return "/usr/bin/mpv", nil
			default:
				return "", fmt.Errorf("not found: %s", name)
			}
		}
	}
	if playbackOpts.Probes.Exists == nil {
		playbackOpts.Probes.Exists = func(string) bool { return false }
	}
	if playbackOpts.Probes.MimeQuery == nil {
		playbackOpts.Probes.MimeQuery = func(string) string { return "" }
	}
	if playbackOpts.Probes.EnvLookup == nil {
		playbackOpts.Probes.EnvLookup = func(string) (string, bool) { return "", false }
	}
	service := playback.NewService(cfg, queries, playbackOpts)
	t.Cleanup(func() { _ = service.Shutdown(context.Background()) })
	if streamOpts.CacheDir == "" {
		streamOpts.CacheDir = filepath.Join(root, "state", "stream-cache")
	}
	if streamOpts.Logger == nil {
		streamOpts.Logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	manager := streaming.NewManager(streamOpts)
	t.Cleanup(func() { manager.Shutdown(context.Background()) })
	srv := NewServer(Deps{
		Port: 18765, Config: cfg, Queries: queries, Worker: worker,
		Playback: service, StreamCache: manager, DB: sqldb,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	env.server = srv
	env.handler = srv.Handler(fstest.MapFS{"index.html": {Data: []byte("x")}})
	return env
}

type fakePlayerProc struct {
	release chan struct{}
	once    sync.Once
}

func (p *fakePlayerProc) Pid() int         { return 0 }
func (p *fakePlayerProc) Terminate() error { p.finish(); return nil }
func (p *fakePlayerProc) Kill() error      { p.finish(); return nil }
func (p *fakePlayerProc) Wait() error      { <-p.release; return nil }
func (p *fakePlayerProc) Exited() bool {
	select {
	case <-p.release:
		return true
	default:
		return false
	}
}
func (p *fakePlayerProc) finish() {
	p.once.Do(func() { close(p.release) })
}

func jsonUnmarshal(data []byte, v any) error { return json.Unmarshal(data, v) }

func doPlayback(handler http.Handler, method, path, body, remoteAddr string) *httptest.ResponseRecorder {
	var reader io.Reader
	if body != "" {
		reader = strings.NewReader(body)
	}
	req := loopbackRequest(method, path, reader)
	req.RemoteAddr = remoteAddr
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

const loopbackAddr = "127.0.0.1:1234"
const externalAddr = "203.0.113.9:1234"

func (e *playbackTestEnv) seedEpisodeFile(t *testing.T, epStatus string) (sqlc.Title, sqlc.Episode, string) {
	t.Helper()
	ctx := context.Background()
	title, err := e.queries.InsertTitle(ctx, sqlc.InsertTitleParams{Kind: "tv", Name: "Show", Genres: `["Drama"]`})
	if err != nil {
		t.Fatal(err)
	}
	ep, err := e.queries.InsertEpisode(ctx, sqlc.InsertEpisodeParams{
		TitleID: title.ID, SeasonNumber: sql.NullInt64{Int64: 1, Valid: true},
		Number:          sql.NullInt64{Int64: 1, Valid: true},
		Name:            sql.NullString{String: "Pilot", Valid: true},
		Filename:        sql.NullString{String: "ep1.mkv", Valid: true},
		FileUrl:         sql.NullString{String: "http://ftp6.circleftp.net/FILE/ep1.mkv", Valid: true},
		SizeBytes:       sql.NullInt64{Int64: 100, Valid: true},
		ProgressSeconds: 100,
		RuntimeSeconds:  sql.NullInt64{Int64: 1000, Valid: true},
		Status:          epStatus,
	})
	if err != nil {
		t.Fatal(err)
	}
	mediaPath := filepath.Join(e.cfg.LibraryPath, "ep1.mkv")
	if err := os.WriteFile(mediaPath, []byte("fake-media"), 0o644); err != nil {
		t.Fatal(err)
	}
	job, err := e.worker.CreateJob(ctx, title, ep)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.db.ExecContext(ctx,
		`UPDATE download_jobs SET status='complete', dest_path=? WHERE id=?`, mediaPath, job.ID); err != nil {
		t.Fatal(err)
	}
	return title, ep, mediaPath
}

func TestPlaybackPlayGuards(t *testing.T) {
	t.Parallel()
	env := newPlaybackEnv(t, playback.Options{}, streaming.Options{})
	_, ep, _ := env.seedEpisodeFile(t, "downloaded")

	rec := doPlayback(env.handler, http.MethodPost, fmt.Sprintf("/api/episodes/%d/play", ep.ID), "", externalAddr)
	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "Open is only available from the host machine (localhost)") {
		t.Errorf("external play = %d (%s), want 403 localhost detail", rec.Code, rec.Body.String())
	}
	env.cfg.LAN = true
	defer func() { env.cfg.LAN = false }()
	rec = doPlayback(env.handler, http.MethodPost, fmt.Sprintf("/api/episodes/%d/play", ep.ID), "", loopbackAddr)
	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "Open is disabled in LAN mode") {
		t.Errorf("LAN play = %d (%s), want 403 LAN detail", rec.Code, rec.Body.String())
	}
}

func TestPlaybackPlayTrackedAndFallback(t *testing.T) {
	t.Parallel()
	env := newPlaybackEnv(t, playback.Options{
		VLCStatus: func(ctx context.Context, s *playback.Session) (playback.Position, error) {
			pos := 120.0
			dur := int64(1000)
			return playback.Position{Position: &pos, Duration: &dur}, nil
		},
	}, streaming.Options{})
	_, ep, _ := env.seedEpisodeFile(t, "downloaded")
	rec := doPlayback(env.handler, http.MethodPost, fmt.Sprintf("/api/episodes/%d/play", ep.ID), "", loopbackAddr)
	if rec.Code != http.StatusOK {
		t.Fatalf("play = %d (%s)", rec.Code, rec.Body.String())
	}
	out := decodeBody[PlayOut](t, rec)
	if out.Mode != "vlc" || out.ResumedFrom != 100 || out.AlreadyPlaying {
		t.Errorf("play out = %+v, want vlc resumed 100 not already playing", out)
	}
	if len(env.spawnArgv) != 1 {
		t.Fatalf("spawn calls = %d, want 1", len(env.spawnArgv))
	}
	// Repeating Play for the active episode returns already_playing and
	// does not spawn another player.
	rec = doPlayback(env.handler, http.MethodPost, fmt.Sprintf("/api/episodes/%d/play", ep.ID), "", loopbackAddr)
	if rec.Code != http.StatusOK {
		t.Fatalf("repeat play = %d (%s)", rec.Code, rec.Body.String())
	}
	repeat := decodeBody[PlayOut](t, rec)
	if !repeat.AlreadyPlaying || repeat.Mode != "vlc" || repeat.ResumedFrom != 100 {
		t.Errorf("repeat play out = %+v, want already_playing vlc resumed 100", repeat)
	}
	if len(env.spawnArgv) != 1 {
		t.Fatalf("spawn calls after repeat = %d, want 1", len(env.spawnArgv))
	}
	joined := strings.Join(env.spawnArgv[0], " ")
	if !strings.Contains(joined, "--start-time 100") {
		t.Errorf("vlc argv = %q, want --start-time 100", joined)
	}
	if active := env.server.deps.Playback.Active(); active == nil || active.EpisodeID != ep.ID {
		t.Errorf("active = %+v, want episode %d", active, ep.ID)
	}

	// Fallback mode (player=none) via a second env.
	env2 := newPlaybackEnv(t, playback.Options{}, streaming.Options{})
	env2.cfg.PlayerMode = "none"
	var fallbackPath string
	// Rebuild service with fallback seam through a fresh server is overkill;
	// exercise fallback through the service directly.
	svc := playback.NewService(env2.cfg, env2.queries, playback.Options{
		LaunchFallback: func(ctx context.Context, path string) error { fallbackPath = path; return nil },
		Logger:         slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	_, ep2, media2 := env2.seedEpisodeFile(t, "downloaded")
	res, err := svc.Play(context.Background(), ep2.ID, media2)
	if err != nil {
		t.Fatal(err)
	}
	if res.Mode != "fallback" || fallbackPath != media2 {
		t.Errorf("fallback = %+v path=%q", res, fallbackPath)
	}
}

func TestPlaybackProgressWatchedAndHook(t *testing.T) {
	t.Parallel()
	env := newPlaybackEnv(t, playback.Options{}, streaming.Options{})
	ctx := context.Background()
	title, ep, _ := env.seedEpisodeFile(t, "available")
	ep2, err := env.queries.InsertEpisode(ctx, sqlc.InsertEpisodeParams{
		TitleID: title.ID, SeasonNumber: sql.NullInt64{Int64: 1, Valid: true},
		Number:    sql.NullInt64{Int64: 2, Valid: true},
		Name:      sql.NullString{String: "Second", Valid: true},
		Filename:  sql.NullString{String: "ep2.mkv", Valid: true},
		FileUrl:   sql.NullString{String: "http://ftp6.circleftp.net/FILE/ep2.mkv", Valid: true},
		SizeBytes: sql.NullInt64{Int64: 100, Valid: true}, Status: "available",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := env.db.ExecContext(ctx, `UPDATE titles SET auto_download_next=1 WHERE id=?`, title.ID); err != nil {
		t.Fatal(err)
	}
	rec := doPlayback(env.handler, http.MethodPost, fmt.Sprintf("/api/episodes/%d/progress", ep.ID), `{"progress_seconds":42}`, loopbackAddr)
	if rec.Code != http.StatusOK {
		t.Fatalf("progress = %d (%s)", rec.Code, rec.Body.String())
	}
	if got := decodeBody[EpisodeOut](t, rec); got.ProgressSeconds != 42 {
		t.Errorf("progress out = %d, want 42", got.ProgressSeconds)
	}
	rec = doPlayback(env.handler, http.MethodPost, fmt.Sprintf("/api/episodes/%d/watched", ep.ID), `{"watched":true}`, loopbackAddr)
	if rec.Code != http.StatusOK {
		t.Fatalf("watched = %d (%s)", rec.Code, rec.Body.String())
	}
	gotEp, _ := env.queries.GetEpisode(ctx, ep.ID)
	if !gotEp.WatchedAt.Valid {
		t.Error("watched_at not set")
	}
	// Keep-next hook created a job for ep2 (worker not started: row only).
	jobs, _ := env.queries.ListJobsForEpisode(ctx, sql.NullInt64{Int64: ep2.ID, Valid: true})
	if len(jobs) != 1 {
		t.Errorf("auto-next jobs for ep2 = %d, want 1", len(jobs))
	}
	rec = doPlayback(env.handler, http.MethodPost, fmt.Sprintf("/api/episodes/%d/watched", ep.ID), `{"watched":false}`, loopbackAddr)
	if rec.Code != http.StatusOK {
		t.Fatalf("unwatched = %d (%s)", rec.Code, rec.Body.String())
	}
	gotEp, _ = env.queries.GetEpisode(ctx, ep.ID)
	if gotEp.WatchedAt.Valid {
		t.Error("watched_at not cleared")
	}
	rec = doPlayback(env.handler, http.MethodPost, "/api/episodes/9999/progress", `{"progress_seconds":1}`, loopbackAddr)
	if rec.Code != http.StatusNotFound {
		t.Errorf("progress unknown episode = %d, want 404", rec.Code)
	}
}

func makeMediaClip(t *testing.T, dir string) string {
	t.Helper()
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg not available")
	}
	srtPath := filepath.Join(dir, "in.srt")
	if err := os.WriteFile(srtPath, []byte("1\n00:00:00,100 --> 00:00:00,900\nHello forced sub\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dir, "clip.mkv")
	cmd := exec.Command(ffmpeg, "-y",
		"-f", "lavfi", "-i", "testsrc=duration=1:size=128x96:rate=5",
		"-f", "lavfi", "-i", "sine=frequency=440:duration=1",
		"-f", "srt", "-i", srtPath,
		"-map", "0:v", "-map", "1:a", "-map", "2:s",
		"-c:v", "libx264", "-c:a", "aac", "-c:s", "srt",
		"-metadata:s:s:0", "language=eng",
		"-metadata:s:s:0", "title=English forced test",
		out)
	if combined, err := cmd.CombinedOutput(); err != nil {
		t.Skipf("ffmpeg clip generation failed: %v\n%s", err, combined)
	}
	return out
}

func TestStreamingEndpointsEndToEnd(t *testing.T) {
	t.Parallel()
	env := newPlaybackEnv(t, playback.Options{}, streaming.Options{})
	clip := makeMediaClip(t, env.cfg.LibraryPath)
	ctx := context.Background()
	title, ep, _ := env.seedEpisodeFile(t, "downloaded")
	// Point the complete job at the real clip.
	if _, err := env.db.ExecContext(ctx, `UPDATE download_jobs SET dest_path=? WHERE episode_id=? AND status='complete'`, clip, ep.ID); err != nil {
		t.Fatal(err)
	}
	_ = title

	// Tracks guard.
	rec := doPlayback(env.handler, http.MethodGet, fmt.Sprintf("/api/playback/%d/tracks", ep.ID), "", externalAddr)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("external tracks = %d (%s), want 403", rec.Code, rec.Body.String())
	}
	rec = doPlayback(env.handler, http.MethodGet, fmt.Sprintf("/api/playback/%d/tracks", ep.ID), "", loopbackAddr)
	if rec.Code != http.StatusOK {
		t.Fatalf("tracks = %d (%s)", rec.Code, rec.Body.String())
	}
	tracks := decodeBody[TracksOut](t, rec)
	if len(tracks.Audio) != 1 || tracks.Audio[0].Codec != "aac" {
		t.Errorf("audio tracks = %+v", tracks.Audio)
	}
	if len(tracks.Subtitles) != 1 || tracks.Subtitles[0].Convertible == nil || !*tracks.Subtitles[0].Convertible {
		t.Errorf("subtitles = %+v", tracks.Subtitles)
	}
	if tracks.VideoCodec == nil || *tracks.VideoCodec != "h264" || tracks.Container == nil || *tracks.Container != "mkv" {
		t.Errorf("video/container = %v/%v", tracks.VideoCodec, tracks.Container)
	}
	subIndex := tracks.Subtitles[0].Index

	// Invalid audio -> 422.
	rec = doPlayback(env.handler, http.MethodGet, fmt.Sprintf("/api/playback/%d/stream.mp4?audio=9999", ep.ID), "", loopbackAddr)
	if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "Audio track 9999 not found") {
		t.Errorf("invalid audio = %d (%s), want 422", rec.Code, rec.Body.String())
	}

	// Prepare -> done, then stream with Range.
	rec = doPlayback(env.handler, http.MethodPost, fmt.Sprintf("/api/playback/%d/prepare", ep.ID), "", loopbackAddr)
	if rec.Code != http.StatusOK {
		t.Fatalf("prepare = %d (%s)", rec.Code, rec.Body.String())
	}
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		rec = doPlayback(env.handler, http.MethodGet, fmt.Sprintf("/api/playback/%d/prepare-status", ep.ID), "", loopbackAddr)
		var st map[string]any
		_ = jsonUnmarshal(rec.Body.Bytes(), &st)
		if st["state"] == "done" {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	rec = doPlayback(env.handler, http.MethodGet, fmt.Sprintf("/api/playback/%d/prepare-status", ep.ID), "", loopbackAddr)
	if !strings.Contains(rec.Body.String(), `"state":"done"`) {
		t.Fatalf("prepare-status after poll = %d (%s), want done", rec.Code, rec.Body.String())
	}

	req := loopbackRequest(http.MethodGet, fmt.Sprintf("/api/playback/%d/stream.mp4", ep.ID), nil)
	req.RemoteAddr = loopbackAddr
	req.Header.Set("Range", "bytes=0-99")
	streamRec := httptest.NewRecorder()
	env.handler.ServeHTTP(streamRec, req)
	if streamRec.Code != http.StatusPartialContent {
		t.Fatalf("range stream = %d (%s), want 206", streamRec.Code, streamRec.Body.String()[:min(100, streamRec.Body.Len())])
	}
	if cr := streamRec.Header().Get("Content-Range"); !strings.HasPrefix(cr, "bytes 0-99/") {
		t.Errorf("Content-Range = %q", cr)
	}

	// Subtitles.
	rec = doPlayback(env.handler, http.MethodGet, fmt.Sprintf("/api/playback/%d/subtitles/%d.vtt", ep.ID, subIndex), "", loopbackAddr)
	if rec.Code != http.StatusOK {
		t.Fatalf("subtitles = %d (%s)", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "WEBVTT") || !strings.Contains(rec.Body.String(), "Hello forced sub") {
		t.Errorf("vtt body = %q", rec.Body.String()[:min(120, rec.Body.Len())])
	}
	rec = doPlayback(env.handler, http.MethodGet, fmt.Sprintf("/api/playback/%d/subtitles/9999.vtt", ep.ID), "", loopbackAddr)
	if rec.Code != http.StatusUnprocessableEntity {
		t.Errorf("invalid subtitle track = %d (%s), want 422", rec.Code, rec.Body.String())
	}
}
