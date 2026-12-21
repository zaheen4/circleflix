package downloads

import (
	"context"
	"database/sql"
	"errors"
	"sort"

	"github.com/zaheen4/circleflix/internal/db/sqlc"
)

// CreateJob mirrors worker.create_download_job: inserts the
// queued job at the canonical dest path and marks the episode queued,
// atomically when a DB handle is configured on the worker. Caller
// enqueues with the worker.
func (w *Worker) CreateJob(ctx context.Context, title sqlc.Title, episode sqlc.Episode) (sqlc.DownloadJob, error) {
	dest := DestPathFor(w.cfg.LibraryPath, title.Name, nullInt64(title.Year), title.Kind,
		episode.ID, strPtr(episode.Filename), strPtr(episode.Name), strPtr(episode.FileUrl),
		nullInt64(episode.SeasonNumber))
	var url string
	if episode.FileUrl.Valid {
		url = episode.FileUrl.String
	}
	var created sqlc.DownloadJob
	err := w.withTx(ctx, func(q *sqlc.Queries) error {
		job, err := q.InsertDownloadJob(ctx, sqlc.InsertDownloadJobParams{
			EpisodeID:  sql.NullInt64{Int64: episode.ID, Valid: true},
			TitleID:    episode.TitleID,
			Url:        url,
			DestPath:   dest,
			Status:     "queued",
			TotalBytes: episode.SizeBytes,
		})
		if err != nil {
			return err
		}
		created = job
		return q.SetEpisodeStatus(ctx, sqlc.SetEpisodeStatusParams{Status: "queued", ID: episode.ID})
	})
	if err != nil {
		return sqlc.DownloadJob{}, err
	}
	return created, nil
}

func strPtr(v sql.NullString) *string {
	if !v.Valid {
		return nil
	}
	return &v.String
}

// FindNextEpisode mirrors auto_next.find_next_episode.
func FindNextEpisode(ctx context.Context, q *sqlc.Queries, titleID int64) (*sqlc.Episode, error) {
	episodes, err := q.ListEpisodesByTitle(ctx, titleID)
	if err != nil {
		return nil, err
	}
	unwatched := []sqlc.Episode{}
	for _, ep := range episodes {
		if ep.WatchedAt.Valid {
			continue
		}
		hasURL := ep.FileUrl.Valid && ep.FileUrl.String != ""
		hasName := ep.Filename.Valid && ep.Filename.String != ""
		if !hasURL && !hasName {
			continue
		}
		unwatched = append(unwatched, ep)
	}
	sort.SliceStable(unwatched, func(i, j int) bool {
		return nextEpisodeLess(unwatched[i], unwatched[j])
	})
	if len(unwatched) == 0 {
		return nil, nil
	}
	return &unwatched[0], nil
}

func nextEpisodeLess(a, b sqlc.Episode) bool {
	seasonA := int64(1)
	if a.SeasonNumber.Valid {
		seasonA = a.SeasonNumber.Int64
	}
	seasonB := int64(1)
	if b.SeasonNumber.Valid {
		seasonB = b.SeasonNumber.Int64
	}
	if seasonA != seasonB {
		return seasonA < seasonB
	}
	an, bn := !a.Number.Valid, !b.Number.Valid
	if an != bn {
		return bn
	}
	if a.Number.Int64 != b.Number.Int64 {
		return a.Number.Int64 < b.Number.Int64
	}
	return a.ID < b.ID
}

var blockingJobStatuses = map[string]bool{
	"queued": true, "active": true, "paused": true, "complete": true,
}

// MaybeEnqueueNext mirrors auto_next.maybe_enqueue_next_episode
// (synchronous core): creates the buffer-next job when needed and
// returns its id; nil means toggle-off / satisfied / guardrail-blocked.
// The caller schedules it (completion hook does).
func (w *Worker) MaybeEnqueueNext(ctx context.Context, titleID int64) (*int64, error) {
	title, err := w.queries.GetTitle(ctx, titleID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		return nil, err
	}
	if !title.AutoDownloadNext {
		return nil, nil
	}
	episode, err := FindNextEpisode(ctx, w.queries, titleID)
	if err != nil || episode == nil {
		return nil, err
	}
	if episode.Status == "downloaded" || episode.Status == "queued" || episode.Status == "downloading" {
		return nil, nil
	}
	jobs, err := w.queries.ListJobsForEpisode(ctx, sql.NullInt64{Int64: episode.ID, Valid: true})
	if err != nil {
		return nil, err
	}
	for _, j := range jobs {
		if blockingJobStatuses[j.Status] {
			return nil, nil
		}
	}
	if episode.SizeBytes.Valid {
		if _, err := w.checkFitsCommitted(ctx, &episode.SizeBytes.Int64); err != nil {
			var insufficient *InsufficientSpaceError
			if errors.As(err, &insufficient) {
				w.logger().Info("auto-next skipped: insufficient space", "title_id", titleID, "episode_id", episode.ID)
				return nil, nil
			}
			return nil, err
		}
	}
	job, err := w.CreateJob(ctx, title, *episode)
	if err != nil {
		return nil, err
	}
	w.logger().Info("auto-next enqueued job", "job_id", job.ID, "episode_id", episode.ID, "title_id", titleID)
	return &job.ID, nil
}

// NotifyWatched is the keep-next hook point for watched toggles: the
// Phase 2 surface has no watched endpoints yet, so library handlers
// call this when a title/episode is marked watched (best effort —
// errors are logged, never propagated, mirroring Python). It enqueues
// without requiring a running scheduler loop thread.
func (w *Worker) NotifyWatched(ctx context.Context, titleID int64) {
	defer func() {
		if r := recover(); r != nil {
			w.logger().Warn("auto-next after watched toggle failed", "title_id", titleID, "panic", vString(r))
		}
	}()
	id, err := w.MaybeEnqueueNext(ctx, titleID)
	if err != nil {
		w.logger().Warn("auto-next after watched toggle failed", "title_id", titleID, "error", err)
		return
	}
	if id != nil {
		w.ScheduleJobIDsSync(ctx, []int64{*id})
	}
}

func vString(r any) string {
	if s, ok := r.(string); ok {
		return s
	}
	return "panic"
}
