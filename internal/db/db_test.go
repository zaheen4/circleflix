package db

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	_ "modernc.org/sqlite"

	"github.com/zaheen4/circleflix/internal/db/sqlc"
	"github.com/zaheen4/circleflix/migrations"
)

func openTemp(t *testing.T) (*sql.DB, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "test.db")
	db, err := Open(context.Background(), path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db, path
}

func pragmaString(t *testing.T, db *sql.DB, pragma string) string {
	t.Helper()
	var v string
	if err := db.QueryRowContext(context.Background(), "PRAGMA "+pragma).Scan(&v); err != nil {
		t.Fatalf("PRAGMA %s: %v", pragma, err)
	}
	return v
}

func pragmaInt(t *testing.T, db *sql.DB, pragma string) int {
	t.Helper()
	var v int
	if err := db.QueryRowContext(context.Background(), "PRAGMA "+pragma).Scan(&v); err != nil {
		t.Fatalf("PRAGMA %s: %v", pragma, err)
	}
	return v
}

func TestFreshOpenAppliesBaselineAndPragmas(t *testing.T) {
	t.Parallel()
	db, _ := openTemp(t)
	ctx := context.Background()

	if got := pragmaString(t, db, "journal_mode"); got != "wal" {
		t.Errorf("journal_mode = %q, want wal", got)
	}
	if got := pragmaInt(t, db, "foreign_keys"); got != 1 {
		t.Errorf("foreign_keys = %d, want 1", got)
	}
	if got := pragmaInt(t, db, "synchronous"); got != 1 {
		t.Errorf("synchronous = %d, want 1 (NORMAL)", got)
	}
	if got := pragmaInt(t, db, "busy_timeout"); got != 5000 {
		t.Errorf("busy_timeout = %d, want 5000", got)
	}

	var version int
	var name, checksum string
	if err := db.QueryRowContext(ctx,
		`SELECT version, name, checksum FROM schema_migrations`).Scan(&version, &name, &checksum); err != nil {
		t.Fatalf("read schema_migrations: %v", err)
	}
	if version != 1 || name != "baseline" {
		t.Errorf("schema_migrations = (%d, %q), want (1, baseline)", version, name)
	}
	data, err := os.ReadFile(filepath.Join("..", "..", "migrations", "0001_baseline.sql"))
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(data)
	if want := hex.EncodeToString(sum[:]); checksum != want {
		t.Errorf("checksum = %s, want sha256(file) %s", checksum, want)
	}

}

func TestReopenIsIdempotent(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "test.db")
	ctx := context.Background()
	first, err := Open(ctx, path)
	if err != nil {
		t.Fatalf("first Open: %v", err)
	}
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	second, err := Open(ctx, path)
	if err != nil {
		t.Fatalf("second Open: %v", err)
	}
	defer func() { _ = second.Close() }()
	var count int
	if err := second.QueryRowContext(ctx, `SELECT COUNT(*) FROM schema_migrations`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 2 {
		t.Errorf("schema_migrations count = %d, want 2", count)
	}
}

type schemaObject struct {
	Type string
	Name string
	SQL  string
}

func schemaObjects(t *testing.T, db *sql.DB) []schemaObject {
	t.Helper()
	rows, err := db.QueryContext(context.Background(),
		`SELECT type, name, sql FROM sqlite_master WHERE sql IS NOT NULL ORDER BY type, name`)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var out []schemaObject
	for rows.Next() {
		var o schemaObject
		if err := rows.Scan(&o.Type, &o.Name, &o.SQL); err != nil {
			t.Fatal(err)
		}
		out = append(out, o)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestMigratedSchemaMatchesParitySchemaSQL(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	// Expected: build a DB straight from the parity DDL truth.
	parityData, err := os.ReadFile(filepath.Join("..", "..", "testdata", "parity", "schema.sql"))
	if err != nil {
		t.Fatal(err)
	}
	expectedDB, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = expectedDB.Close() }()
	if _, err := expectedDB.ExecContext(ctx, string(parityData)); err != nil {
		t.Fatalf("apply parity schema.sql: %v", err)
	}
	want := schemaObjects(t, expectedDB)

	gotDB, _ := openTemp(t)
	got := schemaObjects(t, gotDB)
	// schema_migrations is Go-only bookkeeping, not part of parity schema.
	filtered := got[:0]
	for _, o := range got {
		if o.Name == "schema_migrations" || o.Name == "sqlite_autoindex_schema_migrations_1" {
			continue
		}
		filtered = append(filtered, o)
	}
	sort.Slice(want, func(i, j int) bool {
		if want[i].Type != want[j].Type {
			return want[i].Type < want[j].Type
		}
		return want[i].Name < want[j].Name
	})
	if len(filtered) != len(want) {
		t.Fatalf("object count = %d, want %d\n got: %+v\nwant: %+v", len(filtered), len(want), filtered, want)
	}
	normalize := func(s string) string { return strings.ReplaceAll(s, "\r\n", "\n") }
	for i := range filtered {
		filtered[i].SQL = normalize(filtered[i].SQL)
	}
	for i := range want {
		want[i].SQL = normalize(want[i].SQL)
	}
	for i := range want {
		if filtered[i] != want[i] {
			t.Errorf("object %d (%s %s) differs:\n got: %q\nwant: %q", i, want[i].Type, want[i].Name, filtered[i].SQL, want[i].SQL)
		}
	}
}

func buildLegacyDB(t *testing.T, path string) {
	t.Helper()
	ctx := context.Background()
	// A legacy DB is exactly the baseline schema (the parity file
	// now also carries later migrations' tables, which would
	// collide with applying them here).
	parityData, err := fs.ReadFile(migrations.FS, "0001_baseline.sql")
	if err != nil {
		t.Fatal(err)
	}
	raw, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = raw.Close() }()
	if _, err := raw.ExecContext(ctx, string(parityData)); err != nil {
		t.Fatalf("build legacy DB: %v", err)
	}
	if _, err := raw.ExecContext(ctx,
		`INSERT INTO titles (id, kind, name) VALUES (1, 'tv', 'Legacy Show')`); err != nil {
		t.Fatalf("seed legacy title: %v", err)
	}
}

func TestExistingLegacyDBStampedWithoutDDL(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "legacy.db")
	buildLegacyDB(t, path)

	db, err := Open(context.Background(), path)
	if err != nil {
		t.Fatalf("Open legacy DB: %v", err)
	}
	defer func() { _ = db.Close() }()

	var name string
	if err := db.QueryRowContext(context.Background(),
		`SELECT name FROM titles WHERE id = 1`).Scan(&name); err != nil {
		t.Fatalf("legacy row lost: %v", err)
	}
	if name != "Legacy Show" {
		t.Errorf("legacy title name = %q, want Legacy Show", name)
	}
	var version int
	if err := db.QueryRowContext(context.Background(),
		`SELECT MAX(version) FROM schema_migrations`).Scan(&version); err != nil {
		t.Fatalf("read stamped version: %v", err)
	}
	// Stamped at 1 without re-running baseline DDL, then later
	// migrations apply normally on top.
	if version != 2 {
		t.Errorf("stamped version = %d, want 2", version)
	}
}

func TestChecksumMismatchFailsClosed(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "test.db")
	ctx := context.Background()
	first, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := first.ExecContext(ctx,
		`UPDATE schema_migrations SET checksum = 'bogus' WHERE version = 1`); err != nil {
		t.Fatal(err)
	}
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(ctx, path); err == nil {
		t.Fatal("Open with tampered checksum: want error, got nil")
	} else if !strings.Contains(err.Error(), "checksum mismatch") {
		t.Errorf("error = %v, want checksum mismatch", err)
	}
}

func TestOpenFutureVersionReadOnly(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "test.db")
	ctx := context.Background()
	first, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := first.ExecContext(ctx,
		`INSERT INTO schema_migrations (version, name, checksum) VALUES (99, 'future', 'x')`); err != nil {
		t.Fatal(err)
	}
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}

	handle, info, err := OpenWithInfo(ctx, path)
	if err != nil {
		t.Fatalf("OpenWithInfo future version: %v", err)
	}
	defer func() { _ = handle.Close() }()
	if !info.ReadOnly {
		t.Error("ReadOnly = false, want downgrade read-only open")
	}
	if info.SchemaVersion != 99 {
		t.Errorf("SchemaVersion = %d, want 99", info.SchemaVersion)
	}
	if _, err := handle.ExecContext(ctx,
		`INSERT INTO schema_migrations (version, name, checksum) VALUES (100, 'x', 'y')`); err == nil {
		t.Error("write on read-only handle: want error, got nil")
	}
	var count int
	if err := handle.QueryRowContext(ctx, `SELECT COUNT(*) FROM schema_migrations`).Scan(&count); err != nil {
		t.Fatalf("read on read-only handle: %v", err)
	}
	if count != 3 {
		t.Errorf("schema_migrations rows = %d, want 3 (baseline + journal + future)", count)
	}
}
func TestMigrateWithCustomFSAppliesInOrder(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	raw, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = raw.Close() }()
	fsys := fstest.MapFS{
		"0001_one.sql": {Data: []byte(`CREATE TABLE t1 (id INTEGER PRIMARY KEY);`)},
		"0002_two.sql": {Data: []byte(`CREATE TABLE t2 (id INTEGER PRIMARY KEY);`)},
	}
	if err := Migrate(ctx, raw, fsys); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	var count int
	if err := raw.QueryRowContext(ctx, `SELECT COUNT(*) FROM schema_migrations`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 2 {
		t.Errorf("applied migrations = %d, want 2", count)
	}
	// Second run: no-op.
	if err := Migrate(ctx, raw, fsys); err != nil {
		t.Fatalf("idempotent Migrate: %v", err)
	}
}

func TestSQLCQueryRoundTrip(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db, _ := openTemp(t)
	q := sqlc.New(db)

	title, err := q.InsertTitle(ctx, sqlc.InsertTitleParams{
		Kind:             "tv",
		Name:             "Parity Show",
		Year:             sql.NullInt64{Int64: 2026, Valid: true},
		Synopsis:         sql.NullString{String: "A parity-fixture television series.", Valid: true},
		Genres:           `["Drama", "Sci-Fi"]`,
		Rating:           sql.NullFloat64{Float64: 8.5, Valid: true},
		TvmazeID:         sql.NullInt64{Int64: 999001, Valid: true},
		AutoDownloadNext: false,
	})
	if err != nil {
		t.Fatalf("InsertTitle: %v", err)
	}
	if title.ID == 0 || title.Name != "Parity Show" {
		t.Fatalf("InsertTitle returned %+v", title)
	}

	watchedAt := time.Date(2026, 1, 2, 12, 0, 0, 0, time.UTC)
	ep, err := q.InsertEpisode(ctx, sqlc.InsertEpisodeParams{
		TitleID:         title.ID,
		SeasonNumber:    sql.NullInt64{Int64: 1, Valid: true},
		Number:          sql.NullInt64{Int64: 1, Valid: true},
		Name:            sql.NullString{String: "Pilot", Valid: true},
		Status:          "downloaded",
		WatchedAt:       sql.NullTime{Time: watchedAt, Valid: true},
		ProgressSeconds: 2700,
		RuntimeSeconds:  sql.NullInt64{Int64: 3600, Valid: true},
	})
	if err != nil {
		t.Fatalf("InsertEpisode: %v", err)
	}

	gotTitle, err := q.GetTitle(ctx, title.ID)
	if err != nil {
		t.Fatalf("GetTitle: %v", err)
	}
	if gotTitle.TvmazeID.Int64 != 999001 {
		t.Errorf("GetTitle tvmaze_id = %v, want 999001", gotTitle.TvmazeID)
	}
	titles, err := q.ListTitles(ctx)
	if err != nil || len(titles) != 1 {
		t.Fatalf("ListTitles = %v rows, err %v", len(titles), err)
	}

	eps, err := q.ListEpisodesByTitle(ctx, title.ID)
	if err != nil || len(eps) != 1 || eps[0].ID != ep.ID {
		t.Fatalf("ListEpisodesByTitle = %+v, err %v", eps, err)
	}

	if err := q.UpdateEpisodeProgress(ctx, sqlc.UpdateEpisodeProgressParams{
		ProgressSeconds: 3000, ID: ep.ID,
	}); err != nil {
		t.Fatalf("UpdateEpisodeProgress: %v", err)
	}
	if err := q.SetEpisodeWatchedAt(ctx, sqlc.SetEpisodeWatchedAtParams{
		WatchedAt: sql.NullTime{}, ID: ep.ID,
	}); err != nil {
		t.Fatalf("SetEpisodeWatchedAt(clear): %v", err)
	}
	gotEp, err := q.GetEpisode(ctx, ep.ID)
	if err != nil {
		t.Fatalf("GetEpisode: %v", err)
	}
	if gotEp.ProgressSeconds != 3000 {
		t.Errorf("progress = %d, want 3000", gotEp.ProgressSeconds)
	}
	if gotEp.WatchedAt.Valid {
		t.Errorf("watched_at = %v, want NULL after clear", gotEp.WatchedAt)
	}

	job, err := q.InsertDownloadJob(ctx, sqlc.InsertDownloadJobParams{
		EpisodeID:  sql.NullInt64{Int64: ep.ID, Valid: true},
		TitleID:    title.ID,
		Url:        "https://example.invalid/ep1.mkv",
		DestPath:   "/tmp/ep1.mkv",
		Aria2Gid:   sql.NullString{String: "gid-1", Valid: true},
		Status:     "queued",
		TotalBytes: sql.NullInt64{Int64: 12345, Valid: true},
	})
	if err != nil {
		t.Fatalf("InsertDownloadJob: %v", err)
	}
	if err := q.UpdateDownloadJobStatus(ctx, sqlc.UpdateDownloadJobStatusParams{
		Status: "active", ID: job.ID,
	}); err != nil {
		t.Fatalf("UpdateDownloadJobStatus: %v", err)
	}
	if err := q.UpdateDownloadJobDest(ctx, sqlc.UpdateDownloadJobDestParams{
		DestPath: "/tmp/ep1-new.mkv", ID: job.ID,
	}); err != nil {
		t.Fatalf("UpdateDownloadJobDest: %v", err)
	}
	gotJob, err := q.GetDownloadJob(ctx, job.ID)
	if err != nil {
		t.Fatalf("GetDownloadJob: %v", err)
	}
	if gotJob.Status != "active" || gotJob.DestPath != "/tmp/ep1-new.mkv" {
		t.Errorf("job after updates = status %q dest %q", gotJob.Status, gotJob.DestPath)
	}
	jobs, err := q.ListDownloadJobs(ctx)
	if err != nil || len(jobs) != 1 {
		t.Fatalf("ListDownloadJobs = %d rows, err %v", len(jobs), err)
	}
}

func TestMigrateCreatesBackupAndPrunes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	root := t.TempDir()
	dbPath := filepath.Join(root, "test.db")
	backupDir := filepath.Join(root, "backups")

	raw, err := sql.Open("sqlite", dsn(dbPath))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = raw.Close() }()
	if err := raw.PingContext(ctx); err != nil {
		t.Fatal(err)
	}
	fsV1 := fstest.MapFS{
		"0001_one.sql": {Data: []byte(`CREATE TABLE t1 (id INTEGER PRIMARY KEY);`)},
	}
	backupPath, err := migrate(ctx, raw, fsV1, backupDir)
	if err != nil {
		t.Fatalf("migrate v1 (fresh): %v", err)
	}
	if backupPath != "" {
		t.Errorf("fresh migrate backup = %q, want none (no data to lose)", backupPath)
	}
	if _, err := raw.ExecContext(ctx, `INSERT INTO t1 (id) VALUES (7)`); err != nil {
		t.Fatal(err)
	}

	// Seed six older backups; pruning after the new one keeps five.
	if err := os.MkdirAll(backupDir, 0o755); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 6; i++ {
		name := fmt.Sprintf("pre-migration-20000101-00000%d-v1.db", i)
		if err := os.WriteFile(filepath.Join(backupDir, name), []byte("old"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	fsV2 := fstest.MapFS{
		"0001_one.sql": {Data: []byte(`CREATE TABLE t1 (id INTEGER PRIMARY KEY);`)},
		"0002_two.sql": {Data: []byte(`CREATE TABLE t2 (id INTEGER PRIMARY KEY);`)},
	}
	backupPath, err = migrate(ctx, raw, fsV2, backupDir)
	if err != nil {
		t.Fatalf("migrate v2: %v", err)
	}
	if backupPath == "" {
		t.Fatal("migrate v2 backup = empty, want snapshot path")
	}
	if _, err := os.Stat(backupPath); err != nil {
		t.Fatalf("backup file missing: %v", err)
	}
	entries, err := os.ReadDir(backupDir)
	if err != nil {
		t.Fatal(err)
	}
	backups := 0
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "pre-migration-") {
			backups++
		}
	}
	if backups != 5 {
		t.Errorf("backups kept = %d, want 5 (pruned to newest)", backups)
	}

	// The snapshot holds pre-migration state: t1 row present, no t2.
	snap, err := sql.Open("sqlite", dsn(backupPath))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = snap.Close() }()
	var n int
	if err := snap.QueryRowContext(ctx, `SELECT COUNT(*) FROM t1`).Scan(&n); err != nil || n != 1 {
		t.Errorf("backup t1 rows = %d, err %v; want 1", n, err)
	}
	var hasT2 int
	_ = snap.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='t2'`).Scan(&hasT2)
	if hasT2 != 0 {
		t.Errorf("backup contains t2 (post-migration table), want pre-migration snapshot")
	}
}
