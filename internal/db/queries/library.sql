-- name: TitleEpisodeAggregates :many
SELECT
    title_id,
    COUNT(*) AS total_episodes,
    CAST(COALESCE(SUM(watched_at IS NOT NULL), 0) AS INTEGER) AS watched_episodes,
    CAST(COALESCE(SUM(status = 'downloaded'), 0) AS INTEGER) AS downloaded_episodes,
    COALESCE(CAST(MAX(watched_at) AS TEXT), '') AS last_watched_at,
    CAST(COALESCE(MAX(runtime_seconds IS NOT NULL), 0) AS INTEGER) AS has_runtime,
    CAST(COALESCE(SUM(
        CASE
            WHEN watched_at IS NOT NULL THEN 1.0
            WHEN runtime_seconds > 0 AND progress_seconds > 0 THEN MIN(MAX(progress_seconds * 1.0 / runtime_seconds, 0.0), 1.0)
            ELSE 0.0
        END
    ), 0) AS REAL) AS progress_sum
FROM episodes
GROUP BY title_id;

-- name: ListSeasonsByTitle :many
SELECT * FROM seasons
WHERE title_id = ?
ORDER BY number ASC, id ASC;

-- name: ListSourcesByTitle :many
SELECT * FROM sources
WHERE title_id = ?
ORDER BY id ASC;

-- name: LibraryCounts :one
SELECT
    (SELECT COUNT(*) FROM titles) AS title_count,
    (SELECT COUNT(*) FROM episodes WHERE status = 'downloaded') AS downloaded_episodes,
    (SELECT COUNT(*) FROM episodes WHERE watched_at IS NOT NULL) AS watched_episodes;

-- name: ListWatchedDownloadedEpisodes :many
SELECT * FROM episodes
WHERE status = 'downloaded' AND watched_at IS NOT NULL
ORDER BY id ASC;

-- name: ListUnwatchedDownloadedEpisodes :many
SELECT * FROM episodes
WHERE status = 'downloaded' AND watched_at IS NULL
ORDER BY id ASC;

-- name: ListCompleteJobsByEpisode :many
SELECT * FROM download_jobs
WHERE status = 'complete' AND episode_id = ?
ORDER BY id ASC;

-- name: SearchTitlesByName :many
SELECT * FROM titles
WHERE name LIKE '%' || ? || '%'
ORDER BY id ASC;

-- name: GetTitleByExternalID :one
SELECT * FROM titles
WHERE tvmaze_id = ?;

-- name: GetTitleByTMDBID :one
SELECT * FROM titles
WHERE tmdb_id = ?;
