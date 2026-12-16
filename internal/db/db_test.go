package db

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	_ "modernc.org/sqlite"

	"github.com/zaheen4/circleflix/internal/db/sqlc"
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
	if count != 1 {
		t.Errorf("schema_migrations count = %d, want 1", count)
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
	for i := range want {
		if filtered[i] != want[i] {
			t.Errorf("object %d (%s %s) differs:\n got: %q\nwant: %q", i, want[i].Type, want[i].Name, filtered[i].SQL, want[i].SQL)
		}
	}
}

func buildLegacyDB(t *testing.T, path string) {
	t.Helper()
	ctx := context.Background()
	parityData, err := os.ReadFile(filepath.Join("..", "..", "testdata", "parity", "schema.sql"))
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
		`SELECT version FROM schema_migrations`).Scan(&version); err != nil {
		t.Fatalf("read stamped version: %v", err)
	}
	if version != 1 {
		t.Errorf("stamped version = %d, want 1", version)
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

func TestUnknownFutureVersionFailsClosed(t *testing.T) {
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
	if _, err := Open(ctx, path); err == nil {
		t.Fatal("Open with future version 99: want error, got nil")
	} else if !strings.Contains(err.Error(), "newer than latest") {
		t.Errorf("error = %v, want newer-than-latest refusal", err)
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
		Genres:           json.RawMessage(`["Drama", "Sci-Fi"]`),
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

func TestLegacyDBFixtureRoundTrip(t *testing.T) {
	t.Parallel()
	dir := filepath.Join("..", "..", "testdata", "parity", "legacy-db")
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Skipf("legacy DB fixtures not delivered yet (%v); parent wires integration after QA delivers them", err)
	}
	var fixture string
	for _, e := range entries {
		name := e.Name()
		if strings.HasSuffix(name, ".db") || strings.HasSuffix(name, ".sqlite") || strings.HasSuffix(name, ".sqlite3") {
			fixture = filepath.Join(dir, name)
			break
		}
	}
	if fixture == "" {
		t.Skip("no legacy DB fixture file in testdata/parity/legacy-db")
	}
	data, err := os.ReadFile(fixture)
	if err != nil {
		t.Fatal(err)
	}
	// Copy: Open migrates (stamps) in place; never mutate the fixture.
	copyPath := filepath.Join(t.TempDir(), "legacy-copy.db")
	if err := os.WriteFile(copyPath, data, 0o644); err != nil {
		t.Fatal(err)
	}
	db, err := Open(context.Background(), copyPath)
	if err != nil {
		t.Fatalf("Open legacy fixture %s: %v", fixture, err)
	}
	defer func() { _ = db.Close() }()
	var version int
	if err := db.QueryRowContext(context.Background(),
		`SELECT version FROM schema_migrations ORDER BY version DESC LIMIT 1`).Scan(&version); err != nil {
		t.Fatalf("read stamped version from fixture: %v", err)
	}
	if version != 1 {
		t.Errorf("fixture schema version = %d, want stamped 1", version)
	}
	// Row counts from legacy-db/expected.json.
	wantCounts := map[string]int{
		"titles": 2, "seasons": 2, "episodes": 3, "download_jobs": 2, "sources": 1,
	}
	for table, want := range wantCounts {
		var count int
		if err := db.QueryRowContext(context.Background(),
			`SELECT COUNT(*) FROM `+table).Scan(&count); err != nil {
			t.Fatalf("count %s: %v", table, err)
		}
		if count != want {
			t.Errorf("%s rows = %d, want %d (expected.json)", table, count, want)
		}
	}
	// Original fixture must be untouched (we opened a copy).
	after, err := os.ReadFile(fixture)
	if err != nil {
		t.Fatal(err)
	}
	if len(after) != len(data) {
		t.Errorf("fixture changed size %d -> %d; Open must not mutate the fixture", len(data), len(after))
	}
}
