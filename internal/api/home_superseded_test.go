package api

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"github.com/zaheen4/circleflix/internal/db/sqlc"
	"github.com/zaheen4/circleflix/internal/playback"
	"github.com/zaheen4/circleflix/internal/streaming"
)

func seedHomeEpisode(t *testing.T, env *playbackTestEnv, titleID, season, number int64, status string, progress int64, watched *time.Time) sqlc.Episode {
	t.Helper()
	ep, err := env.queries.InsertEpisode(context.Background(), sqlc.InsertEpisodeParams{
		TitleID:      titleID,
		SeasonNumber: sql.NullInt64{Int64: season, Valid: true},
		Number:       sql.NullInt64{Int64: number, Valid: true},
		Filename:     sql.NullString{String: "ep.mkv", Valid: true},
		Status:       status, ProgressSeconds: progress,
		RuntimeSeconds: sql.NullInt64{Int64: 3600, Valid: true},
	})
	if err != nil {
		t.Fatal(err)
	}
	if watched != nil {
		if _, err := env.db.ExecContext(context.Background(), `UPDATE episodes SET watched_at=? WHERE id=?`, *watched, ep.ID); err != nil {
			t.Fatal(err)
		}
		ep, _ = env.queries.GetEpisode(context.Background(), ep.ID)
	}
	return ep
}

// Superseded copies are hidden duplicates: Continue Watching must
// compute next/all-watched from primary rows only.
func TestHomePayloadIgnoresSupersededCopies(t *testing.T) {
	t.Parallel()
	env := newPlaybackEnv(t, playback.Options{}, streaming.Options{MaxBytes: 1 << 30})
	ctx := context.Background()
	title, err := env.queries.InsertTitle(ctx, sqlc.InsertTitleParams{Kind: "tv", Name: "Show", Genres: `["Drama"]`})
	if err != nil {
		t.Fatal(err)
	}
	watched := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	seedHomeEpisode(t, env, title.ID, 1, 1, "downloaded", 3600, &watched) // primary S1E1 watched
	seedHomeEpisode(t, env, title.ID, 1, 1, "superseded", 0, nil)         // hidden S1E1 copy, unwatched
	next := seedHomeEpisode(t, env, title.ID, 1, 2, "available", 0, nil)  // primary S1E2 unwatched

	out, err := env.server.homePayload(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(out.ContinueWatching) != 1 {
		t.Fatalf("continue_watching = %d entries, want 1 (%+v)", len(out.ContinueWatching), out.ContinueWatching)
	}
	if got := out.ContinueWatching[0].Episode.ID; got != next.ID {
		t.Errorf("next episode = %d, want S1E2 primary %d (superseded S1E1 copy must not surface)", got, next.ID)
	}
}

func TestHomePayloadAllWatchedSuppressedDespiteSupersededCopy(t *testing.T) {
	t.Parallel()
	env := newPlaybackEnv(t, playback.Options{}, streaming.Options{MaxBytes: 1 << 30})
	ctx := context.Background()
	title, err := env.queries.InsertTitle(ctx, sqlc.InsertTitleParams{Kind: "tv", Name: "Done Show", Genres: `["Drama"]`})
	if err != nil {
		t.Fatal(err)
	}
	watched := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	seedHomeEpisode(t, env, title.ID, 1, 1, "downloaded", 3600, &watched)
	seedHomeEpisode(t, env, title.ID, 1, 1, "superseded", 0, nil)

	out, err := env.server.homePayload(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range out.ContinueWatching {
		if entry.Title.ID == title.ID {
			t.Errorf("fully-watched title appeared in continue_watching via superseded copy: %+v", entry)
		}
	}
}
