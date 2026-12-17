package api

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/zaheen4/circleflix/internal/db/sqlc"
	"github.com/zaheen4/circleflix/internal/playback"
	"github.com/zaheen4/circleflix/internal/streaming"
)

func (e *playbackTestEnv) seedCopyEpisode(t *testing.T, titleID int64, season, number int64, progress int64, status string) sqlc.Episode {
	t.Helper()
	ep, err := e.queries.InsertEpisode(context.Background(), sqlc.InsertEpisodeParams{
		TitleID:         titleID,
		SeasonNumber:    sql.NullInt64{Int64: season, Valid: true},
		Number:          sql.NullInt64{Int64: number, Valid: true},
		Filename:        sql.NullString{String: fmt.Sprintf("copy-%d.mkv", number), Valid: true},
		ProgressSeconds: progress,
		Status:          status,
	})
	if err != nil {
		t.Fatal(err)
	}
	return ep
}

func TestMakePrimaryTransfersAndHidesSiblings(t *testing.T) {
	t.Parallel()
	env := newPlaybackEnv(t, playback.Options{}, streaming.Options{MaxBytes: 1 << 30})
	ctx := context.Background()
	title, err := env.queries.InsertTitle(ctx, sqlc.InsertTitleParams{Kind: "tv", Name: "Show", Genres: `["Drama"]`})
	if err != nil {
		t.Fatal(err)
	}
	ep1 := env.seedCopyEpisode(t, title.ID, 1, 1, 100, "downloaded")
	ep2 := env.seedCopyEpisode(t, title.ID, 1, 1, 900, "downloaded")
	ep3 := env.seedCopyEpisode(t, title.ID, 1, 1, 300, "downloaded")
	other := env.seedCopyEpisode(t, title.ID, 1, 2, 50, "downloaded")
	watchedAt := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	if _, err := env.db.ExecContext(ctx, `UPDATE episodes SET watched_at=? WHERE id=?`, watchedAt, ep3.ID); err != nil {
		t.Fatal(err)
	}

	rec := doPlayback(env.handler, http.MethodPost, fmt.Sprintf("/api/episodes/%d/make-primary", ep2.ID), "", loopbackAddr)
	if rec.Code != http.StatusOK {
		t.Fatalf("make-primary = %d (%s), want 200", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if !strings.Contains(body, `"progress_seconds":900`) {
		t.Errorf("primary progress not transferred (max): %s", body)
	}
	if !strings.Contains(body, `"watched_at":"2026-01-02T03:04:05`) {
		t.Errorf("primary watched_at not transferred (earliest): %s", body)
	}

	for _, sib := range []sqlc.Episode{ep1, ep3} {
		got, err := env.queries.GetEpisode(ctx, sib.ID)
		if err != nil {
			t.Fatal(err)
		}
		if got.Status != "superseded" || got.ProgressSeconds != 0 || got.WatchedAt.Valid {
			t.Errorf("episode %d after make-primary = status %q progress %d watched %v, want superseded/0/cleared",
				sib.ID, got.Status, got.ProgressSeconds, got.WatchedAt.Valid)
		}
	}
	gotOther, err := env.queries.GetEpisode(ctx, other.ID)
	if err != nil {
		t.Fatal(err)
	}
	if gotOther.Status != "downloaded" || gotOther.ProgressSeconds != 50 {
		t.Errorf("different-number episode touched: %+v", gotOther)
	}

	// Title detail hides superseded copies entirely.
	rec = doPlayback(env.handler, http.MethodGet, fmt.Sprintf("/api/titles/%d", title.ID), "", loopbackAddr)
	if rec.Code != http.StatusOK {
		t.Fatalf("title detail = %d (%s)", rec.Code, rec.Body.String())
	}
	detail := rec.Body.String()
	// Episode ids appear as "id":N in the episodes array.
	for _, sib := range []sqlc.Episode{ep1, ep3} {
		if strings.Contains(detail, fmt.Sprintf(`"id":%d,"title_id"`, sib.ID)) {
			t.Errorf("title detail still lists superseded episode %d: %s", sib.ID, detail)
		}
	}
	if !strings.Contains(detail, fmt.Sprintf(`"id":%d,"title_id"`, ep2.ID)) {
		t.Errorf("title detail missing primary episode %d: %s", ep2.ID, detail)
	}

	// Idempotent: promoting the same copy again is a no-op success.
	rec = doPlayback(env.handler, http.MethodPost, fmt.Sprintf("/api/episodes/%d/make-primary", ep2.ID), "", loopbackAddr)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"progress_seconds":900`) {
		t.Errorf("make-primary again = %d (%s), want 200 with progress kept", rec.Code, rec.Body.String())
	}

	// Promoting a superseded copy back restores it and re-transfers.
	rec = doPlayback(env.handler, http.MethodPost, fmt.Sprintf("/api/episodes/%d/make-primary", ep1.ID), "", loopbackAddr)
	if rec.Code != http.StatusOK {
		t.Fatalf("promote-back = %d (%s), want 200", rec.Code, rec.Body.String())
	}
	got1, err := env.queries.GetEpisode(ctx, ep1.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got1.Status == "superseded" {
		t.Errorf("promoted-back episode still superseded: %+v", got1)
	}
	if got1.ProgressSeconds != 900 {
		t.Errorf("promoted-back progress = %d, want 900 transferred from former primary", got1.ProgressSeconds)
	}
	got2, err := env.queries.GetEpisode(ctx, ep2.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got2.Status != "superseded" {
		t.Errorf("former primary after promote-back = %q, want superseded", got2.Status)
	}

	// Unknown episode 404s.
	rec = doPlayback(env.handler, http.MethodPost, "/api/episodes/999999/make-primary", "", loopbackAddr)
	if rec.Code != http.StatusNotFound {
		t.Errorf("make-primary unknown = %d, want 404", rec.Code)
	}
}

func TestMakePrimaryMovieCopies(t *testing.T) {
	t.Parallel()
	env := newPlaybackEnv(t, playback.Options{}, streaming.Options{MaxBytes: 1 << 30})
	ctx := context.Background()
	title, err := env.queries.InsertTitle(ctx, sqlc.InsertTitleParams{Kind: "movie", Name: "Film", Genres: `[]`})
	if err != nil {
		t.Fatal(err)
	}
	// Movie copies carry sequential crafted numbers; kind=movie makes
	// every sibling a copy regardless of number.
	ep1 := env.seedCopyEpisode(t, title.ID, 1, 1, 10, "downloaded")
	ep2 := env.seedCopyEpisode(t, title.ID, 1, 2, 20, "downloaded")

	rec := doPlayback(env.handler, http.MethodPost, fmt.Sprintf("/api/episodes/%d/make-primary", ep2.ID), "", loopbackAddr)
	if rec.Code != http.StatusOK {
		t.Fatalf("movie make-primary = %d (%s), want 200", rec.Code, rec.Body.String())
	}
	got1, err := env.queries.GetEpisode(ctx, ep1.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got1.Status != "superseded" {
		t.Errorf("movie sibling = %q, want superseded", got1.Status)
	}
}

func TestDedupeMovieEpisodes(t *testing.T) {
	t.Parallel()
	sz := func(n int64) *int64 { return &n }
	mk := func(name string, size *int64) PreviewEpisodeOut {
		return PreviewEpisodeOut{Filename: name, FileURL: "http://x/" + name, SizeBytes: size}
	}
	folder := func(url string, eps ...PreviewEpisodeOut) selectedFolder {
		return selectedFolder{folder: PreviewFolderOut{BaseURL: url}, episodes: eps}
	}

	// Largest file wins across folders; only its folder survives.
	out := dedupeMovieEpisodes([]selectedFolder{
		folder("a", mk("small.mkv", sz(100))),
		folder("b", mk("big.mkv", sz(900)), mk("mid.mkv", sz(500))),
	})
	if len(out) != 1 || len(out[0].episodes) != 1 || out[0].episodes[0].Filename != "big.mkv" || out[0].folder.BaseURL != "b" {
		t.Fatalf("dedupe = %+v, want only b/big.mkv", out)
	}
	// Nil sizes are smallest; ties keep the first.
	out = dedupeMovieEpisodes([]selectedFolder{
		folder("a", mk("nil.mkv", nil), mk("first.mkv", sz(10))),
		folder("b", mk("second.mkv", sz(10))),
	})
	if len(out) != 1 || out[0].episodes[0].Filename != "first.mkv" {
		t.Fatalf("tie/nil dedupe = %+v, want a/first.mkv", out)
	}
	// No episodes at all: unchanged.
	in := []selectedFolder{folder("a")}
	if got := dedupeMovieEpisodes(in); len(got) != 1 || len(got[0].episodes) != 0 {
		t.Fatalf("empty dedupe = %+v, want unchanged", got)
	}
}
