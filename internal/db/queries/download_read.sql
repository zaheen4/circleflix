-- name: ListDownloadJobsWithLabels :many
SELECT
    j.id, j.episode_id, j.title_id, j.status, j.dest_path,
    j.bytes_downloaded, j.total_bytes, j.download_speed_bps, j.error,
    j.priority, j.attempts, j.retry_at, j.created_at, j.updated_at,
    t.name AS title_name,
    t.kind AS title_kind,
    t.poster_relpath AS title_poster_relpath,
    e.season_number AS episode_season_number,
    e.number AS episode_number,
    e.name AS episode_name,
    e.thumb_relpath AS episode_thumb_relpath
FROM download_jobs j
LEFT JOIN titles t ON t.id = j.title_id
LEFT JOIN episodes e ON e.id = j.episode_id
WHERE (? = 0 OR j.status IN ('queued', 'active', 'paused'))
ORDER BY j.id ASC;

-- name: ListAllJobDestPaths :many
SELECT dest_path FROM download_jobs WHERE dest_path != '';
