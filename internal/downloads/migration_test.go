package downloads

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/zaheen4/circleflix/internal/db/sqlc"
)

func writeTestFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestMoveLibraryFile(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	src := filepath.Join(root, "a", "file.mkv")
	dst := filepath.Join(root, "b", "file.mkv")
	writeTestFile(t, src, "hello-migration")

	if err := moveLibraryFile(context.Background(), src, dst); err != nil {
		t.Fatalf("move: %v", err)
	}
	data, err := os.ReadFile(dst)
	if err != nil || string(data) != "hello-migration" {
		t.Fatalf("dst content = %q, %v", data, err)
	}
	if _, err := os.Stat(src); !os.IsNotExist(err) {
		t.Fatalf("src still exists after move: %v", err)
	}
}

func TestMoveLibraryFileCollisionAndResume(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	src := filepath.Join(root, "a", "file.mkv")
	dst := filepath.Join(root, "b", "file.mkv")
	writeTestFile(t, src, "hello-migration")

	// Different-size destination: collision error, both copies intact.
	writeTestFile(t, dst, "other")
	if err := moveLibraryFile(context.Background(), src, dst); err == nil {
		t.Fatal("move into different-size dst = nil, want collision error")
	}
	if _, err := os.Stat(src); err != nil {
		t.Fatalf("src lost after collision: %v", err)
	}

	// Same-size but different content: collision error, source kept
	// (size alone must never prove the destination is the same file).
	writeTestFile(t, dst, "HELLO-MIGRATION")
	if err := moveLibraryFile(context.Background(), src, dst); err == nil {
		t.Fatal("move into same-size different-content dst = nil, want collision error")
	}
	if _, err := os.Stat(src); err != nil {
		t.Fatalf("src lost after same-size collision: %v", err)
	}

	// Same-size destination counts as already moved (resume path).
	writeTestFile(t, dst, "hello-migration")
	if err := moveLibraryFile(context.Background(), src, dst); err != nil {
		t.Fatalf("resume move: %v", err)
	}
	if _, err := os.Stat(src); !os.IsNotExist(err) {
		t.Fatalf("src still exists after resume move: %v", err)
	}
}

func TestRunLibraryMigration(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t, Options{})
	ctx := context.Background()
	title, ep := env.seedTitleEpisode(t, "Show", "downloaded")

	fromDir := filepath.Join(env.root, "old-library")
	toDir := filepath.Join(env.root, "new-library")
	// Simulate post-restart config: worker library path is the new one.
	env.cfg.LibraryPath = toDir

	src := migrationDest(fromDir, title, ep)
	dst := migrationDest(toDir, title, ep)
	writeTestFile(t, src, "episode-bytes")

	job := env.enqueueEpisode(t, title, ep)
	// CreateJob marked the episode queued; a completed download reads
	// downloaded again, which is what the migration enumerates.
	if err := env.queries.SetEpisodeStatus(ctx, sqlc.SetEpisodeStatusParams{
		Status: "downloaded", ID: ep.ID,
	}); err != nil {
		t.Fatal(err)
	}
	if err := env.queries.UpdateDownloadJobDest(ctx, sqlc.UpdateDownloadJobDestParams{
		DestPath: src, ID: job.ID,
	}); err != nil {
		t.Fatal(err)
	}
	plan := LibraryMigration{FromPath: fromDir, ToPath: toDir}
	if err := WritePendingMigration(env.cfg.LibraryMigrationPath(), plan); err != nil {
		t.Fatal(err)
	}
	if st := env.worker.MigrationStatus(); st.State != "pending" {
		t.Fatalf("pre-run status = %+v, want pending", st)
	}

	env.worker.RunLibraryMigration(ctx)

	data, err := os.ReadFile(dst)
	if err != nil || string(data) != "episode-bytes" {
		t.Fatalf("dst content = %q, %v (status=%+v src=%s dst=%s)", data, err, env.worker.MigrationStatus(), src, dst)
	}
	if _, err := os.Stat(src); !os.IsNotExist(err) {
		t.Fatalf("src still exists: %v", err)
	}
	got, err := env.queries.GetDownloadJob(ctx, job.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.DestPath != dst {
		t.Errorf("job dest = %q, want %q", got.DestPath, dst)
	}
	if _, err := os.Stat(env.cfg.LibraryMigrationPath()); !os.IsNotExist(err) {
		t.Fatalf("pending plan still exists: %v", err)
	}
	st := env.worker.MigrationStatus()
	if st.State != "done" || st.Total != 1 || st.Done != 1 || len(st.Failures) != 0 {
		t.Errorf("status = %+v, want done 1/1 no failures", st)
	}
}

func TestRunLibraryMigrationCollisionKeepsSource(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t, Options{})
	ctx := context.Background()
	title, ep := env.seedTitleEpisode(t, "Show", "downloaded")
	fromDir := filepath.Join(env.root, "old-library")
	toDir := filepath.Join(env.root, "new-library")
	env.cfg.LibraryPath = toDir

	src := migrationDest(fromDir, title, ep)
	dst := migrationDest(toDir, title, ep)
	writeTestFile(t, src, "episode-bytes")
	writeTestFile(t, dst, "different-bytes!")

	if err := WritePendingMigration(env.cfg.LibraryMigrationPath(),
		LibraryMigration{FromPath: fromDir, ToPath: toDir}); err != nil {
		t.Fatal(err)
	}
	env.worker.RunLibraryMigration(ctx)

	st := env.worker.MigrationStatus()
	if st.State != "failed" || len(st.Failures) != 1 {
		t.Fatalf("status = %+v, want failed with 1 failure", st)
	}
	if _, err := os.Stat(src); err != nil {
		t.Fatalf("source lost on collision: %v", err)
	}
	// The plan must survive a failed run so a later restart retries
	// the unmoved file instead of abandoning it in the old library.
	if _, err := env.worker.pendingMigration(); err != nil || st.State != "failed" {
		t.Fatalf("plan lost after failed migration: %v", err)
	}
	if plan, _ := env.worker.pendingMigration(); plan == nil {
		t.Fatal("pending plan deleted after failed migration")
	}
}

func TestRunLibraryMigrationCarriesPartials(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t, Options{})
	ctx := context.Background()
	title, ep := env.seedTitleEpisode(t, "Show", "available")
	fromDir := filepath.Join(env.root, "old-library")
	toDir := filepath.Join(env.root, "new-library")
	env.cfg.LibraryPath = toDir

	// Pause first so the worker's poll loop cannot start the job
	// (status downloading) before the migration scans candidates —
	// that race made this test flaky under full-suite load.
	if _, err := env.worker.PauseAll(ctx); err != nil {
		t.Fatal(err)
	}

	// Queued job whose partial download sits in the old library.
	job := env.enqueueEpisode(t, title, ep)
	src := migrationDest(fromDir, title, ep)
	dst := migrationDest(toDir, title, ep)
	writeTestFile(t, src, "partial-bytes")
	writeTestFile(t, src+".aria2", "control-state")
	if err := env.queries.UpdateDownloadJobDest(ctx, sqlc.UpdateDownloadJobDestParams{
		DestPath: src, ID: job.ID,
	}); err != nil {
		t.Fatal(err)
	}
	if err := WritePendingMigration(env.cfg.LibraryMigrationPath(),
		LibraryMigration{FromPath: fromDir, ToPath: toDir}); err != nil {
		t.Fatal(err)
	}

	env.worker.RunLibraryMigration(ctx)

	data, err := os.ReadFile(dst)
	if err != nil || string(data) != "partial-bytes" {
		t.Fatalf("dst partial = %q, %v (status=%+v)", data, err, env.worker.MigrationStatus())
	}
	ctrl, err := os.ReadFile(dst + ".aria2")
	if err != nil || string(ctrl) != "control-state" {
		t.Fatalf("dst control = %q, %v", ctrl, err)
	}
	if _, err := os.Stat(src); !os.IsNotExist(err) {
		t.Fatalf("src partial still exists: %v", err)
	}
	if _, err := os.Stat(src + ".aria2"); !os.IsNotExist(err) {
		t.Fatalf("src control still exists: %v", err)
	}
	got, err := env.queries.GetDownloadJob(ctx, job.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.DestPath != dst {
		t.Errorf("job dest = %q, want %q", got.DestPath, dst)
	}
	st := env.worker.MigrationStatus()
	if st.State != "done" || st.Total != 1 || st.Done != 1 || len(st.Failures) != 0 {
		t.Errorf("status = %+v, want done 1/1 no failures", st)
	}
}
