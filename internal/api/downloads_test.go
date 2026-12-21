package api

import (
	"bufio"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/zaheen4/circleflix/internal/config"
	"github.com/zaheen4/circleflix/internal/db"
	"github.com/zaheen4/circleflix/internal/db/sqlc"
	"github.com/zaheen4/circleflix/internal/downloads"
)

type stubEngine struct {
	mu         sync.Mutex
	running    bool
	statusFn   func(gid string, call int) (downloads.StatusResult, error)
	calls      map[string]int
	gidSeq     int
	globalOpts []map[string]string
}

var _ downloads.Engine = (*stubEngine)(nil)

func (e *stubEngine) Running() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.running
}
func (e *stubEngine) Start(ctx context.Context) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.running = true
	return nil
}
func (e *stubEngine) Stop(ctx context.Context) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.running = false
	return nil
}
func (e *stubEngine) AddURI(ctx context.Context, url, dir, out string, extra map[string]string) (string, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.gidSeq++
	return fmt.Sprintf("stub-gid-%d", e.gidSeq), nil
}
func (e *stubEngine) Pause(ctx context.Context, gid string) error   { return nil }
func (e *stubEngine) Unpause(ctx context.Context, gid string) error { return nil }
func (e *stubEngine) Remove(ctx context.Context, gid string) error  { return nil }
func (e *stubEngine) PauseAll(ctx context.Context) error            { return nil }
func (e *stubEngine) UnpauseAll(ctx context.Context) error          { return nil }
func (e *stubEngine) ChangeGlobalOption(ctx context.Context, o map[string]string) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	cp := make(map[string]string, len(o))
	for k, v := range o {
		cp[k] = v
	}
	e.globalOpts = append(e.globalOpts, cp)
	return nil
}

func (e *stubEngine) recordedGlobalOpts() []map[string]string {
	e.mu.Lock()
	defer e.mu.Unlock()
	out := make([]map[string]string, len(e.globalOpts))
	copy(out, e.globalOpts)
	return out
}

func (e *stubEngine) resetGlobalOpts() {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.globalOpts = nil
}
func (e *stubEngine) Status(ctx context.Context, gid string) (downloads.StatusResult, error) {
	e.mu.Lock()
	if e.calls == nil {
		e.calls = map[string]int{}
	}
	e.calls[gid]++
	call := e.calls[gid]
	fn := e.statusFn
	e.mu.Unlock()
	if fn != nil {
		return fn(gid, call)
	}
	total := int64(100)
	return downloads.StatusResult{Status: "complete", Completed: 100, Total: &total}, nil
}

type downloadsTestEnv struct {
	root    string
	cfg     *config.Config
	db      *sql.DB
	queries *sqlc.Queries
	engine  downloads.Engine
	stub    *stubEngine
	worker  *downloads.Worker
	handler http.Handler
}

func newDownloadsEnv(t *testing.T, opts downloads.Options) *downloadsTestEnv {
	return newDownloadsEnvWithEngine(t, &stubEngine{}, opts)
}

func newDownloadsEnvWithEngine(t *testing.T, engine downloads.Engine, opts downloads.Options) *downloadsTestEnv {
	t.Helper()
	root := t.TempDir()
	cfg := &config.Config{
		ConfigDir:              filepath.Join(root, "config"),
		StateDir:               filepath.Join(root, "state"),
		LibraryPath:            filepath.Join(root, "library"),
		Port:                   18765,
		PlayerMode:             "auto",
		PauseOnLowBattery:      false,
		MaxConcurrentDownloads: 2,
		MaxConnectionsPerFile:  8,
	}
	if err := os.MkdirAll(cfg.LibraryPath, 0o755); err != nil {
		t.Fatal(err)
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
	queries := sqlc.New(sqldb)
	if opts.PollInterval == 0 {
		opts.PollInterval = 2 * time.Millisecond
	}
	if opts.Logger == nil {
		opts.Logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	if opts.DB == nil {
		opts.DB = sqldb
	}
	worker := downloads.NewWorker(cfg, queries, engine, opts)
	t.Cleanup(func() { _ = worker.Stop(context.Background()) })
	srv := NewServer(Deps{
		Port: 18765, Config: cfg, Queries: queries, Worker: worker,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	handler := srv.Handler(fstest.MapFS{"index.html": {Data: []byte("x")}})
	stub, _ := engine.(*stubEngine)
	return &downloadsTestEnv{root: root, cfg: cfg, db: sqldb, queries: queries, engine: engine, stub: stub, worker: worker, handler: handler}
}

func (e *downloadsTestEnv) seedEpisode(t *testing.T, status string, size int64) (sqlc.Title, sqlc.Episode) {
	t.Helper()
	ctx := context.Background()
	title, err := e.queries.InsertTitle(ctx, sqlc.InsertTitleParams{
		Kind: "tv", Name: "Show", Genres: `["Drama"]`,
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
		SizeBytes: sql.NullInt64{Int64: size, Valid: true},
		Status:    status,
	})
	if err != nil {
		t.Fatal(err)
	}
	return title, ep
}

func waitForDownloads(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(2 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func decodeBody[T any](t *testing.T, rec *httptest.ResponseRecorder) T {
	t.Helper()
	var out T
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode %s: %v", rec.Body.String(), err)
	}
	return out
}

func TestDownloadsCreateCompletes(t *testing.T) {
	t.Parallel()
	env := newDownloadsEnv(t, downloads.Options{})
	_, ep := env.seedEpisode(t, "available", 100)
	_, epDownloaded := env.seedEpisode(t, "downloaded", 100)

	body := fmt.Sprintf(`{"episode_ids":[%d,%d,%d]}`, ep.ID, ep.ID, epDownloaded.ID)
	rec := doJSON(env.handler, http.MethodPost, "/api/downloads", body)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create = %d (%s)", rec.Code, rec.Body.String())
	}
	out := decodeBody[DownloadCreateOut](t, rec)
	if len(out.Jobs) != 1 {
		t.Fatalf("jobs = %d, want 1 (dedupe + skip downloaded): %s", len(out.Jobs), rec.Body.String())
	}
	if out.EstimatedBytes == nil || *out.EstimatedBytes != 100 {
		t.Errorf("estimated = %v, want 100", out.EstimatedBytes)
	}
	if out.Jobs[0].Status != "queued" && out.Jobs[0].Status != "active" {
		t.Errorf("job status = %q", out.Jobs[0].Status)
	}
	waitForDownloads(t, "job complete", func() bool {
		job, err := env.queries.GetDownloadJob(context.Background(), out.Jobs[0].ID)
		if err != nil || job.Status != "complete" {
			return false
		}
		epNow, err := env.queries.GetEpisode(context.Background(), ep.ID)
		return err == nil && epNow.Status == "downloaded"
	})
	gotEp, _ := env.queries.GetEpisode(context.Background(), ep.ID)
	if gotEp.Status != "downloaded" {
		t.Errorf("episode status = %q, want downloaded", gotEp.Status)
	}
}

func TestDownloadsCreateNotFoundAndOversizeEnqueues(t *testing.T) {
	t.Parallel()
	env := newDownloadsEnv(t, downloads.Options{
		DiskUsage: func(path string) (int64, int64, error) { return 10, 0, nil },
	})
	rec := doJSON(env.handler, http.MethodPost, "/api/downloads", `{"episode_ids":[999]}`)
	if rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), "Episode 999 not found") {
		t.Errorf("unknown episode = %d (%s)", rec.Code, rec.Body.String())
	}
	// Oversize enqueue is unconditional: the job is created (201) and
	// the worker pauses it at the space guardrail instead of the API
	// refusing the whole batch with 409.
	_, ep := env.seedEpisode(t, "available", 100)
	rec = doJSON(env.handler, http.MethodPost, "/api/downloads", fmt.Sprintf(`{"episode_ids":[%d]}`, ep.ID))
	if rec.Code != http.StatusCreated {
		t.Fatalf("oversized = %d (%s), want 201 with job created", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"free_bytes":10`) {
		t.Errorf("create body = %s, want free_bytes reported as 10", rec.Body.String())
	}
}

func TestDownloadsControlsAndLimits(t *testing.T) {
	t.Parallel()
	env := newDownloadsEnv(t, downloads.Options{})
	env.stub.statusFn = func(gid string, call int) (downloads.StatusResult, error) {
		return downloads.StatusResult{Status: "active", Completed: 1, DownloadSpeed: 1}, nil
	}
	_, ep := env.seedEpisode(t, "available", 100)
	rec := doJSON(env.handler, http.MethodPost, "/api/downloads", fmt.Sprintf(`{"episode_ids":[%d]}`, ep.ID))
	if rec.Code != http.StatusCreated {
		t.Fatalf("create = %d (%s)", rec.Code, rec.Body.String())
	}
	out := decodeBody[DownloadCreateOut](t, rec)
	jobID := out.Jobs[0].ID
	waitForDownloads(t, "job active", func() bool {
		job, err := env.queries.GetDownloadJob(context.Background(), jobID)
		return err == nil && job.Status == "active"
	})

	rec = doJSON(env.handler, http.MethodPost, fmt.Sprintf("/api/downloads/%d/pause", jobID), "")
	if rec.Code != http.StatusOK {
		t.Fatalf("pause = %d (%s)", rec.Code, rec.Body.String())
	}
	if got := decodeBody[DownloadJobOut](t, rec); got.Status != "paused" {
		t.Errorf("paused status = %q", got.Status)
	}
	rec = doJSON(env.handler, http.MethodPost, fmt.Sprintf("/api/downloads/%d/resume", jobID), "")
	if rec.Code != http.StatusOK {
		t.Fatalf("resume = %d (%s)", rec.Code, rec.Body.String())
	}
	waitForDownloads(t, "job active after resume", func() bool {
		job, err := env.queries.GetDownloadJob(context.Background(), jobID)
		return err == nil && job.Status == "active"
	})
	rec = doJSON(env.handler, http.MethodPost, fmt.Sprintf("/api/downloads/%d/cancel", jobID), "")
	if rec.Code != http.StatusOK {
		t.Fatalf("cancel = %d (%s)", rec.Code, rec.Body.String())
	}
	cancelled := decodeBody[DownloadJobOut](t, rec)
	if cancelled.Status != "error" || cancelled.Error == nil || *cancelled.Error != "cancelled by user" {
		t.Errorf("cancelled = %+v", cancelled)
	}
	// Pause on error job -> 409; unknown job -> 404.
	rec = doJSON(env.handler, http.MethodPost, fmt.Sprintf("/api/downloads/%d/pause", jobID), "")
	if rec.Code != http.StatusConflict {
		t.Errorf("pause error job = %d (%s), want 409", rec.Code, rec.Body.String())
	}
	rec = doJSON(env.handler, http.MethodPost, "/api/downloads/9999/pause", "")
	if rec.Code != http.StatusNotFound {
		t.Errorf("pause unknown = %d (%s), want 404", rec.Code, rec.Body.String())
	}
	// Retry resets the same row.
	rec = doJSON(env.handler, http.MethodPost, fmt.Sprintf("/api/downloads/%d/retry", jobID), "")
	if rec.Code != http.StatusOK {
		t.Fatalf("retry = %d (%s)", rec.Code, rec.Body.String())
	}
	if got := decodeBody[DownloadJobOut](t, rec); got.ID != jobID {
		t.Errorf("retry row id = %d, want same row %d", got.ID, jobID)
	}

	// Limits validation + persistence surface.
	rec = doJSON(env.handler, http.MethodPut, "/api/downloads/limits", `{"max_concurrent_downloads":9}`)
	if rec.Code != http.StatusUnprocessableEntity ||
		!strings.Contains(rec.Body.String(), "max_concurrent_downloads must be between 1 and 4") {
		t.Errorf("limits invalid = %d (%s)", rec.Code, rec.Body.String())
	}
	rec = doJSON(env.handler, http.MethodPut, "/api/downloads/limits", `{"max_concurrent_downloads":3}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("limits put = %d (%s)", rec.Code, rec.Body.String())
	}
	if got := decodeBody[DownloadLimitsOut](t, rec); got.MaxConcurrentDownloads != 3 {
		t.Errorf("limits = %+v", got)
	}
	rec = doJSON(env.handler, http.MethodGet, "/api/downloads/limits", "")
	if got := decodeBody[DownloadLimitsOut](t, rec); got.MaxConcurrentDownloads != 3 {
		t.Errorf("limits get = %+v", got)
	}
}

func TestDownloadsClearFinishedAndPriority(t *testing.T) {
	t.Parallel()
	env := newDownloadsEnv(t, downloads.Options{})
	ctx := context.Background()
	title, ep := env.seedEpisode(t, "available", 100)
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

	rec := doJSON(env.handler, http.MethodPost, "/api/downloads/clear-finished", `{"statuses":[]}`)
	if got := decodeBody[ClearFinishedOut](t, rec); got.Deleted != 0 {
		t.Errorf("empty statuses deleted = %+v, want 0", got)
	}
	rec = doJSON(env.handler, http.MethodPost, "/api/downloads/clear-finished", `{"statuses":["queued"]}`)
	if got := decodeBody[ClearFinishedOut](t, rec); got.Deleted != 0 {
		t.Errorf("queued-only statuses deleted = %+v, want 0 (never deletes queued)", got)
	}
	rec = doJSON(env.handler, http.MethodPost, "/api/downloads/clear-finished", `{"statuses":["bogus"]}`)
	if rec.Code != http.StatusUnprocessableEntity {
		t.Errorf("bogus status = %d (%s), want 422", rec.Code, rec.Body.String())
	}
	rec = doJSON(env.handler, http.MethodPost, "/api/downloads/clear-finished", `{}`)
	if got := decodeBody[ClearFinishedOut](t, rec); got.Deleted != 2 {
		t.Errorf("defaults deleted = %+v, want 2", got)
	}
	for _, id := range []int64{completeID, errorID} {
		if _, err := env.queries.GetDownloadJob(ctx, id); err == nil {
			t.Errorf("job %d still exists after clear-finished", id)
		}
	}
	if _, err := env.queries.GetDownloadJob(ctx, queuedID); err != nil {
		t.Errorf("queued job removed by clear-finished: %v", err)
	}

	// Priority move on the queued job (single in queue) is a no-op 200.
	rec = doJSON(env.handler, http.MethodPost, fmt.Sprintf("/api/downloads/%d/priority", queuedID), `{"direction":"up"}`)
	if rec.Code != http.StatusOK {
		t.Errorf("priority up single = %d (%s)", rec.Code, rec.Body.String())
	}
	rec = doJSON(env.handler, http.MethodPost, fmt.Sprintf("/api/downloads/%d/priority", completeID), `{"direction":"up"}`)
	if rec.Code != http.StatusNotFound {
		t.Errorf("priority deleted job = %d (%s), want 404", rec.Code, rec.Body.String())
	}
}

func TestDownloadsSSEInitialAndChangeOnly(t *testing.T) {
	t.Parallel()
	env := newDownloadsEnv(t, downloads.Options{})
	_, ep := env.seedEpisode(t, "available", 100)
	srv := httptest.NewServer(env.handler)
	defer srv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/api/downloads/stream", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if ct := resp.Header.Get("Content-Type"); ct != "text/event-stream" {
		t.Fatalf("Content-Type = %q, want text/event-stream", ct)
	}
	lines := make(chan string, 16)
	go func() {
		scanner := bufio.NewScanner(resp.Body)
		for scanner.Scan() {
			lines <- scanner.Text()
		}
		close(lines)
	}()
	readData := func(what string) string {
		t.Helper()
		deadline := time.After(2 * time.Second)
		for {
			select {
			case line, ok := <-lines:
				if !ok {
					t.Fatalf("stream closed waiting for %s", what)
				}
				if strings.HasPrefix(line, "data:") {
					return line
				}
			case <-deadline:
				t.Fatalf("timed out waiting for %s", what)
			}
		}
	}
	first := readData("initial snapshot")
	if !strings.Contains(first, `"jobs"`) && !strings.HasPrefix(first, "data: [") {
		t.Errorf("initial event = %q, want snapshot array", first)
	}
	// Quiet: no event without a change (skip blank SSE separators).
	quietDeadline := time.After(150 * time.Millisecond)
quiet:
	for {
		select {
		case line := <-lines:
			if line == "" {
				continue
			}
			t.Fatalf("unexpected event without change: %q", line)
		case <-quietDeadline:
			break quiet
		}
	}
	// Enqueue creates a change -> next event arrives.
	rec := doJSON(env.handler, http.MethodPost, "/api/downloads", fmt.Sprintf(`{"episode_ids":[%d]}`, ep.ID))
	if rec.Code != http.StatusCreated {
		t.Fatalf("create = %d (%s)", rec.Code, rec.Body.String())
	}
	second := readData("post-enqueue snapshot")
	if !strings.Contains(second, "queued") && !strings.Contains(second, "active") && !strings.Contains(second, "complete") {
		t.Errorf("second event = %q", second)
	}
	cancel()
}

func TestDownloadsMissingAria2Binary503NoRows(t *testing.T) {
	t.Parallel()
	env := newDownloadsEnvWithEngine(t, downloads.NewClient("/nonexistent/aria2c-xyz"), downloads.Options{})
	_, ep := env.seedEpisode(t, "available", 100)
	rec := doJSON(env.handler, http.MethodPost, "/api/downloads", fmt.Sprintf(`{"episode_ids":[%d]}`, ep.ID))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("create without aria2 = %d (%s), want 503", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "aria2c is not installed") {
		t.Errorf("503 body = %s", rec.Body.String())
	}
	rec = doJSON(env.handler, http.MethodGet, "/api/downloads", "")
	if got := strings.TrimSpace(rec.Body.String()); got != "[]" {
		t.Errorf("jobs after 503 = %s, want [] (no rows created)", got)
	}
}

func TestDownloadsActiveOnlyFilter(t *testing.T) {
	t.Parallel()
	env := newDownloadsEnv(t, downloads.Options{})
	ctx := context.Background()
	title, ep := env.seedEpisode(t, "available", 100)
	mk := func(status string) {
		job, err := env.worker.CreateJob(ctx, title, ep)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := env.db.ExecContext(ctx, `UPDATE download_jobs SET status=? WHERE id=?`, status, job.ID); err != nil {
			t.Fatal(err)
		}
	}
	mk("complete")
	mk("error")
	mk("queued")
	mk("paused")
	rec := doJSON(env.handler, http.MethodGet, "/api/downloads?active_only=true", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("active_only = %d (%s)", rec.Code, rec.Body.String())
	}
	jobs := decodeBody[[]DownloadJobOut](t, rec)
	if len(jobs) != 2 {
		t.Fatalf("active_only jobs = %d, want 2 (queued+paused): %s", len(jobs), rec.Body.String())
	}
	for _, j := range jobs {
		if j.Status != "queued" && j.Status != "paused" {
			t.Errorf("active_only job status = %q", j.Status)
		}
	}
}

func TestDownloadsUnknownSizeGuardrail(t *testing.T) {
	t.Parallel()
	env := newDownloadsEnv(t, downloads.Options{
		DiskUsage: func(path string) (int64, int64, error) { return 10, 0, nil },
	})
	ctx := context.Background()
	title, _ := env.seedEpisode(t, "available", 100)
	unknownEp, err := env.queries.InsertEpisode(ctx, sqlc.InsertEpisodeParams{
		TitleID: title.ID, SeasonNumber: sql.NullInt64{Int64: 1, Valid: true},
		Number:   sql.NullInt64{Int64: 2, Valid: true},
		Name:     sql.NullString{String: "Unknown", Valid: true},
		Filename: sql.NullString{String: "unknown.mkv", Valid: true},
		FileUrl:  sql.NullString{String: "http://ftp6.circleftp.net/FILE/unknown.mkv", Valid: true},
		Status:   "available",
	})
	if err != nil {
		t.Fatal(err)
	}
	// Oversized known episode.
	big, err := env.queries.InsertEpisode(ctx, sqlc.InsertEpisodeParams{
		TitleID: title.ID, SeasonNumber: sql.NullInt64{Int64: 1, Valid: true},
		Number:    sql.NullInt64{Int64: 3, Valid: true},
		Name:      sql.NullString{String: "Big", Valid: true},
		Filename:  sql.NullString{String: "big.mkv", Valid: true},
		FileUrl:   sql.NullString{String: "http://ftp6.circleftp.net/FILE/big.mkv", Valid: true},
		SizeBytes: sql.NullInt64{Int64: 100, Valid: true},
		Status:    "available",
	})
	if err != nil {
		t.Fatal(err)
	}
	// Mixed known-oversized + unknown -> both enqueue (201); the
	// worker pauses the oversized one at its start guardrail.
	rec := doJSON(env.handler, http.MethodPost, "/api/downloads",
		fmt.Sprintf(`{"episode_ids":[%d,%d]}`, big.ID, unknownEp.ID))
	if rec.Code != http.StatusCreated {
		t.Fatalf("mixed oversized = %d (%s), want 201 (enqueue, guardrail pauses)", rec.Code, rec.Body.String())
	}
	// Unknown alone (fresh episode: the mixed create above already
	// queued unknownEp) -> 201 with estimated_bytes null.
	unknown2, err := env.queries.InsertEpisode(ctx, sqlc.InsertEpisodeParams{
		TitleID: title.ID, SeasonNumber: sql.NullInt64{Int64: 1, Valid: true},
		Number:   sql.NullInt64{Int64: 4, Valid: true},
		Name:     sql.NullString{String: "Unknown2", Valid: true},
		Filename: sql.NullString{String: "unknown2.mkv", Valid: true},
		FileUrl:  sql.NullString{String: "http://ftp6.circleftp.net/FILE/unknown2.mkv", Valid: true},
		Status:   "available",
	})
	if err != nil {
		t.Fatal(err)
	}
	rec = doJSON(env.handler, http.MethodPost, "/api/downloads",
		fmt.Sprintf(`{"episode_ids":[%d]}`, unknown2.ID))
	if rec.Code != http.StatusCreated {
		t.Fatalf("unknown-only = %d (%s), want 201", rec.Code, rec.Body.String())
	}
	var raw struct {
		EstimatedBytes *int64           `json:"estimated_bytes"`
		Jobs           []DownloadJobOut `json:"jobs"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &raw); err != nil {
		t.Fatal(err)
	}
	if raw.EstimatedBytes != nil {
		t.Errorf("estimated_bytes = %v, want null for unknown size", *raw.EstimatedBytes)
	}
	if len(raw.Jobs) != 1 {
		t.Errorf("jobs = %d, want 1", len(raw.Jobs))
	}
}

func TestDownloadsLiveLimitsPayload(t *testing.T) {
	t.Parallel()
	env := newDownloadsEnv(t, downloads.Options{})
	env.stub.statusFn = func(gid string, call int) (downloads.StatusResult, error) {
		return downloads.StatusResult{Status: "active", Completed: 1, DownloadSpeed: 1}, nil
	}
	_, ep := env.seedEpisode(t, "available", 100)
	rec := doJSON(env.handler, http.MethodPost, "/api/downloads", fmt.Sprintf(`{"episode_ids":[%d]}`, ep.ID))
	if rec.Code != http.StatusCreated {
		t.Fatalf("create = %d (%s)", rec.Code, rec.Body.String())
	}
	env.stub.resetGlobalOpts()
	rec = doJSON(env.handler, http.MethodPut, "/api/downloads/limits",
		`{"max_overall_download_limit_kbps":500,"max_concurrent_downloads":3}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("put limits = %d (%s)", rec.Code, rec.Body.String())
	}
	opts := env.stub.recordedGlobalOpts()
	if len(opts) == 0 {
		t.Fatal("no live global option applied")
	}
	last := opts[len(opts)-1]
	if last["max-overall-download-limit"] != "500K" || last["max-concurrent-downloads"] != "3" {
		t.Errorf("live payload = %v, want 500K/3", last)
	}
	rec = doJSON(env.handler, http.MethodPut, "/api/downloads/limits", `{"max_overall_download_limit_kbps":0}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("put limits zero = %d (%s)", rec.Code, rec.Body.String())
	}
	opts = env.stub.recordedGlobalOpts()
	last = opts[len(opts)-1]
	if last["max-overall-download-limit"] != "0" {
		t.Errorf("live payload unlimited = %v, want 0", last)
	}
}
