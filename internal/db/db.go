package db

import (
	"context"
	"database/sql"
	"fmt"
	"net/url"
	"strings"

	_ "modernc.org/sqlite"

	"github.com/zaheen4/circleflix/migrations"
)

// Open opens the SQLite database at path (or ":memory:"), applies the
// required pragmas to every pooled connection via the DSN, runs embedded
// migrations fail-closed, and returns the handle. Pragmas mirror the
// Python engine setup (backend/app/db.py) plus busy_timeout: WAL journal,
// foreign keys on, synchronous NORMAL, busy_timeout 5000ms.
func Open(ctx context.Context, path string) (*sql.DB, error) {
	sqldb, err := sql.Open("sqlite", dsn(path))
	if err != nil {
		return nil, fmt.Errorf("open sqlite %q: %w", path, err)
	}
	if err := sqldb.PingContext(ctx); err != nil {
		_ = sqldb.Close()
		return nil, fmt.Errorf("ping sqlite %q: %w", path, err)
	}
	if err := Migrate(ctx, sqldb, migrations.FS); err != nil {
		_ = sqldb.Close()
		return nil, err
	}
	return sqldb, nil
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
