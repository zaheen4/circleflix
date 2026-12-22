package db

import (
	"context"
	"database/sql"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
	"testing/fstest"

	"github.com/zaheen4/circleflix/migrations"
)

// Upgrade fixtures: one committed SQLite database per schema version
// in testdata/upgrade/, migrated to HEAD by TestUpgradeFixtures.
// When adding migration N+1, regenerate fixtures up to N with:
//
//	CIRCLEFLIX_WRITE_UPGRADE_FIXTURES=1 go test ./internal/db/ -run TestWriteUpgradeFixtures -count=1
//
// and commit the new testdata/upgrade/v<N>.db alongside the migration.

func upgradeFixtureDir() string {
	return filepath.Join("..", "..", "testdata", "upgrade")
}

func seedUpgradeFixture(t *testing.T, db *sql.DB) {
	t.Helper()
	ctx := context.Background()
	stmts := []string{
		`INSERT INTO titles (id, kind, name, year, synopsis, genres, rating, tvmaze_id, auto_download_next)
		 VALUES (1, 'tv', 'Fixture Show', 2026, 'A fixture television series.', '["Drama"]', 8.0, 9001, 0)`,
		`INSERT INTO titles (id, kind, name, year, synopsis, genres, rating, tmdb_id, auto_download_next)
		 VALUES (2, 'movie', 'Fixture Movie', 2025, 'A fixture film.', '["Thriller"]', 7.5, 9002, 0)`,
		`INSERT INTO seasons (id, title_id, number) VALUES (1, 1, 1)`,
		`INSERT INTO episodes (id, title_id, season_number, number, name, filename, size_bytes, status, watched_at, progress_seconds, runtime_seconds)
		 VALUES (1, 1, 1, 1, 'Fixture Episode One', 'fixture.s01e01.mkv', 1073741824, 'downloaded', '2026-01-02 03:04:05', 3600, 3600)`,
		`INSERT INTO episodes (id, title_id, season_number, number, name, filename, size_bytes, status, progress_seconds, runtime_seconds)
		 VALUES (2, 1, 1, 2, 'Fixture Episode Two', 'fixture.s01e02.mkv', 1073741824, 'available', 0, 3600)`,
		`INSERT INTO episodes (id, title_id, season_number, number, name, filename, size_bytes, status, progress_seconds, runtime_seconds)
		 VALUES (3, 2, 1, 1, 'Fixture Movie', 'fixture.movie.mkv', 2147483648, 'downloaded', 0, 7200)`,
		`INSERT INTO download_jobs (id, episode_id, title_id, url, dest_path, status, bytes_downloaded, total_bytes, download_speed_bps)
		 VALUES (1, 1, 1, 'http://fixture.invalid/show/s01e01', '/fixture-library/Fixture Show/fixture.s01e01.mkv', 'complete', 1073741824, 1073741824, 0)`,
		`INSERT INTO download_jobs (id, episode_id, title_id, url, dest_path, status, bytes_downloaded, total_bytes, download_speed_bps)
		 VALUES (2, 2, 1, 'http://fixture.invalid/show/s01e02', '/fixture-library/Fixture Show/fixture.s01e02.mkv', 'queued', 0, 1073741824, 0)`,
	}
	for _, q := range stmts {
		if _, err := db.ExecContext(ctx, q); err != nil {
			t.Fatalf("seed fixture: %v\nSQL: %s", err, q)
		}
	}
}

func TestWriteUpgradeFixtures(t *testing.T) {
	if os.Getenv("CIRCLEFLIX_WRITE_UPGRADE_FIXTURES") != "1" {
		t.Skip("set CIRCLEFLIX_WRITE_UPGRADE_FIXTURES=1 to regenerate testdata/upgrade fixtures")
	}
	dir := upgradeFixtureDir()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "v1.db")
	_ = os.Remove(path)
	for _, suffix := range []string{"-wal", "-shm"} {
		_ = os.Remove(path + suffix)
	}
	raw, err := sql.Open("sqlite", dsn(path))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = raw.Close() }()
	ctx := context.Background()
	if err := raw.PingContext(ctx); err != nil {
		t.Fatal(err)
	}
	// Apply only up to v1 so the fixture stays version 1 even after
	// later migrations land (extend the cap when adding v2 fixtures).
	entries, err := fs.ReadDir(migrations.FS, ".")
	if err != nil {
		t.Fatal(err)
	}
	subset := fstest.MapFS{}
	for _, e := range entries {
		if ver, _, ok := parseMigrationName(e.Name()); ok && ver <= 1 {
			data, err := fs.ReadFile(migrations.FS, e.Name())
			if err != nil {
				t.Fatal(err)
			}
			subset[e.Name()] = &fstest.MapFile{Data: data}
		}
	}
	if _, err := migrate(ctx, raw, subset, ""); err != nil {
		t.Fatalf("migrate fixture: %v", err)
	}
	seedUpgradeFixture(t, raw)
	if err := raw.Close(); err != nil {
		t.Fatal(err)
	}
	t.Logf("wrote %s", path)
}

// TestUpgradeFixtures migrates every committed per-version fixture to
// HEAD (through the real Open path, so backups and integrity checks
// run) and asserts the seeded library survives intact.
func TestUpgradeFixtures(t *testing.T) {
	t.Parallel()
	dir := upgradeFixtureDir()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Skipf("no upgrade fixtures yet: %v", err)
	}
	found := false
	for _, e := range entries {
		if e.IsDir() || filepath.Ext(e.Name()) != ".db" {
			continue
		}
		found = true
		name := e.Name()
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			work := filepath.Join(t.TempDir(), "work.db")
			data, err := os.ReadFile(filepath.Join(dir, name))
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(work, data, 0o644); err != nil {
				t.Fatal(err)
			}
			handle, info, err := OpenWithInfo(ctx, work)
			if err != nil {
				t.Fatalf("open fixture: %v", err)
			}
			defer func() { _ = handle.Close() }()
			if info.ReadOnly {
				t.Fatal("fixture opened read-only, want writable migrated open")
			}
			var titles, watched, jobs, queued int
			if err := handle.QueryRowContext(ctx, `SELECT COUNT(*) FROM titles`).Scan(&titles); err != nil {
				t.Fatal(err)
			}
			if err := handle.QueryRowContext(ctx, `SELECT COUNT(*) FROM episodes WHERE watched_at IS NOT NULL`).Scan(&watched); err != nil {
				t.Fatal(err)
			}
			if err := handle.QueryRowContext(ctx, `SELECT COUNT(*) FROM download_jobs`).Scan(&jobs); err != nil {
				t.Fatal(err)
			}
			if err := handle.QueryRowContext(ctx, `SELECT COUNT(*) FROM download_jobs WHERE status='queued'`).Scan(&queued); err != nil {
				t.Fatal(err)
			}
			if titles != 2 || watched != 1 || jobs != 2 || queued != 1 {
				t.Errorf("migrated fixture = titles %d watched %d jobs %d queued %d, want 2/1/2/1", titles, watched, jobs, queued)
			}
		})
	}
	if !found {
		t.Skip("no v*.db upgrade fixtures committed yet")
	}
}
