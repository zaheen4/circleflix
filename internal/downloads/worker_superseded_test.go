package downloads

import (
	"context"
	"database/sql"
	"testing"

	"github.com/zaheen4/circleflix/internal/db/sqlc"
)

// A superseded copy must never flip back to a visible status when its
// job fails or is retried (merge supersedes copies with live jobs;
// completion is already guarded, failure/retry must be too).
func TestApplyFailureDoesNotResurrectSuperseded(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t, Options{})
	ctx := context.Background()
	title, ep := env.seedTitleEpisode(t, "Show", "superseded")
	job, err := env.queries.InsertDownloadJob(ctx, sqlc.InsertDownloadJobParams{
		EpisodeID: sql.NullInt64{Int64: ep.ID, Valid: true}, TitleID: title.ID,
		Url: "http://ftp6.circleftp.net/FILE/show.s01e01.mkv", DestPath: "/tmp/show.mkv",
		Status: "error", Attempts: maxRetryAttempts,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := env.worker.applyFailure(ctx, job, "download removed", nil, nil); err != nil {
		t.Fatal(err)
	}
	got, err := env.queries.GetEpisode(ctx, ep.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != "superseded" {
		t.Errorf("episode status = %s, want superseded (failure must not resurrect)", got.Status)
	}
}

func TestRetryJobDoesNotResurrectSuperseded(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t, Options{})
	ctx := context.Background()
	title, ep := env.seedTitleEpisode(t, "Show", "superseded")
	job, err := env.queries.InsertDownloadJob(ctx, sqlc.InsertDownloadJobParams{
		EpisodeID: sql.NullInt64{Int64: ep.ID, Valid: true}, TitleID: title.ID,
		Url: "http://ftp6.circleftp.net/FILE/show.s01e01.mkv", DestPath: "/tmp/show.mkv",
		Status: "error",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := env.worker.RetryJob(ctx, job.ID); err != nil {
		t.Fatal(err)
	}
	got, err := env.queries.GetEpisode(ctx, ep.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != "superseded" {
		t.Errorf("episode status = %s, want superseded (retry must not resurrect)", got.Status)
	}
}
