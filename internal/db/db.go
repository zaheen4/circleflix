package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"strings"

	_ "modernc.org/sqlite"

	"github.com/zaheen4/circleflix/migrations"
)

// OpenInfo describes how OpenWithInfo opened the database: whether
// it is a read-only downgrade open, the schema versions involved,
// and any pre-migration backup taken on the way in.
type OpenInfo struct {
	ReadOnly      bool
	SchemaVersion int
	LatestKnown   int
	BackupPath    string
}

// Open opens the SQLite database at path (or ":memory:") and applies
// embedded migrations fail-closed. See OpenWithInfo for the
// read-only downgrade behavior.
func Open(ctx context.Context, path string) (*sql.DB, error) {
	handle, _, err := OpenWithInfo(ctx, path)
	return handle, err
}

// OpenWithInfo is Open plus an OpenInfo report. When the database
// records a schema version newer than this binary knows, the handle
// is reopened read-only (query_only): reads work, writes fail at the
// SQLite layer, and no migration is attempted. Every successful open
// (either mode) passes PRAGMA quick_check; a failure returns a plain
// error naming the backups directory and modifies nothing further.
func OpenWithInfo(ctx context.Context, path string) (*sql.DB, OpenInfo, error) {
	sqldb, err := sql.Open("sqlite", dsn(path))
	if err != nil {
		return nil, OpenInfo{}, fmt.Errorf("open sqlite %q: %w", path, err)
	}
	if err := sqldb.PingContext(ctx); err != nil {
		_ = sqldb.Close()
		return nil, OpenInfo{}, fmt.Errorf("ping sqlite %q: %w", path, err)
	}

	backupDir := ""
	backupHint := filepath.Dir(path)
	if path != ":memory:" {
		backupDir = filepath.Join(filepath.Dir(path), "backups")
		backupHint = backupDir
	}
	backupPath, err := migrate(ctx, sqldb, migrations.FS, backupDir)
	if errors.Is(err, ErrNewerSchema) {
		_ = sqldb.Close()
		ro, rerr := sql.Open("sqlite", roDSN(path))
		if rerr != nil {
			return nil, OpenInfo{}, fmt.Errorf("open sqlite read-only %q: %w", path, rerr)
		}
		if perr := ro.PingContext(ctx); perr != nil {
			_ = ro.Close()
			return nil, OpenInfo{}, fmt.Errorf("ping sqlite read-only %q: %w", path, perr)
		}
		if qerr := quickCheck(ctx, ro); qerr != nil {
			_ = ro.Close()
			return nil, OpenInfo{}, fmt.Errorf("%w; backups are kept in %s", qerr, backupHint)
		}
		migs, lerr := loadMigrations(migrations.FS)
		appliedMax, latest := 0, 0
		if lerr == nil {
			appliedMax, latest = schemaVersionsNow(ctx, ro, migs)
		}
		return ro, OpenInfo{ReadOnly: true, SchemaVersion: appliedMax, LatestKnown: latest}, nil
	}
	if err != nil {
		_ = sqldb.Close()
		return nil, OpenInfo{}, err
	}
	if qerr := quickCheck(ctx, sqldb); qerr != nil {
		_ = sqldb.Close()
		return nil, OpenInfo{}, fmt.Errorf("%w; backups are kept in %s", qerr, backupHint)
	}
	_, latest := schemaVersionsNow(ctx, sqldb, nil)
	if migs, lerr := loadMigrations(migrations.FS); lerr == nil {
		_, latest = schemaVersionsNow(ctx, sqldb, migs)
	}
	return sqldb, OpenInfo{SchemaVersion: latest, LatestKnown: latest, BackupPath: backupPath}, nil
}

// quickCheck runs PRAGMA quick_check and reports anything but a
// single "ok" row as corruption details.
func quickCheck(ctx context.Context, db *sql.DB) error {
	rows, err := db.QueryContext(ctx, "PRAGMA quick_check")
	if err != nil {
		return fmt.Errorf("database integrity check failed: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var problems []string
	for rows.Next() {
		var line string
		if err := rows.Scan(&line); err != nil {
			return fmt.Errorf("database integrity check failed: %w", err)
		}
		problems = append(problems, line)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("database integrity check failed: %w", err)
	}
	if len(problems) == 1 && problems[0] == "ok" {
		return nil
	}
	if len(problems) == 0 {
		problems = []string{"no result"}
	}
	if len(problems) > 3 {
		problems = append(problems[:3], "...")
	}
	return fmt.Errorf("database integrity check failed (%s); your data was not modified", strings.Join(problems, "; "))
}

// roDSN is the read-only downgrade DSN: query_only makes SQLite
// itself refuse writes on every pooled connection, so no code path
// can mutate a newer database by accident.
func roDSN(path string) string {
	params := url.Values{}
	params.Add("_pragma", "foreign_keys(1)")
	params.Add("_pragma", "busy_timeout(5000)")
	params.Add("_pragma", "query_only(1)")
	if path == ":memory:" {
		params.Set("cache", "shared")
		return "file::memory:?" + params.Encode()
	}
	return "file:" + strings.ReplaceAll(path, "\\", "/") + "?" + params.Encode()
}

// dsn builds a modernc.org/sqlite file URI. Pragmas are DSN parameters
// (_pragma=name(value)) so database/sql applies them on every connection
// it opens, not just the first.
func dsn(path string) string {
	params := url.Values{}
	params.Add("_pragma", "journal_mode(WAL)")
	params.Add("_pragma", "foreign_keys(1)")
	params.Add("_pragma", "synchronous(NORMAL)")
	params.Add("_pragma", "busy_timeout(5000)")
	if path == ":memory:" {
		params.Set("cache", "shared")
		return "file::memory:?" + params.Encode()
	}
	return "file:" + strings.ReplaceAll(path, "\\", "/") + "?" + params.Encode()
}
