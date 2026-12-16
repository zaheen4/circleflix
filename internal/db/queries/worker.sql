-- name: SetJobActive :exec
UPDATE download_jobs
SET aria2_gid = ?, status = 'active', error = NULL, retry_at = NULL
WHERE id = ?;

-- name: SetJobPaused :exec
UPDATE download_jobs
SET status = 'paused', download_speed_bps = 0
WHERE id = ?;

-- name: SetJobQueuedClearError :exec
UPDATE download_jobs
SET status = 'queued', error = NULL
WHERE id = ?;

-- name: SetJobCancelled :exec
UPDATE download_jobs
SET status = 'error', error = 'cancelled by user', download_speed_bps = 0
WHERE id = ?;

-- name: ResetJobForRetry :exec
UPDATE download_jobs
SET status = 'queued', error = NULL, bytes_downloaded = 0,
    download_speed_bps = 0, aria2_gid = NULL, attempts = 0, retry_at = NULL
WHERE id = ?;

-- name: SetJobTotalBytes :exec
UPDATE download_jobs
SET total_bytes = ?
WHERE id = ?;

-- name: ApplyJobProgress :exec
UPDATE download_jobs
SET bytes_downloaded = ?, download_speed_bps = ?
WHERE id = ?;

-- name: CompleteJob :exec
UPDATE download_jobs
SET status = 'complete', bytes_downloaded = ?, download_speed_bps = 0,
    error = NULL, attempts = 0, retry_at = NULL
WHERE id = ?;

-- name: FailJobRetryQueued :exec
UPDATE download_jobs
SET status = 'queued', error = ?, download_speed_bps = 0,
    attempts = ?, retry_at = ?, aria2_gid = NULL
WHERE id = ?;

-- name: FailJobTerminal :exec
UPDATE download_jobs
SET status = 'error', error = ?, download_speed_bps = 0, retry_at = NULL
WHERE id = ?;

-- name: DemoteActiveJob :exec
UPDATE download_jobs
SET status = 'queued', aria2_gid = NULL, download_speed_bps = 0
WHERE id = ?;

-- name: SetEpisodeStatus :exec
UPDATE episodes
SET status = ?
WHERE id = ?;

-- name: ListQueuedAndActiveJobs :many
SELECT * FROM download_jobs
WHERE status IN ('queued', 'active')
ORDER BY priority DESC, created_at ASC, id ASC;

-- name: ListQueuedPausedJobs :many
SELECT * FROM download_jobs
WHERE status IN ('queued', 'paused')
ORDER BY priority DESC, created_at ASC, id ASC;

-- name: ListPausedJobs :many
SELECT * FROM download_jobs
WHERE status = 'paused'
ORDER BY priority DESC, created_at ASC, id ASC;

-- name: ListActiveJobs :many
SELECT * FROM download_jobs
WHERE status = 'active'
ORDER BY id ASC;

-- name: ListJobsForEpisode :many
SELECT * FROM download_jobs
WHERE episode_id = ?
ORDER BY id ASC;

-- name: ListQueuedRetryAts :many
SELECT id, retry_at FROM download_jobs
WHERE status = 'queued' AND retry_at IS NOT NULL;

-- name: EarliestRetryAt :one
SELECT COALESCE(CAST(MIN(retry_at) AS TEXT), '') AS retry_at FROM download_jobs
WHERE status = 'queued' AND retry_at IS NOT NULL;

-- name: SetJobPriority :exec
UPDATE download_jobs
SET priority = ?
WHERE id = ?;

-- name: DeleteDownloadJobsByStatus :execrows
DELETE FROM download_jobs
WHERE status = ?;

-- name: SetJobErrorAndPaused :exec
UPDATE download_jobs
SET status = 'paused', error = ?
WHERE id = ?;

-- name: ClearJobSpeed :exec
UPDATE download_jobs
SET download_speed_bps = 0
WHERE id = ?;

-- name: ListQueuedJobsRetryInfo :many
SELECT id, retry_at FROM download_jobs
WHERE status = 'queued';

-- name: SetEpisodeRuntime :exec
UPDATE episodes
SET runtime_seconds = ?
WHERE id = ?;

-- name: UpdateEpisodeProgressAndRuntime :exec
UPDATE episodes
SET progress_seconds = COALESCE(?, progress_seconds),
    runtime_seconds = COALESCE(?, runtime_seconds)
WHERE id = ?;

-- name: GetLatestCompleteJobForEpisode :one
SELECT * FROM download_jobs
WHERE episode_id = ? AND status = 'complete'
ORDER BY id DESC
LIMIT 1;

-- name: SetTitleAutoDownloadNext :exec
UPDATE titles
SET auto_download_next = ?
WHERE id = ?;

-- name: SetAllEpisodesWatchedByTitle :execrows
UPDATE episodes
SET watched_at = ?
WHERE title_id = ?;

-- name: SetSeasonEpisodesWatched :execrows
UPDATE episodes
SET watched_at = ?
WHERE title_id = ? AND COALESCE(season_number, 1) = ?;

-- name: ListWatchedEpisodeIDs :many
SELECT id FROM episodes
WHERE watched_at IS NOT NULL;
