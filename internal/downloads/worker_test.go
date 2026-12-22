package downloads

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zaheen4/circleflix/internal/config"
	"github.com/zaheen4/circleflix/internal/db"
	"github.com/zaheen4/circleflix/internal/db/sqlc"
)

type fakeEngine struct {
	mu           sync.Mutex
	running      bool
	startCalls   int
	stopCalls    int
	addCalls     []fakeAddCall
	statusFunc   func(gid string, call int) (StatusResult, error)
	statusCalls  map[string]int
	pausedGIDs   []string
	unpauseGIDs  []string
	removedGIDs  []string
	globalOpts   []map[string]string
	startErr     error
	pauseAllN    int
	unpauseCalls int
	gidSeq       int
}

type fakeAddCall struct {
	URL, Dir, Out string
	Extra         map[string]string
}

var _ Engine = (*fakeEngine)(nil)

func (f *fakeEngine) Running() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.running
}

func (f *fakeEngine) Start(ctx context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.startCalls++
	if f.startErr != nil {
		return f.startErr
	}
	f.running = true
	return nil
}

func (f *fakeEngine) setStartErr(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.startErr = err
}

func (f *fakeEngine) Stop(ctx context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.stopCalls++
	f.running = false
	return nil
}

func (f *fakeEngine) AddURI(ctx context.Context, url, dir, out string, extra map[string]string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.gidSeq++
	gid := fmt.Sprintf("gid-%d", f.gidSeq)
	f.addCalls = append(f.addCalls, fakeAddCall{URL: url, Dir: dir, Out: out, Extra: extra})
	return gid, nil
}

func (f *fakeEngine) Pause(ctx context.Context, gid string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.pausedGIDs = append(f.pausedGIDs, gid)
	return nil
}

func (f *fakeEngine) Unpause(ctx context.Context, gid string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.unpauseCalls++
	f.unpauseGIDs = append(f.unpauseGIDs, gid)
	return nil
}

func (f *fakeEngine) Remove(ctx context.Context, gid string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.removedGIDs = append(f.removedGIDs, gid)
	return nil
}

func (f *fakeEngine) PauseAll(ctx context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.pauseAllN++
	return nil
}

func (f *fakeEngine) UnpauseAll(ctx context.Context) error { return nil }

func (f *fakeEngine) ChangeGlobalOption(ctx context.Context, options map[string]string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.globalOpts = append(f.globalOpts, options)
	return nil
}

func (f *fakeEngine) Status(ctx context.Context, gid string) (StatusResult, error) {
	f.mu.Lock()
	if f.statusCalls == nil {
		f.statusCalls = map[string]int{}
	}
	f.statusCalls[gid]++
	call := f.statusCalls[gid]
	fn := f.statusFunc
	f.mu.Unlock()
	if fn != nil {
		return fn(gid, call)
	}
	return StatusResult{Status: "active", Completed: 0, DownloadSpeed: 1}, nil
}

func (f *fakeEngine) addCallCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.addCalls)
}

func (f *fakeEngine) starts() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.startCalls
}

type testEnv struct {
	root    string
	cfg     *config.Config
	db      *sql.DB
	queries *sqlc.Queries
	engine  *fakeEngine
	worker  *Worker
}

func newTestEnv(t *testing.T, opts Options) *testEnv {
	t.Helper()
	root := t.TempDir()
	cfg := &config.Config{
		ConfigDir:              filepath.Join(root, "config"),
		StateDir:               filepath.Join(root, "state"),
		LibraryPath:            filepath.Join(root, "library"),
		Port:                   18765,
		PlayerMode:             "auto",
		PauseOnLowBattery:      true,
		MaxConcurrentDownloads: 1,
		MaxConnectionsPerFile:  8,
	}
	dbPath := filepath.Join(root, "state", "test.db")
	if err := os.MkdirAll(filepath.Dir(dbPath), 0o755); err != nil {
		t.Fatal(err)
	}
	sqldb, err := db.Open(context.Background(), dbPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sqldb.Close() })
	engine := &fakeEngine{}
	if opts.PollInterval == 0 {
		opts.PollInterval = 2 * time.Millisecond
	}
	if opts.Logger == nil {
		opts.Logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	queries := sqlc.New(sqldb)
	if opts.DB == nil {
		opts.DB = sqldb
	}
	worker := NewWorker(cfg, queries, engine, opts)
	t.Cleanup(func() { _ = worker.Stop(context.Background()) })
	return &testEnv{root: root, cfg: cfg, db: sqldb, queries: queries, engine: engine, worker: worker}
}

func (e *testEnv) seedTitleEpisode(t *testing.T, name string, episodeStatus string) (sqlc.Title, sqlc.Episode) {
	t.Helper()
	ctx := context.Background()
	title, err := e.queries.InsertTitle(ctx, sqlc.InsertTitleParams{
		Kind: "tv", Name: name, Genres: `["Drama"]`,
		Year: sql.NullInt64{Int64: 2024, Valid: true},
	})
	if err != nil {
		t.Fatal(err)
	}
	ep, err := e.queries.InsertEpisode(ctx, sqlc.InsertEpisodeParams{
		TitleID: title.ID, SeasonNumber: sql.NullInt64{Int64: 1, Valid: true},
		Number:    sql.NullInt64{Int64: 1, Valid: true},
		Name:      sql.NullString{String: "Pilot", Valid: true},
		Filename:  sql.NullString{String: "show.s01e01.mkv", Valid: true},
		FileUrl:   sql.NullString{String: "http://ftp6.circleftp.net/FILE/show.s01e01.mkv", Valid: true},
		SizeBytes: sql.NullInt64{Int64: 100, Valid: true},
		Status:    episodeStatus,
	})
	if err != nil {
		t.Fatal(err)
	}
	return title, ep
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	// Generous deadline: succeeds as soon as cond holds, so the budget
	// only matters on loaded CI/race runs where worker goroutines can
	// lag seconds behind wall-clock expectations.
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(2 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func (e *testEnv) jobStatus(t *testing.T, jobID int64) string {
	t.Helper()
	job, err := e.queries.GetDownloadJob(context.Background(), jobID)
	if err != nil {
		t.Fatal(err)
	}
	return job.Status
}

func (e *testEnv) enqueueEpisode(t *testing.T, title sqlc.Title, ep sqlc.Episode) sqlc.DownloadJob {
	t.Helper()
	job, err := e.worker.CreateJob(context.Background(), title, ep)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.worker.Enqueue(context.Background(), []int64{job.ID}); err != nil {
		t.Fatal(err)
	}
	return job
}

func TestClassifyRetryableTable(t *testing.T) {
	t.Parallel()
	retryable := []string{
		"connection reset by peer", "Connection timed out", "network unreachable",
		"HTTP 503 Service Unavailable", "502 Bad Gateway", "server error: HTTP 500",
		"HTTP 429 Too Many Requests", "temporary failure in name resolution",
		"download polling failed: connection refused",
	}
	nonRetryable := []string{
		"HTTP 404 Not Found", "403 Forbidden", "file not found on server",
		"no space left on device", "insufficient space: needs 5 bytes, free 1 bytes",
		"permission denied", "cancelled by user", "download removed", "boom", "",
	}
	for _, text := range retryable {
		if !IsRetryableError(text, nil) {
			t.Errorf("IsRetryableError(%q) = false, want true", text)
		}
	}
	for _, text := range nonRetryable {
		if IsRetryableError(text, nil) {
			t.Errorf("IsRetryableError(%q) = true, want false", text)
		}
	}
	if IsRetryableError("HTTP 404 after connection reset", nil) {
		t.Error("non-retryable must win over retryable phrases")
	}
	code2 := int64(2)
	if !IsRetryableError("mystery", &code2) {
		t.Error("error_code 2 must be retryable")
	}
	code9 := int64(9)
	if IsRetryableError("mystery", &code9) {
		t.Error("error_code 9 must not be retryable")
	}
}

func TestWorkerEnqueueProgressCompleteStopsWhenIdle(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t, Options{})
	total := int64(100)
	env.engine.statusFunc = func(gid string, call int) (StatusResult, error) {
		if call == 1 {
			return StatusResult{Status: "active", Completed: 50, Total: &total, DownloadSpeed: 10}, nil
		}
		return StatusResult{Status: "complete", Completed: 100, Total: &total}, nil
	}
	title, ep := env.seedTitleEpisode(t, "Show", "available")
	if env.engine.starts() != 0 {
		t.Fatalf("engine started eagerly: %d starts", env.engine.starts())
	}
	if err := env.worker.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	if env.engine.starts() != 0 {
		t.Fatal("engine started at worker Start with no jobs (must be lazy)")
	}
	job := env.enqueueEpisode(t, title, ep)
	waitFor(t, "job complete", func() bool { return env.jobStatus(t, job.ID) == "complete" })
	gotEp, err := env.queries.GetEpisode(context.Background(), ep.ID)
	if err != nil {
		t.Fatal(err)
	}
	if gotEp.Status != "downloaded" {
		t.Errorf("episode status = %q, want downloaded", gotEp.Status)
	}
	jobRow, _ := env.queries.GetDownloadJob(context.Background(), job.ID)
	if jobRow.BytesDownloaded != 100 || jobRow.Attempts != 0 {
		t.Errorf("completed job = %+v", jobRow)
	}
	env.engine.mu.Lock()
	adds := append([]fakeAddCall{}, env.engine.addCalls...)
	env.engine.mu.Unlock()
	if len(adds) != 1 {
		t.Fatalf("addUri calls = %d, want 1", len(adds))
	}
	if adds[0].Extra["max-connection-per-server"] != "8" {
		t.Errorf("addUri max-connection-per-server = %q, want cfg connections (8)", adds[0].Extra["max-connection-per-server"])
	}
	if filepath.Base(adds[0].Dir) != "Season 01" || adds[0].Out != "show.s01e01.mkv" {
		t.Errorf("addUri dir/out = %q/%q", adds[0].Dir, adds[0].Out)
	}
	waitFor(t, "engine stopped when idle", func() bool { return !env.engine.Running() })
	if !env.worker.IsIdle() {
		t.Error("worker not idle after completion")
	}
	// Dest path layout: <library>/TV/<Title> (2024)/Season 01/<file>
	wantDest := filepath.Join(env.cfg.LibraryPath, "TV", "Show (2024)", "Season 01", "show.s01e01.mkv")
	if jobRow.DestPath != wantDest {
		t.Errorf("dest = %q, want %q", jobRow.DestPath, wantDest)
	}
}

func TestWorkerConcurrencyGateAndPauseResume(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t, Options{})
	// Always-active statuses: jobs stay active until paused/completed by us.
	env.engine.statusFunc = func(gid string, call int) (StatusResult, error) {
		return StatusResult{Status: "active", Completed: 1, DownloadSpeed: 1}, nil
	}
	title, ep1 := env.seedTitleEpisode(t, "Show A", "available")
	ep2, err := env.queries.InsertEpisode(context.Background(), sqlc.InsertEpisodeParams{
		TitleID: title.ID, SeasonNumber: sql.NullInt64{Int64: 1, Valid: true},
		Number:    sql.NullInt64{Int64: 2, Valid: true},
		Name:      sql.NullString{String: "Second", Valid: true},
		Filename:  sql.NullString{String: "show.s01e02.mkv", Valid: true},
		FileUrl:   sql.NullString{String: "http://ftp6.circleftp.net/FILE/show.s01e02.mkv", Valid: true},
		SizeBytes: sql.NullInt64{Int64: 100, Valid: true}, Status: "available",
	})
	if err != nil {
		t.Fatal(err)
	}
	job1 := env.enqueueEpisode(t, title, ep1)
	waitFor(t, "job1 active", func() bool { return env.jobStatus(t, job1.ID) == "active" })
	job2 := env.enqueueEpisode(t, title, ep2)
	time.Sleep(60 * time.Millisecond)
	if env.jobStatus(t, job2.ID) != "queued" {
		t.Errorf("job2 status = %q, want queued behind concurrency=1", env.jobStatus(t, job2.ID))
	}
	if env.engine.addCallCount() != 1 {
		t.Fatalf("addUri calls = %d, want 1", env.engine.addCallCount())
	}
	// Pause job1 -> slot frees (via poll exit) -> job2 starts.
	out, err := env.worker.PauseJob(context.Background(), job1.ID)
	if err != nil {
		t.Fatal(err)
	}
	if out.Status != "paused" {
		t.Errorf("paused out status = %q", out.Status)
	}
	waitFor(t, "job2 active after pause", func() bool { return env.jobStatus(t, job2.ID) == "active" })
	// Resume job1 while slot taken -> queued (scheduler decides).
	out, err = env.worker.ResumeJob(context.Background(), job1.ID)
	if err != nil {
		t.Fatal(err)
	}
	if out.Status != "queued" && out.Status != "active" {
		t.Errorf("resumed status = %q, want queued (slot taken)", out.Status)
	}
}

func TestWorkerRetryRescheduleThenManualRetryResets(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t, Options{})
	var statusMu sync.Mutex
	statusCallsTotal := 0
	env.engine.statusFunc = func(gid string, call int) (StatusResult, error) {
		statusMu.Lock()
		statusCallsTotal++
		n := statusCallsTotal
		statusMu.Unlock()
		if n <= 1 {
			msg := "connection reset by peer"
			return StatusResult{Status: "error", Error: &msg}, nil
		}
		total := int64(100)
		return StatusResult{Status: "complete", Completed: 100, Total: &total}, nil
	}
	title, ep := env.seedTitleEpisode(t, "Show", "available")
	job := env.enqueueEpisode(t, title, ep)
	waitFor(t, "job parked for retry", func() bool {
		row, err := env.queries.GetDownloadJob(context.Background(), job.ID)
		return err == nil && row.Status == "queued" && row.Attempts == 1 && row.RetryAt.Valid
	})
	row, _ := env.queries.GetDownloadJob(context.Background(), job.ID)
	if row.Error.String != "connection reset by peer" {
		t.Errorf("retry error = %q", row.Error.String)
	}
	// Not due yet: no second start within a short window.
	time.Sleep(50 * time.Millisecond)
	if env.engine.addCallCount() != 1 {
		t.Fatalf("addUri before due = %d, want 1", env.engine.addCallCount())
	}
	// Force due, then enqueue(empty) promotes.
	past := time.Now().UTC().Add(-time.Minute)
	if _, err := env.db.ExecContext(context.Background(),
		`UPDATE download_jobs SET retry_at = ? WHERE id = ?`, past, job.ID); err != nil {
		t.Fatal(err)
	}
	if err := env.worker.Enqueue(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "job completes after due retry", func() bool { return env.jobStatus(t, job.ID) == "complete" })

	// Manual retry on the completed job is invalid; on an error job resets.
	if _, err := env.worker.RetryJob(context.Background(), job.ID); err == nil {
		t.Error("retry on complete job: want InvalidJobState")
	} else {
		var invalid *InvalidJobState
		if !errors.As(err, &invalid) {
			t.Errorf("retry complete error type = %T (%v)", err, err)
		}
	}
}

func TestWorkerSpaceGuardrailPauses(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t, Options{
		DiskUsage: func(path string) (int64, int64, error) { return 10, 0, nil },
	})
	title, ep := env.seedTitleEpisode(t, "Show", "available")
	job := env.enqueueEpisode(t, title, ep)
	waitFor(t, "job paused by guardrail", func() bool { return env.jobStatus(t, job.ID) == "paused" })
	row, _ := env.queries.GetDownloadJob(context.Background(), job.ID)
	if !row.Error.Valid || !strings.Contains(row.Error.String, "insufficient space: needs 100 bytes, free 10 bytes") {
		t.Errorf("guardrail error = %q", row.Error.String)
	}
	if env.engine.starts() != 0 {
		t.Errorf("engine started despite guardrail pause: %d starts", env.engine.starts())
	}
}

func TestWorkerLimitsPersistValidateCorruptDefaults(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t, Options{})
	ctx := context.Background()
	if _, err := env.worker.UpdateLimits(ctx, LimitsPatch{MaxConcurrentDownloads: int64Ptr(9)}); err == nil {
		t.Fatal("concurrent=9: want validation error")
	} else if err.Error() != "max_concurrent_downloads must be between 1 and 4" {
		t.Errorf("validation error = %q", err.Error())
	}
	updated, err := env.worker.UpdateLimits(ctx, LimitsPatch{MaxConcurrentDownloads: int64Ptr(3), MaxOverallDownloadLimitKBPS: int64Ptr(500)})
	if err != nil {
		t.Fatal(err)
	}
	if updated.MaxConcurrentDownloads != 3 || updated.MaxOverallDownloadLimitKBPS != 500 {
		t.Errorf("updated = %+v", updated)
	}
	limitsPath := env.worker.limitsPath
	worker2 := NewWorker(env.cfg, env.queries, &fakeEngine{}, Options{LimitsPath: limitsPath})
	if got := worker2.GetLimits(); got.MaxConcurrentDownloads != 3 || got.MaxOverallDownloadLimitKBPS != 500 {
		t.Errorf("reloaded limits = %+v", got)
	}
	if err := os.WriteFile(limitsPath, []byte("{corrupt"), 0o644); err != nil {
		t.Fatal(err)
	}
	worker3 := NewWorker(env.cfg, env.queries, &fakeEngine{}, Options{LimitsPath: limitsPath})
	if got := worker3.GetLimits(); got.MaxConcurrentDownloads != int64(env.cfg.MaxConcurrentDownloads) {
		t.Errorf("corrupt limits fallback = %+v, want settings defaults", got)
	}
}

func int64Ptr(n int64) *int64 { return &n }

func TestWorkerPriorityMoveAndRejectActive(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t, Options{})
	ctx := context.Background()
	title, ep := env.seedTitleEpisode(t, "Show", "available")
	jobs := []sqlc.DownloadJob{}
	for i := 0; i < 3; i++ {
		job, err := env.worker.CreateJob(ctx, title, ep)
		if err != nil {
			t.Fatal(err)
		}
		// Distinct created_at ordering comes from insertion order + id.
		jobs = append(jobs, job)
	}
	// Move third job up: scheduler order becomes job3, job1, job2.
	if _, err := env.worker.MovePriority(ctx, jobs[2].ID, "up"); err != nil {
		t.Fatal(err)
	}
	snap, err := env.worker.Snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	positions := map[int64]int64{}
	for _, j := range snap {
		if j.QueuePosition != nil {
			positions[j.ID] = *j.QueuePosition
		}
	}
	// One-step swap: [job1, job3, job2].
	if positions[jobs[0].ID] != 1 || positions[jobs[2].ID] != 2 || positions[jobs[1].ID] != 3 {
		t.Errorf("positions after move up = %v, want job1=1 job3=2 job2=3", positions)
	}
	// Active job cannot move.
	if _, err := env.db.ExecContext(ctx, `UPDATE download_jobs SET status='active' WHERE id=?`, jobs[0].ID); err != nil {
		t.Fatal(err)
	}
	if _, err := env.worker.MovePriority(ctx, jobs[0].ID, "down"); err == nil {
		t.Error("move active job: want InvalidJobState")
	}
}

func TestWorkerMoveToPosition(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t, Options{})
	ctx := context.Background()
	title, ep := env.seedTitleEpisode(t, "Show", "available")
	jobs := []sqlc.DownloadJob{}
	for i := 0; i < 4; i++ {
		job, err := env.worker.CreateJob(ctx, title, ep)
		if err != nil {
			t.Fatal(err)
		}
		jobs = append(jobs, job)
	}
	positionsOf := func() map[int64]int64 {
		snap, err := env.worker.Snapshot(ctx)
		if err != nil {
			t.Fatal(err)
		}
		positions := map[int64]int64{}
		for _, j := range snap {
			if j.QueuePosition != nil {
				positions[j.ID] = *j.QueuePosition
			}
		}
		return positions
	}
	// Drag last job to the front in one move.
	if _, err := env.worker.MoveToPosition(ctx, jobs[3].ID, 1); err != nil {
		t.Fatal(err)
	}
	p := positionsOf()
	if p[jobs[3].ID] != 1 || p[jobs[0].ID] != 2 || p[jobs[2].ID] != 4 {
		t.Errorf("positions after move-to-front = %v, want job4=1 job1=2 job4.. job3=4", p)
	}
	// Overshooting position clamps to the end.
	if _, err := env.worker.MoveToPosition(ctx, jobs[3].ID, 99); err != nil {
		t.Fatal(err)
	}
	p = positionsOf()
	if p[jobs[3].ID] != 4 {
		t.Errorf("positions after clamp-to-end = %v, want job4=4", p)
	}
	// Same-position move is a no-op success; active jobs still reject.
	if _, err := env.worker.MoveToPosition(ctx, jobs[3].ID, 4); err != nil {
		t.Fatal(err)
	}
	if _, err := env.db.ExecContext(ctx, `UPDATE download_jobs SET status='active' WHERE id=?`, jobs[0].ID); err != nil {
		t.Fatal(err)
	}
	if _, err := env.worker.MoveToPosition(ctx, jobs[0].ID, 1); err == nil {
		t.Error("move active job to position: want InvalidJobState")
	}
}

func TestAutoNextBufferSemantics(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t, Options{})
	ctx := context.Background()
	title, ep1 := env.seedTitleEpisode(t, "Show", "downloaded")
	watched := time.Now().UTC()
	if _, err := env.db.ExecContext(ctx, `UPDATE episodes SET watched_at=? WHERE id=?`, watched, ep1.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := env.db.ExecContext(ctx, `UPDATE titles SET auto_download_next=1 WHERE id=?`, title.ID); err != nil {
		t.Fatal(err)
	}
	ep2, err := env.queries.InsertEpisode(ctx, sqlc.InsertEpisodeParams{
		TitleID: title.ID, SeasonNumber: sql.NullInt64{Int64: 1, Valid: true},
		Number:    sql.NullInt64{Int64: 2, Valid: true},
		Name:      sql.NullString{String: "Second", Valid: true},
		Filename:  sql.NullString{String: "show.s01e02.mkv", Valid: true},
		FileUrl:   sql.NullString{String: "http://ftp6.circleftp.net/FILE/show.s01e02.mkv", Valid: true},
		SizeBytes: sql.NullInt64{Int64: 100, Valid: true}, Status: "available",
	})
	if err != nil {
		t.Fatal(err)
	}
	id, err := env.worker.MaybeEnqueueNext(ctx, title.ID)
	if err != nil {
		t.Fatal(err)
	}
	if id == nil {
		t.Fatal("auto-next returned nil, want job for ep2")
	}
	job, _ := env.queries.GetDownloadJob(ctx, *id)
	if !job.EpisodeID.Valid || job.EpisodeID.Int64 != ep2.ID {
		t.Errorf("auto-next job episode = %v, want ep2 %d", job.EpisodeID, ep2.ID)
	}
	// Second trigger: candidate now in flight (queued) -> noop, no cascade.
	id2, err := env.worker.MaybeEnqueueNext(ctx, title.ID)
	if err != nil {
		t.Fatal(err)
	}
	if id2 != nil {
		t.Errorf("second auto-next = %v, want nil (buffer satisfied)", *id2)
	}
	env.worker.NotifyWatched(ctx, title.ID) // must not enqueue a third job
	jobs, _ := env.queries.ListJobsForEpisode(ctx, sql.NullInt64{Int64: ep2.ID, Valid: true})
	if len(jobs) != 1 {
		t.Errorf("ep2 jobs = %d, want 1", len(jobs))
	}
}

func TestIdleWorkerBlockedNoEngineNoBroadcasts(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t, Options{})
	ctx := context.Background()
	if err := env.worker.Start(ctx); err != nil {
		t.Fatal(err)
	}
	sub := env.worker.Subscribe()
	defer env.worker.Unsubscribe(sub)
	time.Sleep(150 * time.Millisecond)
	if env.engine.starts() != 0 {
		t.Errorf("engine factory/start invoked while idle: %d starts", env.engine.starts())
	}
	if !env.worker.IsIdle() {
		t.Error("worker not idle with no jobs")
	}
	if iters := env.worker.SchedulerIterations(); iters > 2 {
		t.Errorf("scheduler iterations = %d after 150ms idle, want <=2 (blocked, not spinning)", iters)
	}
	select {
	case snap := <-sub.Ch:
		t.Errorf("unexpected idle broadcast: %+v", snap)
	case <-time.After(80 * time.Millisecond):
	}
}

func TestSnapshotChangeOnlyBroadcast(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t, Options{})
	var mu sync.Mutex
	completed := int64(10)
	env.engine.statusFunc = func(gid string, call int) (StatusResult, error) {
		mu.Lock()
		defer mu.Unlock()
		total := int64(100)
		return StatusResult{Status: "active", Completed: completed, Total: &total, DownloadSpeed: 5}, nil
	}
	title, ep := env.seedTitleEpisode(t, "Show", "available")
	_ = env.worker.Start(context.Background())
	sub := env.worker.Subscribe()
	defer env.worker.Unsubscribe(sub)
	job := env.enqueueEpisode(t, title, ep)
	waitFor(t, "job active", func() bool { return env.jobStatus(t, job.ID) == "active" })
	// Drain broadcasts from enqueue/start.
	drain := func() {
		for {
			select {
			case <-sub.Ch:
			default:
				return
			}
		}
	}
	waitFor(t, "first progress applied", func() bool {
		row, err := env.queries.GetDownloadJob(context.Background(), job.ID)
		return err == nil && row.BytesDownloaded == 10
	})
	waitFor(t, "at least one broadcast", func() bool { return len(sub.Ch) > 0 })
	time.Sleep(30 * time.Millisecond)
	drain()
	// Constant status polls must not rebroadcast.
	time.Sleep(120 * time.Millisecond)
	if len(sub.Ch) != 0 {
		t.Errorf("change-only violated: %d extra broadcasts for unchanged status", len(sub.Ch))
	}
	mu.Lock()
	completed = 55
	mu.Unlock()
	waitFor(t, "broadcast after progress change", func() bool { return len(sub.Ch) > 0 })
}

// ---- aria2 client ---------------------------------------------------------

type fakeProc struct {
	terminated bool
	killed     bool
}

func (p *fakeProc) Terminate() error { p.terminated = true; return nil }
func (p *fakeProc) Wait() error      { return nil }
func (p *fakeProc) Kill() error      { p.killed = true; return nil }

type rpcRoundTripper struct {
	mu       sync.Mutex
	requests []map[string]any
	status   map[string]any
}

func (rt *rpcRoundTripper) RoundTrip(r *http.Request) (*http.Response, error) {
	body, _ := io.ReadAll(r.Body)
	var req map[string]any
	_ = json.Unmarshal(body, &req)
	rt.mu.Lock()
	rt.requests = append(rt.requests, req)
	rt.mu.Unlock()
	method, _ := req["method"].(string)
	var result any
	switch method {
	case "aria2.getVersion":
		result = map[string]any{"version": "1.37.0"}
	case "aria2.addUri":
		result = "gid-abc"
	case "aria2.tellStatus":
		result = rt.status
	case "aria2.shutdown":
		result = "OK"
	default:
		result = "OK"
	}
	payload, _ := json.Marshal(map[string]any{"id": req["id"], "jsonrpc": "2.0", "result": result})
	return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(string(payload)))}, nil
}

func TestAria2ClientLifecycleAndRPC(t *testing.T) {
	t.Parallel()
	proc := &fakeProc{}
	var argv []string
	rt := &rpcRoundTripper{status: map[string]any{
		"status": "active", "totalLength": "0", "completedLength": "42",
		"downloadSpeed": "7", "errorCode": "2",
	}}
	client := &Client{
		ProcessFactory: func(a []string) (Process, error) {
			argv = append([]string{}, a...)
			return proc, nil
		},
		Transport:      rt,
		StartupTimeout: time.Second,
	}
	ctx := context.Background()
	if err := client.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if !client.Running() {
		t.Fatal("client not running after Start")
	}
	joined := strings.Join(argv, " ")
	for _, want := range []string{"--conf-path=", "-x8", "-s8"} {
		if !strings.Contains(joined, want) {
			t.Errorf("argv %q missing %q", joined, want)
		}
	}
	if strings.Contains(joined, "rpc-secret") {
		t.Errorf("argv must not carry a secret (/proc cmdline leak): %q", joined)
	}
	// RPC settings (incl. the generated secret) live in the 0600
	// conf file, never in argv.
	confData, err := os.ReadFile(filepath.Join(client.confDir, "aria2.conf"))
	if err != nil {
		t.Fatalf("read aria2 conf: %v", err)
	}
	confText := string(confData)
	for _, want := range []string{"enable-rpc=true", "rpc-listen-all=false", "rpc-secret=", "max-connection-per-server=8", "continue=true"} {
		if !strings.Contains(confText, want) {
			t.Errorf("aria2 conf missing %q: %q", want, confText)
		}
	}
	if !strings.Contains(confText, fmt.Sprintf("rpc-listen-port=%d", client.port)) {
		t.Errorf("aria2 conf missing ephemeral port: %q", confText)
	}
	if runtime.GOOS != "windows" {
		if info, err := os.Stat(filepath.Join(client.confDir, "aria2.conf")); err != nil || info.Mode().Perm() != 0o600 {
			t.Errorf("aria2 conf perm = %v, %v; want 0600", info.Mode().Perm(), err)
		}
	}
	gid, err := client.AddURI(ctx, "http://x/f.mkv", "/tmp/dir", "f.mkv", map[string]string{"max-connection-per-server": "8"})
	if err != nil {
		t.Fatal(err)
	}
	if gid != "gid-abc" {
		t.Errorf("gid = %q", gid)
	}
	rt.mu.Lock()
	var addParams []any
	for _, r := range rt.requests {
		if r["method"] == "aria2.addUri" {
			addParams, _ = r["params"].([]any)
		}
	}
	rt.mu.Unlock()
	if len(addParams) != 3 {
		t.Fatalf("addUri params = %v, want [token, uris, options]", addParams)
	}
	tokenParam, _ := addParams[0].(string)
	if !strings.HasPrefix(tokenParam, "token:") || len(tokenParam) < 40 {
		t.Errorf("addUri token param = %q, want token:<secret>", tokenParam)
	}
	opts, _ := addParams[2].(map[string]any)
	if opts["dir"] != "/tmp/dir" || opts["out"] != "f.mkv" {
		t.Errorf("addUri options = %v", opts)
	}
	st, err := client.Status(ctx, gid)
	if err != nil {
		t.Fatal(err)
	}
	if st.Total != nil || st.Completed != 42 || st.DownloadSpeed != 7 {
		t.Errorf("status normalization = %+v, want total nil (0=unknown)", st)
	}
	if st.ErrorCode == nil || *st.ErrorCode != 2 {
		t.Errorf("error_code = %v, want 2", st.ErrorCode)
	}
	if err := client.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	if client.Running() || !proc.terminated {
		t.Errorf("after Stop running=%v terminated=%v", client.Running(), proc.terminated)
	}
}

func TestAria2ClientMissingBinary(t *testing.T) {
	t.Parallel()
	client := &Client{Aria2cPath: "/nonexistent/aria2c-xyz"}
	err := client.Start(context.Background())
	var unavail *Aria2Unavailable
	if !errors.As(err, &unavail) {
		t.Fatalf("err = %v (%T), want Aria2Unavailable", err, err)
	}
	if !strings.Contains(err.Error(), "aria2c is not installed at") {
		t.Errorf("err = %q", err.Error())
	}
	bare := &Client{Aria2cPath: "definitely-not-a-real-binary-xyz"}
	err = bare.Start(context.Background())
	if !errors.As(err, &unavail) {
		t.Fatalf("bare err = %v, want Aria2Unavailable", err)
	}
	if !strings.Contains(err.Error(), "not on PATH") {
		t.Errorf("bare err = %q", err.Error())
	}
}

func TestAria2ClientRPCError(t *testing.T) {
	t.Parallel()
	rt := roundTripFunc2(func(r *http.Request) (*http.Response, error) {
		body, _ := io.ReadAll(r.Body)
		var req map[string]any
		_ = json.Unmarshal(body, &req)
		payload := `{"id":1,"jsonrpc":"2.0","error":{"code":1,"message":"Unauthorized"}}`
		if req["method"] == "aria2.getVersion" {
			payload = `{"id":1,"jsonrpc":"2.0","result":{"version":"1.37.0"}}`
		}
		return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(payload))}, nil
	})
	client := &Client{
		ProcessFactory: func(a []string) (Process, error) { return &fakeProc{}, nil },
		Transport:      rt,
		StartupTimeout: time.Second,
	}
	ctx := context.Background()
	if err := client.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = client.Stop(ctx) }()
	err := client.Pause(ctx, "gid-unknown")
	var ariaErr *Aria2Error
	if !errors.As(err, &ariaErr) || !strings.Contains(err.Error(), "Unauthorized") {
		t.Errorf("pause err = %v, want Aria2Error Unauthorized", err)
	}
}

type roundTripFunc2 func(*http.Request) (*http.Response, error)

func (f roundTripFunc2) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// ---- gate-fix regression batch (G3-01..G3-05) -----------------------------

func (e *testEnv) seedEpisodeN(t *testing.T, title sqlc.Title, number int64, status string) sqlc.Episode {
	t.Helper()
	ep, err := e.queries.InsertEpisode(context.Background(), sqlc.InsertEpisodeParams{
		TitleID: title.ID, SeasonNumber: sql.NullInt64{Int64: 1, Valid: true},
		Number:    sql.NullInt64{Int64: number, Valid: true},
		Name:      sql.NullString{String: fmt.Sprintf("Ep%d", number), Valid: true},
		Filename:  sql.NullString{String: fmt.Sprintf("show.s01e%02d.mkv", number), Valid: true},
		FileUrl:   sql.NullString{String: fmt.Sprintf("http://ftp6.circleftp.net/FILE/show.s01e%02d.mkv", number), Valid: true},
		SizeBytes: sql.NullInt64{Int64: 100, Valid: true}, Status: status,
	})
	if err != nil {
		t.Fatal(err)
	}
	return ep
}

func TestWorkerPauseResumeSlowStatusReusesPoller(t *testing.T) {
	// G3-01: pause must not cancel/delete the poll registration; resume
	// reuses the same poller and no second addUri happens.
	t.Parallel()
	env := newTestEnv(t, Options{})
	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	var once sync.Once
	env.engine.statusFunc = func(gid string, call int) (StatusResult, error) {
		if call == 1 {
			once.Do(func() { entered <- struct{}{} })
			<-release
			return StatusResult{Status: "active", Completed: 10, DownloadSpeed: 1}, nil
		}
		total := int64(100)
		return StatusResult{Status: "complete", Completed: 100, Total: &total}, nil
	}
	title, ep := env.seedTitleEpisode(t, "Show", "available")
	job := env.enqueueEpisode(t, title, ep)
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("poll never entered slow Status")
	}
	env.worker.mu.Lock()
	beforeEntry := env.worker.pollCancels[job.ID]
	env.worker.mu.Unlock()
	if beforeEntry == nil {
		t.Fatal("no poll registration while poll blocked in Status")
	}
	if _, err := env.worker.PauseJob(context.Background(), job.ID); err != nil {
		t.Fatal(err)
	}
	env.worker.mu.Lock()
	afterPauseEntry := env.worker.pollCancels[job.ID]
	env.worker.mu.Unlock()
	if afterPauseEntry != beforeEntry {
		t.Fatal("pause cancelled/deleted the poll registration (Python parity: poller survives pause)")
	}
	if _, err := env.worker.ResumeJob(context.Background(), job.ID); err != nil {
		t.Fatal(err)
	}
	env.worker.mu.Lock()
	afterResumeEntry := env.worker.pollCancels[job.ID]
	env.worker.mu.Unlock()
	if afterResumeEntry != beforeEntry {
		t.Fatal("resume did not reuse the existing poller registration")
	}
	close(release)
	waitFor(t, "job completes via reused poller", func() bool { return env.jobStatus(t, job.ID) == "complete" })
	if n := env.engine.addCallCount(); n != 1 {
		t.Errorf("addUri calls = %d, want 1 (no second start)", n)
	}
}

func TestWorkerTxRollbackOnCompleteFaultAndRecovery(t *testing.T) {
	// G3-02/G3-03: a fault in the completion write rolls back the whole
	// transaction (episode stays downloading, job stays active) and the
	// poller keeps polling so it completes once the fault clears.
	t.Parallel()
	env := newTestEnv(t, Options{PollInterval: 30 * time.Millisecond})
	ctx := context.Background()
	total := int64(100)
	env.engine.statusFunc = func(gid string, call int) (StatusResult, error) {
		return StatusResult{Status: "complete", Completed: 100, Total: &total}, nil
	}
	title, ep := env.seedTitleEpisode(t, "Show", "available")
	job := env.enqueueEpisode(t, title, ep)
	waitFor(t, "job active", func() bool { return env.jobStatus(t, job.ID) == "active" })
	if _, err := env.db.ExecContext(ctx, `CREATE TRIGGER fail_complete BEFORE UPDATE OF status ON download_jobs WHEN NEW.status='complete' BEGIN SELECT RAISE(ABORT, 'injected complete fault'); END`); err != nil {
		t.Fatal(err)
	}
	time.Sleep(80 * time.Millisecond)
	row, _ := env.queries.GetDownloadJob(ctx, job.ID)
	if row.Status != "active" {
		t.Errorf("job status after fault = %q, want active (tx rolled back)", row.Status)
	}
	gotEp, _ := env.queries.GetEpisode(ctx, ep.ID)
	if gotEp.Status == "downloaded" {
		t.Error("episode marked downloaded despite rolled-back completion tx")
	}
	if _, err := env.db.ExecContext(ctx, `DROP TRIGGER fail_complete`); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "job completes after fault clears", func() bool { return env.jobStatus(t, job.ID) == "complete" })
	gotEp, _ = env.queries.GetEpisode(ctx, ep.ID)
	if gotEp.Status != "downloaded" {
		t.Errorf("episode status after recovery = %q, want downloaded", gotEp.Status)
	}
}

func TestWorkerTxRollbackOnCreateFault(t *testing.T) {
	// G3-02: job insert + episode transition are one transaction.
	t.Parallel()
	env := newTestEnv(t, Options{})
	ctx := context.Background()
	title, ep := env.seedTitleEpisode(t, "Show", "available")
	if _, err := env.db.ExecContext(ctx, `CREATE TRIGGER fail_episode_queue BEFORE UPDATE OF status ON episodes WHEN NEW.status='queued' BEGIN SELECT RAISE(ABORT, 'injected episode fault'); END`); err != nil {
		t.Fatal(err)
	}
	defer func() { _, _ = env.db.ExecContext(ctx, `DROP TRIGGER IF EXISTS fail_episode_queue`) }()
	_, err := env.worker.CreateJob(ctx, title, ep)
	if err == nil {
		t.Fatal("CreateJob with injected fault: want error, got nil")
	}
	jobs, _ := env.queries.ListJobsForEpisode(ctx, sql.NullInt64{Int64: ep.ID, Valid: true})
	if len(jobs) != 0 {
		t.Errorf("rolled-back create left %d job rows, want 0", len(jobs))
	}
}

func TestWorkerBatteryParkAndResumeOnNextEvent(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	capacity := 20
	discharging := true
	env := newTestEnv(t, Options{
		BatteryReader: func() (*int, bool) {
			mu.Lock()
			defer mu.Unlock()
			c := capacity
			return &c, discharging
		},
	})
	env.engine.statusFunc = func(gid string, call int) (StatusResult, error) {
		return StatusResult{Status: "active", Completed: 1, DownloadSpeed: 1}, nil
	}
	title, ep := env.seedTitleEpisode(t, "Show", "available")
	job := env.enqueueEpisode(t, title, ep)
	itersBefore := env.worker.SchedulerIterations()
	time.Sleep(80 * time.Millisecond)
	if env.jobStatus(t, job.ID) != "queued" {
		t.Errorf("battery-low job status = %q, want queued (parked)", env.jobStatus(t, job.ID))
	}
	if env.engine.starts() != 0 || env.engine.addCallCount() != 0 {
		t.Errorf("engine started while battery-parked: starts=%d adds=%d", env.engine.starts(), env.engine.addCallCount())
	}
	if delta := env.worker.SchedulerIterations() - itersBefore; delta > 2 {
		t.Errorf("scheduler iterations delta while parked = %d, want <=2 (blocked)", delta)
	}
	mu.Lock()
	capacity = 90
	discharging = false
	mu.Unlock()
	if err := env.worker.Enqueue(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "job active after AC resumes", func() bool { return env.jobStatus(t, job.ID) == "active" })
}

func TestWorkerSlowSubscriberDropped(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t, Options{})
	ctx := context.Background()
	slow := env.worker.Subscribe()
	healthy := env.worker.Subscribe()
	defer env.worker.Unsubscribe(healthy)
	for i := 0; i < SubscriberQueueMaxSize+5; i++ {
		env.worker.Broadcast(ctx)
		select {
		case <-healthy.Ch:
		default:
		}
	}
	select {
	case <-slow.Dropped:
	default:
		t.Fatal("slow subscriber not dropped at queue bound")
	}
	// Healthy subscriber still receives after the drop.
	env.worker.Broadcast(ctx)
	select {
	case <-healthy.Ch:
	case <-time.After(2 * time.Second):
		t.Fatal("healthy subscriber stopped receiving after slow drop")
	}
}

func TestWorkerReconcileOnStartDemotesActiveKeepsBytes(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t, Options{})
	ctx := context.Background()
	title, ep := env.seedTitleEpisode(t, "Show", "available")
	job, err := env.worker.CreateJob(ctx, title, ep)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := env.db.ExecContext(ctx,
		`UPDATE download_jobs SET status='active', aria2_gid='stale-gid', bytes_downloaded=50, download_speed_bps=999 WHERE id=?`, job.ID); err != nil {
		t.Fatal(err)
	}
	engine2 := &fakeEngine{}
	engine2.statusFunc = func(gid string, call int) (StatusResult, error) {
		return StatusResult{Status: "active", Completed: 50, DownloadSpeed: 3}, nil
	}
	worker2 := NewWorker(env.cfg, env.queries, engine2, Options{DB: env.db, PollInterval: 2 * time.Millisecond})
	t.Cleanup(func() { _ = worker2.Stop(context.Background()) })
	if err := worker2.Start(ctx); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "reconciled job active with fresh gid", func() bool {
		row, err := env.queries.GetDownloadJob(ctx, job.ID)
		return err == nil && row.Status == "active" && row.Aria2Gid.Valid && row.Aria2Gid.String != "stale-gid"
	})
	row, _ := env.queries.GetDownloadJob(ctx, job.ID)
	if row.BytesDownloaded != 50 {
		t.Errorf("bytes after reconcile+restart poll = %d, want kept 50", row.BytesDownloaded)
	}
}

func TestWorkerFatalErrorTerminalEpisodeAvailable(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t, Options{})
	msg := "file not found on server"
	env.engine.statusFunc = func(gid string, call int) (StatusResult, error) {
		return StatusResult{Status: "error", Error: &msg}, nil
	}
	title, ep := env.seedTitleEpisode(t, "Show", "available")
	job := env.enqueueEpisode(t, title, ep)
	waitFor(t, "job terminal error", func() bool { return env.jobStatus(t, job.ID) == "error" })
	row, _ := env.queries.GetDownloadJob(context.Background(), job.ID)
	if row.Attempts != 0 {
		t.Errorf("fatal attempts = %d, want 0 (non-retryable)", row.Attempts)
	}
	gotEp, _ := env.queries.GetEpisode(context.Background(), ep.ID)
	if gotEp.Status != "available" {
		t.Errorf("episode after fatal = %q, want available", gotEp.Status)
	}
}

func TestWorkerRetryExhaustedTerminal(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t, Options{})
	ctx := context.Background()
	var mu sync.Mutex
	env.engine.statusFunc = func(gid string, call int) (StatusResult, error) {
		mu.Lock()
		defer mu.Unlock()
		msg := "connection reset by peer"
		return StatusResult{Status: "error", Error: &msg}, nil
	}
	title, ep := env.seedTitleEpisode(t, "Show", "available")
	job := env.enqueueEpisode(t, title, ep)
	for wantAttempts := int64(1); wantAttempts <= 3; wantAttempts++ {
		attempts := wantAttempts
		waitFor(t, fmt.Sprintf("attempts=%d queued", attempts), func() bool {
			row, err := env.queries.GetDownloadJob(ctx, job.ID)
			return err == nil && row.Attempts == attempts && row.Status == "queued" && row.RetryAt.Valid
		})
		past := time.Now().UTC().Add(-time.Minute)
		if _, err := env.db.ExecContext(ctx, `UPDATE download_jobs SET retry_at=? WHERE id=?`, past, job.ID); err != nil {
			t.Fatal(err)
		}
		if err := env.worker.Enqueue(ctx, nil); err != nil {
			t.Fatal(err)
		}
	}
	waitFor(t, "job terminal after exhausted retries", func() bool { return env.jobStatus(t, job.ID) == "error" })
	row, _ := env.queries.GetDownloadJob(ctx, job.ID)
	if row.Attempts != 3 || row.RetryAt.Valid {
		t.Errorf("exhausted row attempts=%d retry_at valid=%v, want 3/false", row.Attempts, row.RetryAt.Valid)
	}
}

func TestWorkerPauseAllResumeAllCycle(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t, Options{})
	ctx := context.Background()
	if _, err := env.worker.UpdateLimits(ctx, LimitsPatch{MaxConcurrentDownloads: int64Ptr(2)}); err != nil {
		t.Fatal(err)
	}
	env.engine.statusFunc = func(gid string, call int) (StatusResult, error) {
		return StatusResult{Status: "active", Completed: 1, DownloadSpeed: 1}, nil
	}
	title, ep1 := env.seedTitleEpisode(t, "Show", "available")
	ep2 := env.seedEpisodeN(t, title, 2, "available")
	ep3 := env.seedEpisodeN(t, title, 3, "available")
	job1 := env.enqueueEpisode(t, title, ep1)
	job2 := env.enqueueEpisode(t, title, ep2)
	job3 := env.enqueueEpisode(t, title, ep3)
	waitFor(t, "two active one queued", func() bool {
		return env.jobStatus(t, job1.ID) == "active" && env.jobStatus(t, job2.ID) == "active" && env.jobStatus(t, job3.ID) == "queued"
	})
	result, err := env.worker.PauseAll(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !result.QueuePaused || result.Paused != 2 {
		t.Errorf("pause-all = %+v, want {true 2}", result)
	}
	if !env.worker.GetLimits().QueuePaused {
		t.Error("queue_paused not persisted in limits")
	}
	time.Sleep(60 * time.Millisecond)
	if got := env.jobStatus(t, job3.ID); got != "queued" {
		t.Errorf("job3 during pause-all = %q, want queued (starts blocked)", got)
	}
	resumed, err := env.worker.ResumeAll(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if resumed.QueuePaused || resumed.Resumed != 2 {
		t.Errorf("resume-all = %+v, want {false 2}", resumed)
	}
	waitFor(t, "paused jobs active again", func() bool {
		return env.jobStatus(t, job1.ID) == "active" && env.jobStatus(t, job2.ID) == "active"
	})
	if got := env.jobStatus(t, job3.ID); got != "queued" {
		t.Errorf("job3 after resume-all = %q, want queued (concurrency still 2)", got)
	}
}

func TestWorkerCompletionHookAutoNextNoCascade(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t, Options{})
	ctx := context.Background()
	title, ep1 := env.seedTitleEpisode(t, "Show", "available")
	ep2 := env.seedEpisodeN(t, title, 2, "available")
	ep3 := env.seedEpisodeN(t, title, 3, "available")
	if _, err := env.db.ExecContext(ctx, `UPDATE titles SET auto_download_next=1 WHERE id=?`, title.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := env.db.ExecContext(ctx, `UPDATE episodes SET watched_at=? WHERE id=?`, time.Now().UTC(), ep1.ID); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	completeGIDs := map[string]bool{}
	env.engine.statusFunc = func(gid string, call int) (StatusResult, error) {
		mu.Lock()
		done := completeGIDs[gid]
		mu.Unlock()
		total := int64(100)
		if done {
			return StatusResult{Status: "complete", Completed: 100, Total: &total}, nil
		}
		return StatusResult{Status: "active", Completed: 1, DownloadSpeed: 1}, nil
	}
	job1 := env.enqueueEpisode(t, title, ep1)
	waitFor(t, "ep1 job active", func() bool { return env.jobStatus(t, job1.ID) == "active" })
	row1, _ := env.queries.GetDownloadJob(ctx, job1.ID)
	mu.Lock()
	completeGIDs[row1.Aria2Gid.String] = true
	mu.Unlock()
	waitFor(t, "ep2 auto-next job created", func() bool {
		jobs, err := env.queries.ListJobsForEpisode(ctx, sql.NullInt64{Int64: ep2.ID, Valid: true})
		return err == nil && len(jobs) == 1
	})
	waitFor(t, "ep2 job active", func() bool {
		jobs, _ := env.queries.ListJobsForEpisode(ctx, sql.NullInt64{Int64: ep2.ID, Valid: true})
		return len(jobs) == 1 && jobs[0].Status == "active"
	})
	jobs2, _ := env.queries.ListJobsForEpisode(ctx, sql.NullInt64{Int64: ep2.ID, Valid: true})
	mu.Lock()
	completeGIDs[jobs2[0].Aria2Gid.String] = true
	mu.Unlock()
	waitFor(t, "ep2 job complete", func() bool { return env.jobStatus(t, jobs2[0].ID) == "complete" })
	time.Sleep(80 * time.Millisecond)
	jobs3, _ := env.queries.ListJobsForEpisode(ctx, sql.NullInt64{Int64: ep3.ID, Valid: true})
	if len(jobs3) != 0 {
		t.Errorf("ep3 jobs = %d, want 0 (buffer-1 barrier: completed ep2 satisfies buffer)", len(jobs3))
	}
}

func TestWorkerOrphanedActiveResumeRequeues(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t, Options{})
	ctx := context.Background()
	env.engine.statusFunc = func(gid string, call int) (StatusResult, error) {
		return StatusResult{Status: "active", Completed: 1, DownloadSpeed: 1}, nil
	}
	if err := env.worker.Start(ctx); err != nil {
		t.Fatal(err)
	}
	title, ep := env.seedTitleEpisode(t, "Show", "available")
	job, err := env.worker.CreateJob(ctx, title, ep)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := env.db.ExecContext(ctx,
		`UPDATE download_jobs SET status='active', aria2_gid='stale-gid' WHERE id=?`, job.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := env.worker.ResumeJob(ctx, job.ID); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "orphan resumed with fresh gid", func() bool {
		row, err := env.queries.GetDownloadJob(ctx, job.ID)
		return err == nil && row.Status == "active" && row.Aria2Gid.Valid && row.Aria2Gid.String != "stale-gid"
	})
}

func TestWorkerRetryExactBackoffAndPromotionWithoutEnqueue(t *testing.T) {
	// Fake clock: retry_at is exactly now+30s; advancing the clock and
	// waking the scheduler (timer-expiry simulation, no enqueue) starts it.
	t.Parallel()
	clockMu := sync.Mutex{}
	now := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)
	env := newTestEnv(t, Options{
		Now: func() time.Time {
			clockMu.Lock()
			defer clockMu.Unlock()
			return now
		},
	})
	ctx := context.Background()
	var mu sync.Mutex
	calls := 0
	env.engine.statusFunc = func(gid string, call int) (StatusResult, error) {
		mu.Lock()
		calls++
		n := calls
		mu.Unlock()
		if n == 1 {
			msg := "HTTP 503 Service Unavailable"
			return StatusResult{Status: "error", Error: &msg}, nil
		}
		total := int64(100)
		return StatusResult{Status: "complete", Completed: 100, Total: &total}, nil
	}
	title, ep := env.seedTitleEpisode(t, "Show", "available")
	job := env.enqueueEpisode(t, title, ep)
	waitFor(t, "retry parked attempts=1", func() bool {
		row, err := env.queries.GetDownloadJob(ctx, job.ID)
		return err == nil && row.Status == "queued" && row.Attempts == 1 && row.RetryAt.Valid
	})
	row, _ := env.queries.GetDownloadJob(ctx, job.ID)
	clockMu.Lock()
	want := now.Add(30 * time.Second)
	clockMu.Unlock()
	gotRetry := row.RetryAt.Time
	if gotRetry.Sub(want) > time.Second || want.Sub(gotRetry) > time.Second {
		t.Errorf("retry_at = %v, want +30s from fake now (%v)", gotRetry, want)
	}
	if row.Aria2Gid.Valid {
		t.Errorf("retry gid = %v, want cleared", row.Aria2Gid)
	}
	clockMu.Lock()
	now = now.Add(31 * time.Second)
	clockMu.Unlock()
	env.worker.wakeUp() // timer-expiry simulation; deliberately no Enqueue
	waitFor(t, "retry completes after due wake", func() bool { return env.jobStatus(t, job.ID) == "complete" })
	if n := env.engine.addCallCount(); n != 2 {
		t.Errorf("addUri calls = %d, want 2", n)
	}
	row, _ = env.queries.GetDownloadJob(ctx, job.ID)
	if row.Attempts != 0 || row.RetryAt.Valid {
		t.Errorf("completed row attempts=%d retry_at=%v, want 0/false", row.Attempts, row.RetryAt.Valid)
	}
}

func TestWorkerRetryTimerPromotionWithoutEnqueue(t *testing.T) {
	// Real clock, short first backoff: promotion happens via the
	// scheduler timer alone (no enqueue, no manual wake), bounded iterations.
	t.Parallel()
	env := newTestEnv(t, Options{RetryBackoff: []time.Duration{150 * time.Millisecond, 120 * time.Second, 600 * time.Second}})
	ctx := context.Background()
	var mu sync.Mutex
	calls := 0
	env.engine.statusFunc = func(gid string, call int) (StatusResult, error) {
		mu.Lock()
		calls++
		n := calls
		mu.Unlock()
		if n == 1 {
			msg := "connection reset by peer"
			return StatusResult{Status: "error", Error: &msg}, nil
		}
		total := int64(100)
		return StatusResult{Status: "complete", Completed: 100, Total: &total}, nil
	}
	title, ep := env.seedTitleEpisode(t, "Show", "available")
	job := env.enqueueEpisode(t, title, ep)
	waitFor(t, "retry parked", func() bool {
		row, err := env.queries.GetDownloadJob(ctx, job.ID)
		return err == nil && row.Attempts == 1 && row.Status == "queued"
	})
	before := env.worker.SchedulerIterations()
	time.Sleep(60 * time.Millisecond)
	if delta := env.worker.SchedulerIterations() - before; delta > 2 {
		t.Errorf("scheduler spun while retry future-dated: delta=%d", delta)
	}
	waitFor(t, "retry completes via timer promotion", func() bool { return env.jobStatus(t, job.ID) == "complete" })
	if delta := env.worker.SchedulerIterations() - before; delta > 20 {
		t.Errorf("scheduler iterations unbounded across promotion: delta=%d", delta)
	}
}

func TestWorkerDueRetryNoSpinWhileQueuePaused(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t, Options{})
	ctx := context.Background()
	env.engine.statusFunc = func(gid string, call int) (StatusResult, error) {
		msg := "connection reset by peer"
		return StatusResult{Status: "error", Error: &msg}, nil
	}
	title, ep := env.seedTitleEpisode(t, "Show", "available")
	job := env.enqueueEpisode(t, title, ep)
	waitFor(t, "retry parked", func() bool {
		row, err := env.queries.GetDownloadJob(ctx, job.ID)
		return err == nil && row.Attempts == 1 && row.RetryAt.Valid
	})
	if _, err := env.worker.PauseAll(ctx); err != nil {
		t.Fatal(err)
	}
	past := time.Now().UTC().Add(-time.Minute)
	if _, err := env.db.ExecContext(ctx, `UPDATE download_jobs SET retry_at=? WHERE id=?`, past, job.ID); err != nil {
		t.Fatal(err)
	}
	env.worker.wakeUp()
	before := env.worker.SchedulerIterations()
	time.Sleep(100 * time.Millisecond)
	if delta := env.worker.SchedulerIterations() - before; delta > 2 {
		t.Errorf("scheduler spun with due retry under queue_paused: delta=%d", delta)
	}
	if got := env.jobStatus(t, job.ID); got != "queued" {
		t.Errorf("due retry under pause-all status = %q, want queued (not started)", got)
	}
	if n := env.engine.addCallCount(); n != 1 {
		t.Errorf("addUri during pause = %d, want 1", n)
	}
}

func TestWorkerInvalidTransitions(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t, Options{})
	ctx := context.Background()
	title, ep := env.seedTitleEpisode(t, "Show", "available")
	mkJob := func(status string) int64 {
		job, err := env.worker.CreateJob(ctx, title, ep)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := env.db.ExecContext(ctx, `UPDATE download_jobs SET status=? WHERE id=?`, status, job.ID); err != nil {
			t.Fatal(err)
		}
		return job.ID
	}
	completeID := mkJob("complete")
	errorID := mkJob("error")
	queuedID := mkJob("queued")
	activeID := mkJob("active")

	invalid := []struct {
		name string
		call func() error
	}{
		{"resume complete", func() error { _, e := env.worker.ResumeJob(ctx, completeID); return e }},
		{"resume error", func() error { _, e := env.worker.ResumeJob(ctx, errorID); return e }},
		{"cancel complete", func() error { _, e := env.worker.CancelJob(ctx, completeID); return e }},
		{"pause complete", func() error { _, e := env.worker.PauseJob(ctx, completeID); return e }},
		{"retry queued", func() error { _, e := env.worker.RetryJob(ctx, queuedID); return e }},
		{"retry active", func() error { _, e := env.worker.RetryJob(ctx, activeID); return e }},
		{"priority complete", func() error { _, e := env.worker.MovePriority(ctx, completeID, "up"); return e }},
		{"priority error", func() error { _, e := env.worker.MovePriority(ctx, errorID, "up"); return e }},
	}
	for _, tt := range invalid {
		err := tt.call()
		var inv *InvalidJobState
		if !errors.As(err, &inv) {
			t.Errorf("%s: err = %v (%T), want InvalidJobState", tt.name, err, err)
		}
	}
	var notFound *JobNotFound
	if _, err := env.worker.PauseJob(ctx, 99999); !errors.As(err, &notFound) {
		t.Errorf("pause unknown: err = %v, want JobNotFound", err)
	}
}

type statusCoderError struct{ code int }

func (e *statusCoderError) Error() string   { return fmt.Sprintf("http %d", e.code) }
func (e *statusCoderError) StatusCode() int { return e.code }

type timeoutNetError struct{}

func (e *timeoutNetError) Error() string   { return "i/o timeout" }
func (e *timeoutNetError) Timeout() bool   { return true }
func (e *timeoutNetError) Temporary() bool { return true }

func net_DNSErrorForTest() *net.DNSError {
	return &net.DNSError{Err: "no such host", Name: "example.invalid", IsNotFound: true}
}

func TestClassifyFailureExceptionLayer(t *testing.T) {
	t.Parallel()
	code2 := int64(2)
	cases := []struct {
		name string
		msg  string
		code *int64
		err  error
		want bool
	}{
		{name: "http 503 coder", msg: "boom", err: &statusCoderError{code: 503}, want: true},
		{name: "http 429 coder", msg: "boom", err: &statusCoderError{code: 429}, want: true},
		{name: "http 404 coder beats retryable text", msg: "connection reset", err: &statusCoderError{code: 404}, want: false},
		{name: "dns failure", msg: "dial failed", err: fmt.Errorf("dial: %w", net_DNSErrorForTest()), want: true},
		{name: "net timeout", msg: "dial failed", err: fmt.Errorf("dial: %w", &timeoutNetError{}), want: true},
		{name: "deadline exceeded", msg: "dial failed", err: fmt.Errorf("post: %w", context.DeadlineExceeded), want: true},
		{name: "aria2 engine error", msg: "boom", err: &Aria2Error{msg: "rpc down"}, want: true},
		{name: "unavailable permanent", msg: "boom", err: &Aria2Unavailable{msg: "not installed"}, want: false},
		{name: "wrapped unavailable", msg: "boom", err: fmt.Errorf("start: %w", &Aria2Unavailable{msg: "not installed"}), want: false},
		{name: "plain text timeout", msg: "read timed out", err: fmt.Errorf("boom"), want: true},
		{name: "aria2 code 2 with error", msg: "boom", code: &code2, err: fmt.Errorf("boom"), want: true},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := classifyFailure(tt.msg, tt.code, tt.err); got != tt.want {
				t.Errorf("classifyFailure(%q, err=%v) = %v, want %v", tt.msg, tt.err, got, tt.want)
			}
		})
	}
}

func TestWorkerStartFailureRetryableVsPermanent(t *testing.T) {
	t.Parallel()
	// Transient engine-start failure (timeout) reschedules as retry.
	env := newTestEnv(t, Options{})
	env.engine.setStartErr(fmt.Errorf("post version: %w", context.DeadlineExceeded))
	title, ep := env.seedTitleEpisode(t, "Show", "available")
	job := env.enqueueEpisode(t, title, ep)
	waitFor(t, "start failure rescheduled queued attempts=1", func() bool {
		row, err := env.queries.GetDownloadJob(context.Background(), job.ID)
		return err == nil && row.Status == "queued" && row.Attempts == 1 && row.RetryAt.Valid
	})
	// Permanent failure (missing binary class) is terminal.
	env2 := newTestEnv(t, Options{})
	env2.engine.setStartErr(&Aria2Unavailable{msg: "aria2c is not installed; install aria2 to enable downloads"})
	title2, ep2 := env2.seedTitleEpisode(t, "Show", "available")
	job2 := env2.enqueueEpisode(t, title2, ep2)
	waitFor(t, "permanent start failure terminal", func() bool { return env2.jobStatus(t, job2.ID) == "error" })
	row2, _ := env2.queries.GetDownloadJob(context.Background(), job2.ID)
	if row2.Attempts != 0 {
		t.Errorf("permanent failure attempts = %d, want 0", row2.Attempts)
	}
}

func TestWorkerResumeLiveGidNoSecondStart(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t, Options{})
	ctx := context.Background()
	if _, err := env.worker.UpdateLimits(ctx, LimitsPatch{MaxConcurrentDownloads: int64Ptr(2)}); err != nil {
		t.Fatal(err)
	}
	env.engine.statusFunc = func(gid string, call int) (StatusResult, error) {
		return StatusResult{Status: "active", Completed: 1, DownloadSpeed: 1}, nil
	}
	title, ep1 := env.seedTitleEpisode(t, "Show", "available")
	ep2 := env.seedEpisodeN(t, title, 2, "available")
	job1 := env.enqueueEpisode(t, title, ep1)
	job2 := env.enqueueEpisode(t, title, ep2)
	waitFor(t, "both active", func() bool {
		return env.jobStatus(t, job1.ID) == "active" && env.jobStatus(t, job2.ID) == "active"
	})
	if n := env.engine.addCallCount(); n != 2 {
		t.Fatalf("addUri calls = %d, want 2", n)
	}
	if _, err := env.worker.PauseJob(ctx, job1.ID); err != nil {
		t.Fatal(err)
	}
	// Engine stays running (job2 active), so resume takes the live-gid
	// unpause fast path: no second addUri for job1.
	if _, err := env.worker.ResumeJob(ctx, job1.ID); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "job1 active again", func() bool { return env.jobStatus(t, job1.ID) == "active" })
	if n := env.engine.addCallCount(); n != 2 {
		t.Errorf("addUri calls after resume = %d, want 2 (live-gid unpause, no second start)", n)
	}
	env.engine.mu.Lock()
	unpaused := append([]string{}, env.engine.unpauseGIDs...)
	env.engine.mu.Unlock()
	row1, _ := env.queries.GetDownloadJob(ctx, job1.ID)
	found := false
	for _, g := range unpaused {
		if g == row1.Aria2Gid.String {
			found = true
		}
	}
	if !found {
		t.Errorf("unpause gids = %v, want job1 gid %q among them", unpaused, row1.Aria2Gid.String)
	}
}

func TestWorkerResumeNoFreeSlotQueuesThenUnpausesSameGid(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t, Options{}) // concurrency 1
	ctx := context.Background()
	env.engine.statusFunc = func(gid string, call int) (StatusResult, error) {
		return StatusResult{Status: "active", Completed: 1, DownloadSpeed: 1}, nil
	}
	title, ep1 := env.seedTitleEpisode(t, "Show", "available")
	ep2 := env.seedEpisodeN(t, title, 2, "available")
	job1 := env.enqueueEpisode(t, title, ep1)
	waitFor(t, "job1 active", func() bool { return env.jobStatus(t, job1.ID) == "active" })
	job2, err := env.worker.CreateJob(ctx, title, ep2)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := env.db.ExecContext(ctx,
		`UPDATE download_jobs SET status='paused', aria2_gid='gid-paused-2' WHERE id=?`, job2.ID); err != nil {
		t.Fatal(err)
	}
	out, err := env.worker.ResumeJob(ctx, job2.ID)
	if err != nil {
		t.Fatal(err)
	}
	if out.Status != "queued" {
		t.Errorf("resume with no free slot status = %q, want queued", out.Status)
	}
	if n := env.engine.addCallCount(); n != 1 {
		t.Fatalf("addUri calls = %d, want 1 (no start while slot taken)", n)
	}
	// Free the slot: scheduler must unpause the SAME gid, not addUri.
	if _, err := env.worker.PauseJob(ctx, job1.ID); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "job2 active via same gid", func() bool {
		row, err := env.queries.GetDownloadJob(ctx, job2.ID)
		return err == nil && row.Status == "active" && row.Aria2Gid.String == "gid-paused-2"
	})
	if n := env.engine.addCallCount(); n != 1 {
		t.Errorf("addUri calls after slot frees = %d, want 1 (same-gid unpause)", n)
	}
	env.engine.mu.Lock()
	unpaused := append([]string{}, env.engine.unpauseGIDs...)
	env.engine.mu.Unlock()
	found := false
	for _, g := range unpaused {
		if g == "gid-paused-2" {
			found = true
		}
	}
	if !found {
		t.Errorf("unpause gids = %v, want gid-paused-2", unpaused)
	}
}

// TestAdoptableFile pins the adoption predicate: exact filename at
// the destination (inherent in destPath), exact size when known, no
// aria2 control file, regular non-empty file.
func TestAdoptableFile(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	mk := func(name string, size int) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, make([]byte, size), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	exact := int64(100)
	full := mk("full.mkv", 100)
	if size, ok := adoptableFile(full, &exact); !ok || size != 100 {
		t.Errorf("exact match = %d,%v, want 100,true", size, ok)
	}
	if _, ok := adoptableFile(full, nil); ok {
		t.Error("nil expected size must not adopt (unknown size cannot verify completeness)")
	}
	short := mk("short.mkv", 50)
	if _, ok := adoptableFile(short, &exact); ok {
		t.Error("size mismatch must not adopt")
	}
	partial := mk("partial.mkv", 100)
	if err := os.WriteFile(partial+".aria2", []byte("ctl"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, ok := adoptableFile(partial, &exact); ok {
		t.Error("aria2 control file present must not adopt")
	}
	if _, ok := adoptableFile(filepath.Join(dir, "missing.mkv"), &exact); ok {
		t.Error("missing file must not adopt")
	}
	if _, ok := adoptableFile(dir, nil); ok {
		t.Error("directory must not adopt")
	}
}

// TestWorkerAdoptsExistingLibraryFile: a queued job whose
// destination already holds the complete file (the title was
// removed without deleting files and re-added) completes without
// any aria2 transfer.
func TestWorkerAdoptsExistingLibraryFile(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t, Options{})
	title, ep := env.seedTitleEpisode(t, "Show", "available")
	// Create the job and place the complete file BEFORE enqueueing:
	// Enqueue auto-starts the worker, so writing afterwards races
	// tryStart's adoption check (and the fake engine never completes
	// on its own, turning a lost race into a waitFor timeout).
	job, err := env.worker.CreateJob(context.Background(), title, ep)
	if err != nil {
		t.Fatal(err)
	}
	// Adoption requires a known expected size (the placed file is
	// 100 bytes); record it on the episode row before enqueueing.
	if _, err := env.db.ExecContext(context.Background(),
		`UPDATE episodes SET size_bytes = 100 WHERE id = ?`, ep.ID); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(job.DestPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(job.DestPath, make([]byte, 100), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := env.worker.Enqueue(context.Background(), []int64{job.ID}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "job adopted complete", func() bool { return env.jobStatus(t, job.ID) == "complete" })
	gotEp, err := env.queries.GetEpisode(context.Background(), ep.ID)
	if err != nil {
		t.Fatal(err)
	}
	if gotEp.Status != "downloaded" {
		t.Errorf("episode status = %q, want downloaded", gotEp.Status)
	}
	env.engine.mu.Lock()
	adds := len(env.engine.addCalls)
	env.engine.mu.Unlock()
	if adds != 0 {
		t.Errorf("addUri calls = %d, want 0 (adoption must not transfer)", adds)
	}
}

// TestWorkerNoAdoptOnMismatchOrPartial: a wrong-size file or an
// aria2 control file falls through to the normal download path.
func TestWorkerNoAdoptOnMismatchOrPartial(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		size int
		ctl  bool
	}{
		{"size mismatch", 50, false},
		{"control file", 100, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			env := newTestEnv(t, Options{})
			total := int64(100)
			env.engine.statusFunc = func(gid string, call int) (StatusResult, error) {
				return StatusResult{Status: "complete", Completed: 100, Total: &total}, nil
			}
			// Pause first so the poll loop cannot start/adopt the job
			// in the window between enqueue and the fixture writes
			// below (that race made this test flaky under load).
			if _, err := env.worker.PauseAll(context.Background()); err != nil {
				t.Fatal(err)
			}
			title, ep := env.seedTitleEpisode(t, "Show", "available")
			job := env.enqueueEpisode(t, title, ep)
			jobRow, err := env.queries.GetDownloadJob(context.Background(), job.ID)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(filepath.Dir(jobRow.DestPath), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(jobRow.DestPath, make([]byte, tc.size), 0o644); err != nil {
				t.Fatal(err)
			}
			if tc.ctl {
				if err := os.WriteFile(jobRow.DestPath+".aria2", []byte("ctl"), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			if err := env.worker.Start(context.Background()); err != nil {
				t.Fatal(err)
			}
			if _, err := env.worker.ResumeAll(context.Background()); err != nil {
				t.Fatal(err)
			}
			waitFor(t, "job complete via engine", func() bool { return env.jobStatus(t, job.ID) == "complete" })
			env.engine.mu.Lock()
			adds := len(env.engine.addCalls)
			callsCopy := append([]fakeAddCall{}, env.engine.addCalls...)
			env.engine.mu.Unlock()
			if adds != 1 {
				row, _ := env.queries.GetDownloadJob(context.Background(), job.ID)
				allJobs, _ := env.queries.ListJobsByTitle(context.Background(), title.ID)
				t.Errorf("addUri calls = %d, want 1 (no adoption); calls=%+v job=%+v allJobs=%+v", adds, callsCopy, row, allJobs)
			}
		})
	}
}
