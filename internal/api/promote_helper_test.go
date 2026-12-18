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

func TestPromoteEpisodeCopyOntoInsertedRow(t *testing.T) {
	t.Parallel()
	env := newPlaybackEnv(t, playback.Options{}, streaming.Options{MaxBytes: 1 << 30})
	ctx := context.Background()
	title, err := env.queries.InsertTitle(ctx, sqlc.InsertTitleParams{Kind: "tv", Name: "Show", Genres: `["Drama"]`})
	if err != nil {
		t.Fatal(err)
	}
	sib1 := env.seedCopyEpisode(t, title.ID, 1, 1, 100, "downloaded")
	sib2 := env.seedCopyEpisode(t, title.ID, 1, 1, 900, "downloaded")
	sib3 := env.seedCopyEpisode(t, title.ID, 1, 1, 300, "downloaded")
	t1 := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	t2 := t1.Add(48 * time.Hour)
	for id, w := range map[int64]time.Time{sib1.ID: t2, sib3.ID: t1} {
		if _, err := env.db.ExecContext(ctx, `UPDATE episodes SET watched_at=? WHERE id=?`, w, id); err != nil {
			t.Fatal(err)
		}
	}
	fresh := env.seedCopyEpisode(t, title.ID, 1, 1, 0, "available")
	// Re-load siblings so their in-memory structs carry the watched_at
	// values written above.
	reload := func(ep sqlc.Episode) sqlc.Episode {
		cur, err := env.queries.GetEpisode(ctx, ep.ID)
		if err != nil {
			t.Fatal(err)
		}
		return cur
	}
	sib1, sib2, sib3 = reload(sib1), reload(sib2), reload(sib3)

	transferred, err := promoteEpisodeCopy(ctx, env.queries, fresh, []sqlc.Episode{sib1, sib2, sib3})
	if err != nil {
		t.Fatal(err)
	}
	if !transferred {
		t.Error("watchedTransferred = false, want true")
	}
	got, err := env.queries.GetEpisode(ctx, fresh.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.ProgressSeconds != 900 {
		t.Errorf("fresh progress = %d, want 900 (max)", got.ProgressSeconds)
	}
	if !got.WatchedAt.Valid || !got.WatchedAt.Time.Equal(t1) {
		t.Errorf("fresh watched_at = %v, want %v (earliest)", got.WatchedAt, t1)
	}
	if got.Status != "available" {
		t.Errorf("fresh status = %s, want available (inserted rows untouched)", got.Status)
	}
	for _, sib := range []sqlc.Episode{sib1, sib2, sib3} {
		cur, err := env.queries.GetEpisode(ctx, sib.ID)
		if err != nil {
			t.Fatal(err)
		}
		if cur.Status != "superseded" || cur.ProgressSeconds != 0 || cur.WatchedAt.Valid {
			t.Errorf("sibling %d = status %s progress %d watched %v, want superseded/0/null",
				sib.ID, cur.Status, cur.ProgressSeconds, cur.WatchedAt)
		}
	}
}

func TestCancelNonTerminalEpisodeJobs(t *testing.T) {
	t.Parallel()
	env := newPlaybackEnv(t, playback.Options{}, streaming.Options{MaxBytes: 1 << 30})
	ctx := context.Background()
	title, err := env.queries.InsertTitle(ctx, sqlc.InsertTitleParams{Kind: "tv", Name: "Show", Genres: `["Drama"]`})
	if err != nil {
		t.Fatal(err)
	}
	ep := env.seedCopyEpisode(t, title.ID, 1, 1, 0, "queued")
	var jobIDs []int64
	for _, status := range []string{"queued", "paused"} {
		job, err := env.queries.InsertDownloadJob(ctx, sqlc.InsertDownloadJobParams{
			EpisodeID: sql.NullInt64{Int64: ep.ID, Valid: true},
			TitleID:   title.ID,
			Url:       "http://example.invalid/file.mkv",
			DestPath:  "/tmp/file.mkv",
			Status:    status,
		})
		if err != nil {
			t.Fatal(err)
		}
		jobIDs = append(jobIDs, job.ID)
	}
	if err := env.server.cancelNonTerminalEpisodeJobs(ctx, []int64{ep.ID}); err != nil {
		t.Fatal(err)
	}
	for _, id := range jobIDs {
		job, err := env.queries.GetDownloadJob(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if job.Status != "error" {
			t.Errorf("job %d status = %s, want error (cancelled)", id, job.Status)
		}
	}
}
