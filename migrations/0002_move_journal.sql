CREATE TABLE move_journal (
    id INTEGER PRIMARY KEY,
    kind TEXT NOT NULL,
    created_at DATETIME DEFAULT CURRENT_TIMESTAMP NOT NULL,
    moves TEXT NOT NULL,
    title_ids TEXT NOT NULL DEFAULT '[]',
    prev_library_path TEXT,
    undone_at DATETIME
);
