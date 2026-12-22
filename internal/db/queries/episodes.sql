-- name: ListEpisodesByTitle :many
SELECT * FROM episodes
WHERE title_id = ?
ORDER BY season_number ASC, number ASC, id ASC;

-- name: ListEpisodesByTitleIDs :many
SELECT * FROM episodes
WHERE title_id IN (sqlc.slice('title_ids'))
ORDER BY season_number ASC, number ASC, id ASC;

-- name: GetEpisode :one
SELECT * FROM episodes
WHERE id = ?;

-- name: InsertEpisode :one
INSERT INTO episodes (
    title_id, season_number, number, name, airdate, filename,
    file_url, size_bytes, quality, host, status, watched_at,
    progress_seconds, runtime_seconds, thumb_relpath
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
RETURNING *;

-- name: SetMovieRuntimeByTitle :exec
UPDATE episodes
SET runtime_seconds = ?
WHERE title_id = ?;

-- name: ClearEpisodeEnrichmentByTitle :exec
UPDATE episodes
SET name = NULL, airdate = NULL, runtime_seconds = NULL, thumb_relpath = NULL
WHERE title_id = ?;

-- name: UpdateEpisodeProgress :exec
UPDATE episodes
SET progress_seconds = ?
WHERE id = ?;

-- name: SetEpisodeWatchedAt :exec
UPDATE episodes
SET watched_at = ?
WHERE id = ?;

-- name: ListDownloadedEpisodes :many
SELECT * FROM episodes
WHERE status = 'downloaded' AND filename IS NOT NULL AND filename != ''
ORDER BY title_id ASC, season_number ASC, number ASC, id ASC;
