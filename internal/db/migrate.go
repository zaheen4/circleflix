package db

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

// migration is one embedded NNNN_name.sql file.
type migration struct {
	version  int
	name     string
	checksum string
	sql      string
}

// ErrNewerSchema is returned (wrapped) when the database records a
// schema version newer than the latest embedded migration. Callers
// (db.OpenWithInfo) turn this into a read-only open instead of an
// error: the data is intact, this binary just must not write to it.
var ErrNewerSchema = errors.New("database schema is newer than this binary knows")

const keepPreMigrationBackups = 5

// Migrate applies embedded migrations from fsys (rooted at the .sql
// files) to db, fail-closed:
//
//   - fresh database: apply every migration in order, each in its own
//     transaction, recording (version, name, SHA-256 checksum) in
//     schema_migrations.
//   - existing pre-Go (Python/Taurus) database: tables present but no
//     schema_migrations table; fingerprint is a titles table. Version 1
//     is stamped applied WITHOUT re-running its DDL; later migrations
//     apply normally.
//   - an unknown recorded version or a checksum mismatch against the
//     embedded file refuses to proceed (before any write).
//   - a recorded version newer than the latest embedded migration
//     returns ErrNewerSchema (wrapped) before any write.
//
// When backupDir is non-empty and existing data would be migrated
// (pending migrations on a database that already has data), a
// consistent VACUUM INTO snapshot is taken first and older backups
// pruned to keepPreMigrationBackups. A backup failure aborts the
// migration fail-closed.
func Migrate(ctx context.Context, db *sql.DB, fsys fs.FS) error {
	_, err := migrate(ctx, db, fsys, "")
	return err
}

func migrate(ctx context.Context, db *sql.DB, fsys fs.FS, backupDir string) (string, error) {
	migs, err := loadMigrations(fsys)
	if err != nil {
		return "", err
	}
	if len(migs) == 0 {
		return "", fmt.Errorf("migrate: no embedded migrations found")
	}

	hasMigrationsTable, err := tableExists(ctx, db, "schema_migrations")
	if err != nil {
		return "", err
	}
	hasTitles, err := tableExists(ctx, db, "titles")
	if err != nil {
		return "", err
	}

	byVersion := make(map[int]migration, len(migs))
	latest := 0
	for _, m := range migs {
		byVersion[m.version] = m
		if m.version > latest {
			latest = m.version
		}
	}

	// Probe + validate BEFORE any write, so a downgraded binary never
	// mutates a newer database (not even creating bookkeeping tables).
	applied := map[int]string{}
	if hasMigrationsTable {
		applied, err = loadApplied(ctx, db)
		if err != nil {
			return "", err
		}
	}
	maxApplied := 0
	for version, checksum := range applied {
		if version > maxApplied {
			maxApplied = version
		}
		if version > latest {
			return "", fmt.Errorf("%w: database schema version %d is newer than latest known %d (update CircleFlix to open it)", ErrNewerSchema, version, latest)
		}
		m, ok := byVersion[version]
		if !ok {
			return "", fmt.Errorf("migrate: database records unknown schema version %d; refusing to open", version)
		}
		if checksum != m.checksum {
			return "", fmt.Errorf("migrate: checksum mismatch for version %d (%s): database has %s, embedded file has %s; refusing to open", version, m.name, checksum, m.checksum)
		}
	}

	legacyExisting := !hasMigrationsTable && hasTitles
	var pending []migration
	for _, m := range migs {
		if _, ok := applied[m.version]; !ok {
			pending = append(pending, m)
		}
	}

	backupPath := ""
	if len(pending) > 0 && backupDir != "" && (hasTitles || len(applied) > 0) {
		bp, berr := createBackup(ctx, db, backupDir, maxApplied)
		if berr != nil {
			return "", fmt.Errorf("back up database before migration: %w", berr)
		}
		backupPath = bp
		pruneBackups(backupDir, keepPreMigrationBackups)
	}

	if _, err := db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS schema_migrations (
		version INTEGER PRIMARY KEY,
		name TEXT NOT NULL,
		checksum TEXT NOT NULL
	)`); err != nil {
		return "", fmt.Errorf("create schema_migrations: %w", err)
	}

	for _, m := range migs {
		if _, ok := applied[m.version]; ok {
			continue
		}
		if legacyExisting && m.version == 1 {
			if err := recordOnly(ctx, db, m); err != nil {
				return "", err
			}
			continue
		}
		if err := applyOne(ctx, db, m); err != nil {
			return "", err
		}
	}
	return backupPath, nil
}

// createBackup writes a consistent VACUUM INTO snapshot of the
// database (safe under WAL) named by UTC timestamp and the version
// it was taken at.
func createBackup(ctx context.Context, db *sql.DB, dir string, fromVersion int) (string, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", fmt.Errorf("create backup dir: %w", err)
	}
	name := fmt.Sprintf("pre-migration-%s-v%d.db", time.Now().UTC().Format("20060102-150405.000000"), fromVersion)
	dest := filepath.Join(dir, name)
	quoted := strings.ReplaceAll(dest, "'", "''")
	if _, err := db.ExecContext(ctx, fmt.Sprintf("VACUUM INTO '%s'", quoted)); err != nil {
		return "", fmt.Errorf("vacuum into %s: %w", dest, err)
	}
	return dest, nil
}

// pruneBackups removes all but the newest keep pre-migration backups
// (lexicographic order sorts by timestamp). Best-effort: a leftover
// old backup must never block startup.
func pruneBackups(dir string, keep int) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	var names []string
	for _, e := range entries {
		if !e.IsDir() && strings.HasPrefix(e.Name(), "pre-migration-") && strings.HasSuffix(e.Name(), ".db") {
			names = append(names, e.Name())
		}
	}
	sort.Sort(sort.Reverse(sort.StringSlice(names)))
	for i, name := range names {
		if i >= keep {
			_ = os.Remove(filepath.Join(dir, name))
		}
	}
}

// schemaVersionsNow reports (max applied, latest embedded) for a
// database opened read-only after a downgrade refusal.
func schemaVersionsNow(ctx context.Context, db *sql.DB, migs []migration) (int, int) {
	latest := 0
	for _, m := range migs {
		if m.version > latest {
			latest = m.version
		}
	}
	maxApplied := 0
	if ok, err := tableExists(ctx, db, "schema_migrations"); err == nil && ok {
		if applied, err := loadApplied(ctx, db); err == nil {
			for v := range applied {
				if v > maxApplied {
					maxApplied = v
				}
			}
		}
	}
	return maxApplied, latest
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
		// Normalize CRLF (Windows checkouts) so the fingerprint is
		// identical regardless of the builder's line-ending settings.
		normalized := bytes.ReplaceAll(data, []byte("\r\n"), []byte("\n"))
		sum := sha256.Sum256(normalized)
		migs = append(migs, migration{
			version:  version,
			name:     name,
			checksum: hex.EncodeToString(sum[:]),
			sql:      string(normalized),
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
