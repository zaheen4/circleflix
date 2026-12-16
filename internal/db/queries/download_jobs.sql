-- name: ListDownloadJobs :many
SELECT * FROM download_jobs
ORDER BY priority DESC, created_at ASC, id ASC;

-- name: GetDownloadJob :one
SELECT * FROM download_jobs
WHERE id = ?;

-- name: InsertDownloadJob :one
INSERT INTO download_jobs (
    episode_id, title_id, url, dest_path, aria2_gid, status,
    bytes_downloaded, total_bytes, download_speed_bps, error,
    priority, attempts, retry_at
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
RETURNING *;

-- name: UpdateDownloadJobStatus :exec
UPDATE download_jobs
SET status = ?
WHERE id = ?;

-- name: UpdateDownloadJobDest :exec
UPDATE download_jobs
SET dest_path = ?
WHERE id = ?;
