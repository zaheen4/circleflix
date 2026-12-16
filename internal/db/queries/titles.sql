-- name: ListTitles :many
SELECT * FROM titles
ORDER BY name ASC, id ASC;

-- name: GetTitle :one
SELECT * FROM titles
WHERE id = ?;

-- name: InsertTitle :one
INSERT INTO titles (
    kind, name, year, synopsis, genres, rating,
    poster_relpath, backdrop_relpath, tvmaze_id, tmdb_id,
    source_url, auto_download_next
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
RETURNING *;
