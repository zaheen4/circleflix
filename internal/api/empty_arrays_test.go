package api

import (
	"context"
	"fmt"

	"io"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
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
	"github.com/zaheen4/circleflix/internal/scraper"
	"github.com/zaheen4/circleflix/internal/streaming"
)

func TestEmptyListsEncodeAsArrays(t *testing.T) {
	t.Parallel()
	env := newDownloadsEnv(t, downloads.Options{})

	for _, path := range []string{"/api/titles", "/api/downloads"} {
		rec := doPlayback(env.handler, http.MethodGet, path, "", loopbackAddr)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s = %d (%s)", path, rec.Code, rec.Body.String())
		}
		if got := strings.TrimSpace(rec.Body.String()); got != "[]" {
			t.Errorf("%s body = %q, want [] (never null)", path, got)
		}
	}

	// Idle playback session: present-with-null session key.
	rec := doPlayback(env.handler, http.MethodGet, "/api/playback/active", "", loopbackAddr)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"session":null`) {
		t.Errorf("playback/active idle = %d (%s), want session:null", rec.Code, rec.Body.String())
	}

	// Title detail with no seasons/episodes/sources and empty genres.
	ctx := context.Background()
	title, err := env.queries.InsertTitle(ctx, sqlc.InsertTitleParams{Kind: "movie", Name: "Empty Movie", Genres: ""})
	if err != nil {
		t.Fatal(err)
	}
	rec = doPlayback(env.handler, http.MethodGet, fmt.Sprintf("/api/titles/%d", title.ID), "", loopbackAddr)
	if rec.Code != http.StatusOK {
		t.Fatalf("title detail = %d (%s)", rec.Code, rec.Body.String())
	}
	for _, want := range []string{`"genres":[]`, `"seasons":[]`, `"episodes":[]`, `"sources":[]`} {
		if !strings.Contains(rec.Body.String(), want) {
			t.Errorf("title detail missing %s: %s", want, rec.Body.String())
		}
	}
	if strings.Contains(rec.Body.String(), "null]") {
		t.Errorf("title detail contains a null array: %s", rec.Body.String())
	}
}

func TestTracksNoSubtitlesEncodesEmptyArray(t *testing.T) {
	t.Parallel()
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg not available")
	}
	env := newPlaybackEnv(t, playback.Options{}, streaming.Options{})
	libraryDir := filepath.Join(env.root, "library")
	if err := os.MkdirAll(libraryDir, 0o755); err != nil {
		t.Fatal(err)
	}
	clip := makeNativeClip(t, libraryDir, ffmpeg)
	ctx := context.Background()
	title, ep, _ := env.seedEpisodeFile(t, "downloaded")
	if _, err := env.db.ExecContext(ctx, `UPDATE download_jobs SET dest_path=? WHERE episode_id=? AND status='complete'`, clip, ep.ID); err != nil {
		t.Fatal(err)
	}
	_ = title
	rec := doPlayback(env.handler, http.MethodGet, fmt.Sprintf("/api/playback/%d/tracks", ep.ID), "", loopbackAddr)
	if rec.Code != http.StatusOK {
		t.Fatalf("tracks = %d (%s)", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"subtitles":[]`) {
		t.Errorf("tracks body missing empty subtitles array: %s", rec.Body.String())
	}
}

func makeNativeClip(t *testing.T, dir, ffmpeg string) string {
	t.Helper()
	out := filepath.Join(dir, "native.mp4")
	cmd := exec.Command(ffmpeg, "-y",
		"-f", "lavfi", "-i", "testsrc=duration=1:size=128x96:rate=5",
		"-f", "lavfi", "-i", "sine=frequency=440:duration=1",
		"-map", "0:v", "-map", "1:a",
		"-c:v", "libx264", "-c:a", "aac", out)
	if combined, err := cmd.CombinedOutput(); err != nil {
		t.Skipf("ffmpeg native clip failed: %v\n%s", err, combined)
	}
	return out
}

type roundTripperFunc func(*http.Request) (*http.Response, error)

func (f roundTripperFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestFolderListEmptyEncodesEmptyArray(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	cfg := &config.Config{
		ConfigDir:   filepath.Join(root, "config"),
		StateDir:    filepath.Join(root, "state"),
		LibraryPath: filepath.Join(root, "library"),
		Port:        18765,
		PlayerMode:  "auto",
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
	listing := `<html><body><table><tr><td><a href="../">Parent Directory</a></td><td>-</td><td>-</td></tr></table></body></html>`
	scraperClient := &scraper.Client{
		HTTP: &http.Client{
			Transport: roundTripperFunc(func(r *http.Request) (*http.Response, error) {
				return &http.Response{
					StatusCode: 200,
					Header:     http.Header{},
					Body:       io.NopCloser(strings.NewReader(listing)),
				}, nil
			}),
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
		RetryDelay: time.Millisecond,
	}
	srv := NewServer(Deps{
		Port: 18765, Config: cfg, Queries: sqlc.New(sqldb), Scraper: scraperClient,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	handler := srv.Handler(fstest.MapFS{"index.html": {Data: []byte("x")}})
	rec := doPlayback(handler, http.MethodGet, "/api/sources/list?url=http://ftp6.circleftp.net/FILE/Empty/", "", loopbackAddr)
	if rec.Code != http.StatusOK {
		t.Fatalf("folder list = %d (%s)", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"entries":[]`) {
		t.Errorf("folder list body = %s, want entries:[]", rec.Body.String())
	}
}
