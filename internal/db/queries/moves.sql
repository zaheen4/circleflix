-- name: InsertMoveJournal :one
INSERT INTO move_journal (kind, moves, title_ids, prev_library_path)
VALUES (?, ?, ?, ?)
RETURNING id;

-- name: GetMoveJournal :one
SELECT * FROM move_journal
WHERE id = ?;

-- name: ListMoveJournals :many
SELECT * FROM move_journal
ORDER BY id DESC
LIMIT ?;

-- name: MarkMoveJournalUndone :exec
UPDATE move_journal
SET undone_at = CURRENT_TIMESTAMP
WHERE id = ? AND undone_at IS NULL;

-- name: PruneMoveJournals :exec
DELETE FROM move_journal
WHERE id NOT IN (
    SELECT id FROM move_journal ORDER BY id DESC LIMIT 20
);

-- name: UpdateDownloadJobDestByPath :exec
UPDATE download_jobs
SET dest_path = ?
WHERE dest_path = ?;
