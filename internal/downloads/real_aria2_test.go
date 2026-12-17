package downloads

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/zaheen4/circleflix/internal/config"
	"github.com/zaheen4/circleflix/internal/db"
	"github.com/zaheen4/circleflix/internal/db/sqlc"
)

// TestRealAria2DownloadLoop exercises the worker against a real aria2c
// binary and a local HTTP file server. Opt-in because it spawns a real
// process and uses loopback networking:
//
//	RUN_REAL_ARIA2_TEST=1 go test ./internal/downloads/ -run TestRealAria2DownloadLoop
func TestRealAria2DownloadLoop(t *testing.T) {
	if os.Getenv("RUN_REAL_ARIA2_TEST") != "1" {
		t.Skip("set RUN_REAL_ARIA2_TEST=1 to run against a real aria2c binary")
	}
	aria2c, err := exec.LookPath("aria2c")
	if err != nil {
		t.Skipf("aria2c not on PATH: %v", err)
	}
	_ = aria2c

	root := t.TempDir()
	// Deterministic 3 MiB payload served over HTTP with Range support.
	payload := make([]byte, 3*1024*1024)
	for i := range payload {
		payload[i] = byte(i % 251)
	}
	payloadPath := filepath.Join(root, "serve", "file.bin")
	if err := os.MkdirAll(filepath.Dir(payloadPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(payloadPath, payload, 0o644); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.FileServer(http.Dir(filepath.Dir(payloadPath))))
	defer server.Close()
	fileURL := server.URL + "/file.bin"

	cfg := &config.Config{
		ConfigDir:              filepath.Join(root, "config"),
		StateDir:               filepath.Join(root, "state"),
		LibraryPath:            filepath.Join(root, "library"),
		Port:                   18765,
		PlayerMode:             "auto",
		PauseOnLowBattery:      false,
		MaxConcurrentDownloads: 1,
		MaxConnectionsPerFile:  4,
	}
	dbPath := filepath.Join(root, "state", "test.db")
	if err := os.MkdirAll(filepath.Dir(dbPath), 0o755); err != nil {
		t.Fatal(err)
	}
	sqldb, err := db.Open(context.Background(), dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = sqldb.Close() }()
	queries := sqlc.New(sqldb)

	ctx := context.Background()
	title, err := queries.InsertTitle(ctx, sqlc.InsertTitleParams{
		Kind: "tv", Name: "Real Aria2 Show", Genres: `["Drama"]`,
		Year: sql.NullInt64{Int64: 2024, Valid: true},
	})
	if err != nil {
		t.Fatal(err)
	}
	ep, err := queries.InsertEpisode(ctx, sqlc.InsertEpisodeParams{
		TitleID:      title.ID,
		SeasonNumber: sql.NullInt64{Int64: 1, Valid: true},
		Number:       sql.NullInt64{Int64: 1, Valid: true},
		Name:         sql.NullString{String: "Pilot", Valid: true},
		Filename:     sql.NullString{String: "file.bin", Valid: true},
		FileUrl:      sql.NullString{String: fileURL, Valid: true},
		SizeBytes:    sql.NullInt64{Int64: int64(len(payload)), Valid: true},
		Status:       "available",
	})
	if err != nil {
		t.Fatal(err)
	}

	worker := NewWorker(cfg, queries, nil, Options{
		DB:           sqldb,
		PollInterval: 100 * time.Millisecond,
		Logger:       slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	defer func() { _ = worker.Stop(context.Background()) }()

	job, err := worker.CreateJob(ctx, title, ep)
	if err != nil {
		t.Fatal(err)
	}
	if err := worker.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if err := worker.Enqueue(ctx, []int64{job.ID}); err != nil {
		t.Fatal(err)
	}

	deadline := time.Now().Add(120 * time.Second)
	var done sqlc.DownloadJob
	for time.Now().Before(deadline) {
		done, err = queries.GetDownloadJob(ctx, job.ID)
		if err != nil {
			t.Fatal(err)
		}
		if done.Status == "complete" {
			break
		}
		if done.Status == "error" {
			t.Fatalf("job ended in error: %v", done.Error)
		}
		time.Sleep(200 * time.Millisecond)
	}
	if done.Status != "complete" {
		t.Fatalf("job did not complete in time (status=%s)", done.Status)
	}

	dest := done.DestPath
	if dest == "" {
		t.Fatal("completed job has empty dest_path")
	}
	got, err := os.ReadFile(dest)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != len(payload) {
		t.Fatalf("downloaded size %d != payload %d", len(got), len(payload))
	}
	if sha256.Sum256(got) != sha256.Sum256(payload) {
		t.Fatal("downloaded content hash mismatch")
	}

	updated, err := queries.GetEpisode(ctx, ep.ID)
	if err != nil {
		t.Fatal(err)
	}
	if updated.Status != "downloaded" {
		t.Fatalf("episode status = %q, want downloaded", updated.Status)
	}
}
