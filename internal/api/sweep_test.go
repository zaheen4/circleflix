package api

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/zaheen4/circleflix/internal/db"
)

func TestStartupSweepEmptyDirsAndThumbLRU(t *testing.T) {
	t.Parallel()
	srv, _, cfg, _ := settingsTestServer(t)

	emptyNested := filepath.Join(cfg.LibraryPath, "Show", "Season 1")
	if err := os.MkdirAll(emptyNested, 0o755); err != nil {
		t.Fatal(err)
	}
	keepFile := filepath.Join(cfg.LibraryPath, "Keep", "movie.mkv")
	if err := os.MkdirAll(filepath.Dir(keepFile), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keepFile, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Two sparse 200 MB thumbs: over the 256 MB cap, oldest evicted.
	thumbDir := cfg.ThumbCacheDir()
	if err := os.MkdirAll(thumbDir, 0o755); err != nil {
		t.Fatal(err)
	}
	oldThumb := filepath.Join(thumbDir, "old.jpg")
	newThumb := filepath.Join(thumbDir, "new.jpg")
	for _, p := range []string{oldThumb, newThumb} {
		f, err := os.Create(p)
		if err != nil {
			t.Fatal(err)
		}
		if err := f.Truncate(200 << 20); err != nil {
			t.Fatal(err)
		}
		_ = f.Close()
	}
	old := time.Now().Add(-48 * time.Hour)
	if err := os.Chtimes(oldThumb, old, old); err != nil {
		t.Fatal(err)
	}

	srv.StartupSweep()

	if _, err := os.Stat(emptyNested); !os.IsNotExist(err) {
		t.Errorf("empty nested dir survived sweep (err %v)", err)
	}
	if _, err := os.Stat(keepFile); err != nil {
		t.Errorf("non-empty library file removed: %v", err)
	}
	if _, err := os.Stat(oldThumb); !os.IsNotExist(err) {
		t.Errorf("oldest thumb not evicted (err %v)", err)
	}
	if _, err := os.Stat(newThumb); err != nil {
		t.Errorf("newer thumb evicted: %v", err)
	}
}

func TestStartupSweepUnreferencedPosters(t *testing.T) {
	t.Parallel()
	srv, _, cfg, _ := settingsTestServer(t)
	sqldb, err := db.Open(context.Background(), ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sqldb.Close() })
	srv.deps.DB = sqldb
	if _, err := sqldb.Exec(
		"INSERT INTO titles (kind, name, genres, poster_relpath) VALUES ('tv', 'Sweep Show', '[]', 'posters/kept.jpg')",
	); err != nil {
		t.Fatal(err)
	}
	_ = sql.ErrNoRows

	postersDir := cfg.PostersDir()
	if err := os.MkdirAll(postersDir, 0o755); err != nil {
		t.Fatal(err)
	}
	kept := filepath.Join(postersDir, "kept.jpg")
	stale := filepath.Join(postersDir, "stale.jpg")
	for _, p := range []string{kept, stale} {
		if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	before := time.Now().Add(-time.Hour)
	for _, p := range []string{kept, stale} {
		if err := os.Chtimes(p, before, before); err != nil {
			t.Fatal(err)
		}
	}
	srv.StartupSweep()
	if _, err := os.Stat(kept); err != nil {
		t.Errorf("referenced poster removed: %v", err)
	}
	if _, err := os.Stat(stale); !os.IsNotExist(err) {
		t.Errorf("unreferenced stale poster survived (err %v)", err)
	}
}
