package db

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"fmt"
	"io/fs"
	"sort"
	"strconv"
	"strings"
)

// migration is one embedded NNNN_name.sql file.
type migration struct {
	version  int
	name     string
	checksum string
	sql      string
}

// Migrate applies embedded migrations from fsys (rooted at the .sql files)
// to db, fail-closed:
//
//   - fresh database: apply every migration in order, each in its own
//     transaction, recording (version, name, SHA-256 checksum) in
//     schema_migrations.
//   - existing pre-Go (Python/Taurus) database: tables present but no
//     schema_migrations table; fingerprint is a titles table. Version 1
//     is stamped applied WITHOUT re-running its DDL; later migrations
//     apply normally.
//   - a recorded version newer than the latest embedded migration, an
//     unknown recorded version, or a checksum mismatch against the
//     embedded file all refuse to proceed.
func Migrate(ctx context.Context, db *sql.DB, fsys fs.FS) error {
	migs, err := loadMigrations(fsys)
	if err != nil {
		return err
	}
	if len(migs) == 0 {
		return fmt.Errorf("migrate: no embedded migrations found")
	}

	hasMigrationsTable, err := tableExists(ctx, db, "schema_migrations")
	if err != nil {
		return err
	}
	hasTitles, err := tableExists(ctx, db, "titles")
	if err != nil {
		return err
	}

	if _, err := db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS schema_migrations (
		version INTEGER PRIMARY KEY,
		name TEXT NOT NULL,
		checksum TEXT NOT NULL
	)`); err != nil {
		return fmt.Errorf("create schema_migrations: %w", err)
	}

	applied, err := loadApplied(ctx, db)
	if err != nil {
		return err
	}
	byVersion := make(map[int]migration, len(migs))
	latest := 0
	for _, m := range migs {
		byVersion[m.version] = m
		if m.version > latest {
			latest = m.version
		}
	}
	for version, checksum := range applied {
		if version > latest {
			return fmt.Errorf("migrate: database schema version %d is newer than latest known %d; refusing to open (newer binary required)", version, latest)
		}
		m, ok := byVersion[version]
		if !ok {
			return fmt.Errorf("migrate: database records unknown schema version %d; refusing to open", version)
		}
		if checksum != m.checksum {
			return fmt.Errorf("migrate: checksum mismatch for version %d (%s): database has %s, embedded file has %s; refusing to open", version, m.name, checksum, m.checksum)
		}
	}

	legacyExisting := !hasMigrationsTable && hasTitles

	for _, m := range migs {
		if _, ok := applied[m.version]; ok {
			continue
		}
		if legacyExisting && m.version == 1 {
			if err := recordOnly(ctx, db, m); err != nil {
				return err
			}
			continue
		}
		if err := applyOne(ctx, db, m); err != nil {
			return err
		}
	}
	return nil
}

func loadMigrations(fsys fs.FS) ([]migration, error) {
	entries, err := fs.ReadDir(fsys, ".")
	if err != nil {
		return nil, fmt.Errorf("read embedded migrations: %w", err)
	}
	var migs []migration
	seen := map[int]string{}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".sql") {
			continue
		}
		version, name, ok := parseMigrationName(e.Name())
		if !ok {
			return nil, fmt.Errorf("migrate: malformed migration filename %q (want NNNN_name.sql)", e.Name())
		}
		if prev, dup := seen[version]; dup {
			return nil, fmt.Errorf("migrate: duplicate migration version %d (%s and %s)", version, prev, e.Name())
		}
		seen[version] = e.Name()
		data, err := fs.ReadFile(fsys, e.Name())
		if err != nil {
			return nil, fmt.Errorf("read migration %s: %w", e.Name(), err)
		}
		sum := sha256.Sum256(data)
		migs = append(migs, migration{
			version:  version,
			name:     name,
			checksum: hex.EncodeToString(sum[:]),
			sql:      string(data),
		})
	}
	sort.Slice(migs, func(i, j int) bool { return migs[i].version < migs[j].version })
	return migs, nil
}

func parseMigrationName(filename string) (int, string, bool) {
	base := strings.TrimSuffix(filename, ".sql")
	ver, name, ok := strings.Cut(base, "_")
	if !ok || ver == "" || name == "" {
		return 0, "", false
	}
	n, err := strconv.Atoi(ver)
	if err != nil || n <= 0 {
		return 0, "", false
	}
	return n, name, true
}

func tableExists(ctx context.Context, db *sql.DB, name string) (bool, error) {
	var count int
	err := db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name=?`, name).Scan(&count)
	if err != nil {
		return false, fmt.Errorf("check table %s exists: %w", name, err)
	}
	return count > 0, nil
}

func loadApplied(ctx context.Context, db *sql.DB) (map[int]string, error) {
	rows, err := db.QueryContext(ctx, `SELECT version, checksum FROM schema_migrations ORDER BY version`)
	if err != nil {
		return nil, fmt.Errorf("read schema_migrations: %w", err)
	}
	defer func() { _ = rows.Close() }()
	applied := map[int]string{}
	for rows.Next() {
		var version int
		var checksum string
		if err := rows.Scan(&version, &checksum); err != nil {
			return nil, fmt.Errorf("scan schema_migrations row: %w", err)
		}
		applied[version] = checksum
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read schema_migrations rows: %w", err)
	}
	return applied, nil
}

func applyOne(ctx context.Context, db *sql.DB, m migration) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("migrate %d (%s): begin: %w", m.version, m.name, err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, m.sql); err != nil {
		return fmt.Errorf("migrate %d (%s): apply sql: %w", m.version, m.name, err)
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO schema_migrations (version, name, checksum) VALUES (?, ?, ?)`,
		m.version, m.name, m.checksum); err != nil {
		return fmt.Errorf("migrate %d (%s): record: %w", m.version, m.name, err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("migrate %d (%s): commit: %w", m.version, m.name, err)
	}
	return nil
}

func recordOnly(ctx context.Context, db *sql.DB, m migration) error {
	if _, err := db.ExecContext(ctx,
		`INSERT INTO schema_migrations (version, name, checksum) VALUES (?, ?, ?)`,
		m.version, m.name, m.checksum); err != nil {
		return fmt.Errorf("migrate %d (%s): stamp existing database: %w", m.version, m.name, err)
	}
	return nil
}
