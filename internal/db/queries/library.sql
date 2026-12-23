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
WHERE status != 'superseded'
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

-- name: ListIncompleteJobsByEpisode :many
SELECT * FROM download_jobs
WHERE status IN ('queued', 'active') AND episode_id = ?
ORDER BY id ASC;

-- name: ListCancellableJobsByEpisode :many
SELECT * FROM download_jobs
WHERE status IN ('queued', 'active', 'paused') AND episode_id = ?
ORDER BY id ASC;

-- name: SearchTitlesByName :many
SELECT * FROM titles
WHERE name LIKE '%' || ? || '%'
ORDER BY id ASC;

-- name: SearchEpisodes :many
-- Episode name substring, or exact season/episode code when the
-- caller parsed one (pass -1/-1 when the query has no code).
SELECT e.id, e.title_id, e.season_number, e.number, e.name, e.filename,
       t.name AS title_name, t.kind AS title_kind, t.year AS title_year,
       t.poster_relpath AS title_poster_relpath
FROM episodes e
JOIN titles t ON t.id = e.title_id
WHERE lower(e.name) LIKE '%' || lower(?) || '%'
   OR (e.season_number = ? AND e.number = ?)
ORDER BY t.name ASC, e.season_number ASC, e.number ASC
LIMIT 8;

-- name: GetTitleByExternalID :one
SELECT * FROM titles
WHERE tvmaze_id = ?;

-- name: GetTitleByTMDBID :one
SELECT * FROM titles
WHERE tmdb_id = ?;

-- name: SetEpisodeSeasonNumber :exec
UPDATE episodes
SET season_number = ?
WHERE id = ?;

-- name: SetEpisodeNumber :exec
UPDATE episodes
SET number = ?
WHERE id = ?;

-- name: GetSeasonByTitleNumber :one
SELECT * FROM seasons
WHERE title_id = ? AND number = ?;

-- name: InsertSeason :one
INSERT INTO seasons (title_id, number)
VALUES (?, ?)
RETURNING *;

-- name: ListCompleteJobsByTitle :many
SELECT * FROM download_jobs
WHERE title_id = ? AND status = 'complete';

-- name: ListJobsByTitle :many
SELECT * FROM download_jobs
WHERE title_id = ?
ORDER BY id ASC;

-- name: DeleteJobsByTitle :exec
DELETE FROM download_jobs
WHERE title_id = ?;

-- name: DeleteEpisodesByTitle :exec
DELETE FROM episodes
WHERE title_id = ?;

-- name: DeleteSourcesByTitle :exec
DELETE FROM sources
WHERE title_id = ?;

-- name: DeleteSeasonsByTitle :exec
DELETE FROM seasons
WHERE title_id = ?;

-- name: DeleteTitleRow :exec
DELETE FROM titles
WHERE id = ?;

-- name: UpdateTitleMetadata :exec
UPDATE titles
SET name = ?, year = ?, synopsis = ?, genres = ?, rating = ?, tvmaze_id = ?, tmdb_id = ?,
    poster_relpath = ?, backdrop_relpath = ?
WHERE id = ?;

-- name: UpdateTitleSourceURL :exec
UPDATE titles
SET source_url = ?
WHERE id = ?;

-- name: SetSourcesNotPreferred :exec
UPDATE sources
SET is_preferred = 0
WHERE title_id = ?;

-- name: UpdateSourceByID :exec
UPDATE sources
SET host = ?, quality = ?, is_preferred = ?
WHERE id = ?;

-- name: ListDownloadedCandidates :many
SELECT * FROM episodes
WHERE status = 'downloaded'
  AND ((? = 'watched' AND watched_at IS NOT NULL) OR (? = 'unwatched' AND watched_at IS NULL))
  AND (? IS NULL OR title_id = ?)
ORDER BY id ASC;

-- name: ListCompleteJobsByEpisodeIDs :many
SELECT * FROM download_jobs
WHERE status = 'complete' AND episode_id IN (sqlc.slice('episode_ids'));

-- name: ListAllCompleteJobs :many
SELECT * FROM download_jobs
WHERE status = 'complete';

-- name: DeleteCompleteJobsByEpisodeIDs :exec
DELETE FROM download_jobs
WHERE status = 'complete' AND episode_id IN (sqlc.slice('episode_ids'));

-- name: SearchTitlesBySourceURL :many
SELECT * FROM titles
WHERE source_url = ?
ORDER BY id ASC;

-- name: InsertSource :one
INSERT INTO sources (title_id, base_url, host, quality, is_preferred)
VALUES (?, ?, ?, ?, ?)
RETURNING *;

-- name: ListEpisodesBySeasonNumber :many
SELECT * FROM episodes
WHERE season_number = ? AND number = ?
ORDER BY id ASC;

-- name: GetFirstEpisodeByTitle :one
SELECT * FROM episodes
WHERE title_id = ?
ORDER BY id ASC
LIMIT 1;

-- name: UpdateTitleNameYear :exec
UPDATE titles
SET name = ?, year = ?
WHERE id = ?;

-- name: UpdateTitlePosterRelpath :exec
UPDATE titles
SET poster_relpath = ?
WHERE id = ?;

-- name: UpdateTitleBackdropRelpath :exec
UPDATE titles
SET backdrop_relpath = ?
WHERE id = ?;

-- name: UpdateTitleSynopsis :exec
UPDATE titles
SET synopsis = ?
WHERE id = ?;

-- name: UpdateTitleTmdbID :exec
UPDATE titles
SET tmdb_id = ?
WHERE id = ?;

-- name: UpdateEpisodeThumbRelpath :exec
UPDATE episodes
SET thumb_relpath = ?
WHERE id = ?;

-- name: UpdateTitleGenresRating :exec
UPDATE titles
SET genres = ?, rating = ?
WHERE id = ?;

-- name: UpdateEpisodeEnrichment :exec
UPDATE episodes
SET name = COALESCE(?, name),
    airdate = COALESCE(?, airdate),
    runtime_seconds = COALESCE(?, runtime_seconds)
WHERE id = ?;

-- name: UpdateEpisodeEnrichmentBySeasonNumber :exec
UPDATE episodes
SET name = COALESCE(?, name),
    airdate = COALESCE(?, airdate),
    runtime_seconds = COALESCE(?, runtime_seconds)
WHERE title_id = ? AND COALESCE(season_number, 1) = ? AND COALESCE(number, 0) = ?;
