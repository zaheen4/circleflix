-- CircleFlix schema: sqlite_master SQL from a fresh init_db (tmp DB).
-- Objects are ordered tables-then-indexes by name (creation/
-- rowid order is hash-dependent in create_all and flips
-- between runs; object SQL text is the parity contract).
-- Auto-index rows (sql IS NULL)
-- are omitted; UNIQUE constraints appear inline.

CREATE TABLE download_jobs (
	id INTEGER NOT NULL, 
	episode_id INTEGER, 
	title_id INTEGER NOT NULL, 
	url VARCHAR NOT NULL, 
	dest_path VARCHAR NOT NULL, 
	aria2_gid VARCHAR, 
	status VARCHAR(8) NOT NULL, 
	bytes_downloaded BIGINT NOT NULL, 
	total_bytes BIGINT, 
	download_speed_bps BIGINT NOT NULL, 
	error TEXT, 
	priority INTEGER DEFAULT 0 NOT NULL, 
	attempts INTEGER DEFAULT 0 NOT NULL, 
	retry_at DATETIME, 
	created_at DATETIME DEFAULT CURRENT_TIMESTAMP NOT NULL, 
	updated_at DATETIME DEFAULT CURRENT_TIMESTAMP NOT NULL, 
	PRIMARY KEY (id), 
	FOREIGN KEY(episode_id) REFERENCES episodes (id) ON DELETE SET NULL, 
	FOREIGN KEY(title_id) REFERENCES titles (id) ON DELETE CASCADE
);

CREATE TABLE episodes (
	id INTEGER NOT NULL, 
	title_id INTEGER NOT NULL, 
	season_number INTEGER, 
	number INTEGER, 
	name VARCHAR, 
	airdate VARCHAR, 
	filename VARCHAR, 
	file_url VARCHAR, 
	size_bytes BIGINT, 
	quality VARCHAR, 
	host VARCHAR, 
	status VARCHAR(11) NOT NULL, 
	watched_at DATETIME, 
	progress_seconds INTEGER NOT NULL, 
	runtime_seconds INTEGER, 
	thumb_relpath VARCHAR, 
	PRIMARY KEY (id), 
	FOREIGN KEY(title_id) REFERENCES titles (id) ON DELETE CASCADE
);

CREATE TABLE move_journal (
    id INTEGER PRIMARY KEY,
    kind TEXT NOT NULL,
    created_at DATETIME DEFAULT CURRENT_TIMESTAMP NOT NULL,
    moves TEXT NOT NULL,
    title_ids TEXT NOT NULL DEFAULT '[]',
    prev_library_path TEXT,
    undone_at DATETIME
);

CREATE TABLE seasons (
	id INTEGER NOT NULL, 
	title_id INTEGER NOT NULL, 
	number INTEGER NOT NULL, 
	PRIMARY KEY (id), 
	CONSTRAINT uq_seasons_title_number UNIQUE (title_id, number), 
	FOREIGN KEY(title_id) REFERENCES titles (id) ON DELETE CASCADE
);

CREATE TABLE sources (
	id INTEGER NOT NULL, 
	title_id INTEGER NOT NULL, 
	base_url VARCHAR NOT NULL, 
	host VARCHAR, 
	quality VARCHAR, 
	is_preferred BOOLEAN NOT NULL, 
	PRIMARY KEY (id), 
	FOREIGN KEY(title_id) REFERENCES titles (id) ON DELETE CASCADE
);

CREATE TABLE titles (
	id INTEGER NOT NULL, 
	kind VARCHAR(5) NOT NULL, 
	name VARCHAR NOT NULL, 
	year INTEGER, 
	synopsis TEXT, 
	genres JSON DEFAULT '[]' NOT NULL, 
	rating FLOAT, 
	poster_relpath VARCHAR, 
	backdrop_relpath VARCHAR, 
	tvmaze_id INTEGER, 
	tmdb_id INTEGER, 
	source_url VARCHAR, 
	auto_download_next BOOLEAN DEFAULT 0 NOT NULL, 
	created_at DATETIME DEFAULT CURRENT_TIMESTAMP NOT NULL, 
	PRIMARY KEY (id)
);

CREATE INDEX ix_download_jobs_aria2_gid ON download_jobs (aria2_gid);

CREATE INDEX ix_download_jobs_episode_id ON download_jobs (episode_id);

CREATE INDEX ix_download_jobs_status ON download_jobs (status);

CREATE INDEX ix_download_jobs_title_id ON download_jobs (title_id);

CREATE INDEX ix_episodes_season_number ON episodes (season_number);

CREATE INDEX ix_episodes_status ON episodes (status);

CREATE INDEX ix_episodes_title_id ON episodes (title_id);

CREATE INDEX ix_seasons_title_id ON seasons (title_id);

CREATE INDEX ix_sources_title_id ON sources (title_id);

CREATE INDEX ix_titles_kind ON titles (kind);

CREATE INDEX ix_titles_name ON titles (name);

CREATE INDEX ix_titles_tmdb_id ON titles (tmdb_id);

CREATE INDEX ix_titles_tvmaze_id ON titles (tvmaze_id);
