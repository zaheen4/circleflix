package downloads

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"github.com/zaheen4/circleflix/internal/config"
	"github.com/zaheen4/circleflix/internal/db/sqlc"
)

const (
	// SubscriberQueueMaxSize bounds each SSE subscriber queue; slow
	// subscribers are dropped (worker.SubscriberQueueMaxSize mirrors
	// SUBSCRIBER_QUEUE_MAXSIZE).
	SubscriberQueueMaxSize = 64
	pollFailureLimit       = 5
	maxRetryAttempts       = 3
)

var defaultRetryBackoff = []time.Duration{30 * time.Second, 120 * time.Second, 600 * time.Second}

// Options carries injectable seams (mirroring worker.py constructor).
type Options struct {
	PollInterval  time.Duration
	LimitsPath    string
	Now           func() time.Time
	BatteryReader func() (*int, bool)
	DiskUsage     func(path string) (freeBytes, totalBytes int64, err error)
	// Notify is the download-complete notification sink (title name,
	// episode code); nil disables dispatch. Called off the poll loop.
	Notify func(titleName, episodeCode *string)
	Logger *slog.Logger
	// DB enables transactional multi-writes via sqlc.WithTx; nil falls
	// back to sequential statements on Queries.
	DB *sql.DB
	// RetryBackoff overrides the auto-retry delays (default 30s/120s/600s).
	RetryBackoff []time.Duration
}

// pollEntry identifies one poll goroutine generation for a job, so a
// retiring poller never deletes a respawned poller's registration.
type pollEntry struct {
	cancel context.CancelFunc
	gen    uint64
}

// LimitsPatch is a partial limits update (nil fields keep current values).
type LimitsPatch struct {
	MaxOverallDownloadLimitKBPS *int64
	MaxConcurrentDownloads      *int64
	ConnectionsPerFile          *int64
}

// PauseAllResult mirrors worker.pause_all's return dict.
type PauseAllResult struct {
	QueuePaused bool  `json:"queue_paused"`
	Paused      int64 `json:"paused"`
}

// ResumeAllResult mirrors worker.resume_all's return dict.
type ResumeAllResult struct {
	QueuePaused bool  `json:"queue_paused"`
	Resumed     int64 `json:"resumed"`
}

// Subscriber is one SSE snapshot subscription.
type Subscriber struct {
	Ch      chan []JobSnapshot
	Dropped chan struct{}
}

// Worker is the single-scheduler download state machine. One scheduler
// goroutine blocks on a wake channel when idle (no polling loops);
// per-job poll goroutines exist only while a job is active.
type Worker struct {
	cfg     *config.Config
	queries *sqlc.Queries
	db      *sql.DB
	engine  Engine
	opts    Options
	backoff []time.Duration

	limitsPath string
	pollInt    time.Duration

	limitsMu sync.RWMutex
	limits   Limits

	migrationMu     sync.Mutex
	migration       MigrationStatus
	migrationCancel context.CancelFunc
	migrationDone   chan struct{}

	mu      sync.Mutex
	startMu sync.Mutex
	// tryStartMu serializes tryStart: two concurrent starts for the
	// same job (scheduler pop racing Start-time reconcile) must not
	// both pass the queued check and issue duplicate engine starts.
	tryStartMu sync.Mutex
	wake       chan struct{}
	queue      []int64
	active     map[int64]bool
	starting   int
	// startingIDs tracks jobs between dequeue and poller
	// registration; reconcile must not demote their just-claimed
	// active rows back to queued (would allow a second claim).
	startingIDs  map[int64]int
	deferred     map[int64]bool
	retryWaiting map[int64]bool
	pollCancels  map[int64]*pollEntry
	pollSeq      uint64
	subscribers  map[*Subscriber]bool
	broadcastMu  sync.Mutex
	notifySem    chan struct{}

	started       bool
	stopping      bool
	lifeCtx       context.Context
	lifeCancel    context.CancelFunc
	schedulerDone chan struct{}
	iterations    atomic.Int64
}

// NewWorker builds a worker over cfg/queries/engine (engine nil means a
// production aria2 client for cfg.Aria2cPath).
func NewWorker(cfg *config.Config, q *sqlc.Queries, engine Engine, opts Options) *Worker {
	if engine == nil {
		engine = NewClient(cfg.Aria2cPath)
	}
	if opts.PollInterval <= 0 {
		opts.PollInterval = time.Second
	}
	if opts.Now == nil {
		opts.Now = func() time.Time { return time.Now().UTC() }
	}
	if opts.BatteryReader == nil {
		opts.BatteryReader = func() (*int, bool) { return ReadBattery("") }
	}
	if opts.DiskUsage == nil {
		opts.DiskUsage = diskSpace
	}
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	limitsPath := opts.LimitsPath
	if limitsPath == "" {
		limitsPath = cfg.DownloadLimitsPath()
	}
	backoff := opts.RetryBackoff
	if len(backoff) == 0 {
		backoff = defaultRetryBackoff
	}
	w := &Worker{
		cfg: cfg, queries: q, db: opts.DB, engine: engine, opts: opts,
		backoff:      backoff,
		limitsPath:   limitsPath,
		pollInt:      opts.PollInterval,
		wake:         make(chan struct{}, 1),
		active:       map[int64]bool{},
		startingIDs:  map[int64]int{},
		deferred:     map[int64]bool{},
		retryWaiting: map[int64]bool{},
		pollCancels:  map[int64]*pollEntry{},
		subscribers:  map[*Subscriber]bool{},
		notifySem:    make(chan struct{}, 4),
	}
	w.limits = w.loadLimits()
	return w
}

func (w *Worker) now() time.Time { return w.opts.Now().UTC() }

func (w *Worker) logger() *slog.Logger { return w.opts.Logger }

// Engine exposes the underlying engine (tests/diagnostics).
func (w *Worker) Engine() Engine { return w.engine }

// IsIdle mirrors worker.is_idle (queue empty and nothing active;
// battery-deferred jobs alone count as idle).
func (w *Worker) IsIdle() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return len(w.queue) == 0 && len(w.active) == 0
}

// SchedulerIterations is a test seam incremented once per scheduler-loop
// iteration, proving the loop blocks instead of busy-spinning.
func (w *Worker) SchedulerIterations() int64 { return w.iterations.Load() }

// withTx runs fn against transactional queries when a DB handle is
// configured (sqlc.WithTx); otherwise fn runs sequentially on Queries.
func (w *Worker) withTx(ctx context.Context, fn func(q *sqlc.Queries) error) error {
	if w.db == nil {
		return fn(w.queries)
	}
	tx, err := w.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	q := w.queries.WithTx(tx)
	if err := fn(q); err != nil {
		_ = tx.Rollback()
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit tx: %w", err)
	}
	return nil
}

// DB exposes the configured DB handle (tx plumbing for API callers).
func (w *Worker) DB() *sql.DB { return w.db }

// ---- limits --------------------------------------------------------------

func limitsDefaults(cfg *config.Config) Limits {
	return Limits{
		MaxOverallDownloadLimitKBPS: int64(cfg.MaxDownloadKBPS),
		MaxConcurrentDownloads:      int64(cfg.MaxConcurrentDownloads),
		ConnectionsPerFile:          int64(cfg.MaxConnectionsPerFile),
	}
}

func (w *Worker) loadLimits() Limits {
	defaults := limitsDefaults(w.cfg)
	data, err := os.ReadFile(w.limitsPath)
	if err != nil {
		return defaults
	}
	var m map[string]any
	if err := json.Unmarshal(data, &m); err != nil || m == nil {
		return defaults
	}
	return limitsFromMap(m, defaults)
}

func (w *Worker) saveLimits() error {
	if err := os.MkdirAll(filepath.Dir(w.limitsPath), 0o755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(w.GetLimits(), "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	tmp, err := os.CreateTemp(filepath.Dir(w.limitsPath), "."+filepath.Base(w.limitsPath)+".tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer func() { _ = os.Remove(tmpName) }()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpName, w.limitsPath)
}

// GetLimits returns a copy of the current limits.
func (w *Worker) GetLimits() Limits {
	w.limitsMu.RLock()
	defer w.limitsMu.RUnlock()
	return w.limits
}

// QueuePaused reports the master queue switch (settings surface seam).
func (w *Worker) QueuePaused() bool { return w.GetLimits().QueuePaused }

// UpdateLimits validates, persists, applies live, and wakes the scheduler.
func (w *Worker) UpdateLimits(ctx context.Context, patch LimitsPatch) (Limits, error) {
	w.limitsMu.Lock()
	updated := w.limits
	if patch.MaxOverallDownloadLimitKBPS != nil {
		updated.MaxOverallDownloadLimitKBPS = *patch.MaxOverallDownloadLimitKBPS
	}
	if patch.MaxConcurrentDownloads != nil {
		updated.MaxConcurrentDownloads = *patch.MaxConcurrentDownloads
	}
	if patch.ConnectionsPerFile != nil {
		updated.ConnectionsPerFile = *patch.ConnectionsPerFile
	}
	if err := updated.Validate(); err != nil {
		w.limitsMu.Unlock()
		return Limits{}, err
	}
	prev := w.limits
	w.limits = updated
	w.limitsMu.Unlock()
	if err := w.saveLimits(); err != nil {
		// Roll back: live state must never diverge from disk.
		w.limitsMu.Lock()
		w.limits = prev
		w.limitsMu.Unlock()
		return Limits{}, fmt.Errorf("save download limits: %w", err)
	}
	w.applyLimitsLive(ctx)
	w.wakeUp()
	return w.GetLimits(), nil
}

func (w *Worker) setQueuePaused(paused bool) {
	w.limitsMu.Lock()
	prev := w.limits.QueuePaused
	w.limits.QueuePaused = paused
	w.limitsMu.Unlock()
	if err := w.saveLimits(); err != nil {
		w.limitsMu.Lock()
		w.limits.QueuePaused = prev
		w.limitsMu.Unlock()
		w.logger().Warn("save queue_paused failed", "error", err)
	}
}

func (w *Worker) applyLimitsLive(ctx context.Context) {
	if w.engine == nil || !w.engine.Running() {
		return
	}
	limits := w.GetLimits()
	overall := "0"
	if limits.MaxOverallDownloadLimitKBPS > 0 {
		overall = fmt.Sprintf("%dK", limits.MaxOverallDownloadLimitKBPS)
	}
	options := map[string]string{
		"max-overall-download-limit": overall,
		"max-concurrent-downloads":   fmt.Sprintf("%d", limits.MaxConcurrentDownloads),
	}
	if err := w.engine.ChangeGlobalOption(ctx, options); err != nil {
		w.logger().Warn("failed to apply download limits live", "error", err)
	}
}

// ---- guardrail -----------------------------------------------------------

func existingAncestorPath(p string) string {
	candidate := p
	for {
		if _, err := os.Stat(candidate); err == nil {
			return candidate
		}
		parent := filepath.Dir(candidate)
		if parent == candidate {
			return candidate
		}
		candidate = parent
	}
}

// FreeBytes mirrors worker.free_bytes_for over the injected disk seam.
func (w *Worker) FreeBytes(path string) (int64, error) {
	if path == "" {
		path = w.cfg.LibraryPath
	}
	free, _, err := w.opts.DiskUsage(existingAncestorPath(path))
	return free, err
}

// ReserveBytes is the always-kept-free safety margin on the library
// volume: 1% of total capacity, floored at 1 GiB and capped at 5 GiB.
// Downloads only start into space beyond the reserve, so the disk can
// never be filled to a hard ENOSPC by the queue.
func ReserveBytes(totalBytes int64) int64 {
	const floor = int64(1) << 30
	const ceil = int64(5) << 30
	reserve := totalBytes / 100
	if reserve < floor {
		return floor
	}
	if reserve > ceil {
		return ceil
	}
	return reserve
}

// insufficientFor reports whether size fits into free space beyond the
// reserve; it returns the typed error when it does not.
func insufficientFor(size, free, reserve int64) *InsufficientSpaceError {
	if size > free-reserve {
		return &InsufficientSpaceError{Needed: size, Free: free, Reserve: reserve}
	}
	return nil
}

// CheckFits mirrors worker.check_fits; size nil skips the check. A
// known size fits only when free space stays above the reserve after
// the download.
func (w *Worker) CheckFits(size *int64) (int64, error) {
	free, total, err := w.opts.DiskUsage(existingAncestorPath(w.cfg.LibraryPath))
	if err != nil {
		return 0, err
	}
	if size != nil {
		if ins := insufficientFor(*size, free, ReserveBytes(total)); ins != nil {
			return free, ins
		}
	}
	return free, nil
}

// committedBytes sums the not-yet-downloaded bytes of active jobs:
// sizes the queue has already committed to this volume. tryStart is
// serialized, so samples are consistent.
func (w *Worker) committedBytes(ctx context.Context) (int64, error) {
	rows, err := w.queries.ListDownloadJobs(ctx)
	if err != nil {
		return 0, err
	}
	var total int64
	for _, job := range rows {
		if job.Status != "active" {
			continue
		}
		var size int64
		if job.TotalBytes.Valid {
			size = job.TotalBytes.Int64
		} else if job.EpisodeID.Valid {
			if ep, err := w.queries.GetEpisode(ctx, job.EpisodeID.Int64); err == nil && ep.SizeBytes.Valid {
				size = ep.SizeBytes.Int64
			}
		}
		if size > job.BytesDownloaded {
			total += size - job.BytesDownloaded
		}
	}
	return total, nil
}

// checkFitsCommitted is CheckFits against space left after the
// reserve AND bytes already committed to active downloads, so
// concurrent starts cannot collectively starve the reserve.
func (w *Worker) checkFitsCommitted(ctx context.Context, size *int64) (int64, error) {
	free, total, err := w.opts.DiskUsage(existingAncestorPath(w.cfg.LibraryPath))
	if err != nil {
		return 0, err
	}
	if size != nil {
		committed, cerr := w.committedBytes(ctx)
		if cerr != nil {
			return 0, fmt.Errorf("compute committed download bytes: %w", cerr)
		}
		available := free - committed
		if available < 0 {
			available = 0
		}
		if ins := insufficientFor(*size, available, ReserveBytes(total)); ins != nil {
			return free, ins
		}
	}
	return free, nil
}

// AssertFits is the package-level form (auto-next without a worker).
func AssertFits(size int64, libraryPath string, diskUsage func(path string) (freeBytes, totalBytes int64, err error)) (int64, error) {
	if diskUsage == nil {
		diskUsage = diskSpace
	}
	free, total, err := diskUsage(existingAncestorPath(libraryPath))
	if err != nil {
		return 0, err
	}
	if ins := insufficientFor(size, free, ReserveBytes(total)); ins != nil {
		return free, ins
	}
	return free, nil
}

// ---- lifecycle -----------------------------------------------------------

func (w *Worker) wakeUp() {
	select {
	case w.wake <- struct{}{}:
	default:
	}
}

// Start launches the scheduler (idempotent; reconciles orphan rows).
func (w *Worker) Start(ctx context.Context) error {
	w.startMu.Lock()
	defer w.startMu.Unlock()

	w.limitsMu.Lock()
	w.limits = w.loadLimits()
	w.limitsMu.Unlock()

	w.mu.Lock()
	already := w.started
	w.mu.Unlock()
	if already {
		swept := w.reconcileOnStart(ctx)
		if len(swept) > 0 {
			w.mu.Lock()
			w.queue = append(w.queue, swept...)
			w.mu.Unlock()
			w.wakeUp()
		}
		return nil
	}

	lifeCtx, cancel := context.WithCancel(ctx)
	w.mu.Lock()
	w.lifeCtx = lifeCtx
	w.lifeCancel = cancel
	w.stopping = false
	w.schedulerDone = make(chan struct{})
	done := w.schedulerDone
	w.started = true
	w.mu.Unlock()

	swept := w.reconcileOnStart(ctx)
	if len(swept) > 0 {
		w.mu.Lock()
		w.queue = append(w.queue, swept...)
		w.mu.Unlock()
	}
	go w.schedulerLoop(lifeCtx, done)
	return nil
}

// Stop cancels pollers + scheduler, then stops the engine. Idempotent.
func (w *Worker) Stop(ctx context.Context) error {
	w.startMu.Lock()
	defer w.startMu.Unlock()

	w.mu.Lock()
	w.stopping = true
	cancelLife := w.lifeCancel
	done := w.schedulerDone
	pollCancels := make([]context.CancelFunc, 0, len(w.pollCancels))
	for _, e := range w.pollCancels {
		pollCancels = append(pollCancels, e.cancel)
	}
	w.mu.Unlock()

	w.wakeUp()
	for _, c := range pollCancels {
		c()
	}
	if cancelLife != nil {
		cancelLife()
	}
	if done != nil {
		select {
		case <-done:
		case <-ctx.Done():
		}
	}
	// A library migration outlives the scheduler in its own goroutine:
	// cancel it and wait (bounded by ctx) so the DB is never closed
	// under an in-flight copy and a replacement process cannot race
	// the same plan file.
	w.migrationMu.Lock()
	migCancel := w.migrationCancel
	migDone := w.migrationDone
	w.migrationMu.Unlock()
	if migCancel != nil {
		migCancel()
	}
	if migDone != nil {
		select {
		case <-migDone:
		case <-ctx.Done():
		}
	}
	w.mu.Lock()
	w.started = false
	w.pollCancels = map[int64]*pollEntry{}
	w.active = map[int64]bool{}
	w.mu.Unlock()
	if w.engine != nil && w.engine.Running() {
		return w.engine.Stop(ctx)
	}
	return nil
}

// EnsureClientStarted lazily starts the engine and applies limits.
func (w *Worker) EnsureClientStarted(ctx context.Context) error {
	if w.engine.Running() {
		return nil
	}
	if err := w.engine.Start(ctx); err != nil {
		return err
	}
	w.applyLimitsLive(ctx)
	return nil
}

func (w *Worker) reconcileOnStart(ctx context.Context) []int64 {
	w.mu.Lock()
	skipQueued := map[int64]bool{}
	for id := range w.deferred {
		skipQueued[id] = true
	}
	for id := range w.retryWaiting {
		skipQueued[id] = true
	}
	for _, id := range w.queue {
		skipQueued[id] = true
	}
	skipActive := map[int64]bool{}
	for id := range w.pollCancels {
		skipActive[id] = true
	}
	// Jobs claimed by this incarnation whose poller has not
	// registered yet are mid-start, not orphans: demoting them
	// would let a second tryStart claim and duplicate the engine
	// download.
	for id := range w.startingIDs {
		skipActive[id] = true
	}
	w.mu.Unlock()

	jobs, err := w.queries.ListQueuedAndActiveJobs(ctx)
	if err != nil {
		w.logger().Warn("failed to reconcile jobs on worker start", "error", err)
		return nil
	}
	var ids []int64
	for _, job := range jobs {
		switch job.Status {
		case "active":
			if !skipActive[job.ID] {
				if err := w.queries.DemoteActiveJob(ctx, job.ID); err == nil {
					ids = append(ids, job.ID)
				}
			}
		case "queued":
			if !skipQueued[job.ID] {
				ids = append(ids, job.ID)
			}
		}
	}
	return ids
}

// ---- snapshots / subscribers ----------------------------------------------

const subscriberQueueMaxSize = SubscriberQueueMaxSize

// Snapshot builds the current DownloadJobOut-shaped snapshot list.
func (w *Worker) Snapshot(ctx context.Context) ([]JobSnapshot, error) {
	rows, err := w.queries.ListDownloadJobsWithLabels(ctx, 0)
	if err != nil {
		return nil, err
	}
	positions := QueuePositions(rows)
	out := make([]JobSnapshot, 0, len(rows))
	for _, r := range rows {
		out = append(out, jobSnapshotFrom(r, positions))
	}
	return out, nil
}

// InitialSnapshot registers a subscriber and builds the initial
// snapshot under the broadcast lock, so no broadcast can slip a
// stale snapshot into the queue between subscribe and snapshot.
func (w *Worker) InitialSnapshot(ctx context.Context) (*Subscriber, []JobSnapshot, error) {
	w.broadcastMu.Lock()
	defer w.broadcastMu.Unlock()
	sub := w.Subscribe()
	snap, err := w.Snapshot(ctx)
	return sub, snap, err
}

// Subscribe registers a snapshot subscriber (bounded queue).
func (w *Worker) Subscribe() *Subscriber {
	sub := &Subscriber{
		Ch:      make(chan []JobSnapshot, subscriberQueueMaxSize),
		Dropped: make(chan struct{}),
	}
	w.mu.Lock()
	w.subscribers[sub] = true
	w.mu.Unlock()
	return sub
}

// Unsubscribe removes a subscriber.
func (w *Worker) Unsubscribe(sub *Subscriber) {
	w.mu.Lock()
	delete(w.subscribers, sub)
	w.mu.Unlock()
}

func (w *Worker) dropSubscriber(sub *Subscriber) {
	w.mu.Lock()
	if _, ok := w.subscribers[sub]; ok {
		delete(w.subscribers, sub)
		close(sub.Dropped)
	}
	w.mu.Unlock()
	w.logger().Warn("dropping slow downloads subscriber (queue full)")
}

// Broadcast delivers the current snapshot to every subscriber; slow
// subscribers (full bounded queue) are dropped. Snapshot build and
// delivery are serialized so concurrent broadcasts cannot deliver a
// stale snapshot after a fresher one.
func (w *Worker) Broadcast(ctx context.Context) {
	w.broadcastMu.Lock()
	defer w.broadcastMu.Unlock()
	w.mu.Lock()
	if len(w.subscribers) == 0 {
		w.mu.Unlock()
		return
	}
	subs := make([]*Subscriber, 0, len(w.subscribers))
	for s := range w.subscribers {
		subs = append(subs, s)
	}
	w.mu.Unlock()

	snap, err := w.Snapshot(ctx)
	if err != nil {
		w.logger().Warn("failed to build snapshot for broadcast", "error", err)
		return
	}
	w.deliverSnapshot(subs, snap)
}

// BroadcastSnapshot delivers a prebuilt snapshot under the same ordering lock.
func (w *Worker) BroadcastSnapshot(snap []JobSnapshot) {
	w.broadcastMu.Lock()
	defer w.broadcastMu.Unlock()
	w.mu.Lock()
	subs := make([]*Subscriber, 0, len(w.subscribers))
	for s := range w.subscribers {
		subs = append(subs, s)
	}
	w.mu.Unlock()
	w.deliverSnapshot(subs, snap)
}

func (w *Worker) deliverSnapshot(subs []*Subscriber, snap []JobSnapshot) {
	for _, sub := range subs {
		select {
		case sub.Ch <- snap:
		default:
			w.dropSubscriber(sub)
		}
	}
}

func (w *Worker) jobOut(ctx context.Context, jobID int64) (JobSnapshot, error) {
	snap, err := w.Snapshot(ctx)
	if err != nil {
		return JobSnapshot{}, err
	}
	for _, j := range snap {
		if j.ID == jobID {
			return j, nil
		}
	}
	return JobSnapshot{}, &JobNotFound{msg: fmt.Sprintf("Download job %d not found", jobID)}
}

// JobOut returns one job's snapshot shape (API seam).
func (w *Worker) JobOut(ctx context.Context, jobID int64) (JobSnapshot, error) {
	return w.jobOut(ctx, jobID)
}

// ---- enqueue ---------------------------------------------------------------

func (w *Worker) requeueDeferredLocked() {
	if len(w.deferred) == 0 {
		return
	}
	ids := make([]int64, 0, len(w.deferred))
	for id := range w.deferred {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	w.queue = append(w.queue, ids...)
	w.deferred = map[int64]bool{}
}

func (w *Worker) promoteDueRetries(ctx context.Context) {
	rows, err := w.queries.ListQueuedJobsRetryInfo(ctx)
	if err != nil {
		w.logger().Debug("failed to promote due retries", "error", err)
		return
	}
	now := w.now()
	w.mu.Lock()
	defer w.mu.Unlock()
	already := map[int64]bool{}
	for _, id := range w.queue {
		already[id] = true
	}
	// Drop stale parked ids whose rows are no longer queued-with-retry.
	rowIDs := map[int64]bool{}
	for _, r := range rows {
		rowIDs[r.ID] = true
	}
	for id := range w.retryWaiting {
		if !rowIDs[id] {
			// retry_at cleared or row changed: re-check via queue
			// membership below; if not queued either, drop the park.
			// (Rows in rows map carry current retry_at; absent IDs are
			// not queued at all.)
			delete(w.retryWaiting, id)
		}
	}
	for _, r := range rows {
		if r.RetryAt.Valid && r.RetryAt.Time.After(now) {
			continue
		}
		if w.deferred[r.ID] || already[r.ID] {
			delete(w.retryWaiting, r.ID)
			continue
		}
		w.queue = append(w.queue, r.ID)
		already[r.ID] = true
		delete(w.retryWaiting, r.ID)
	}
}

func (w *Worker) nextRetryTimeout(ctx context.Context) *time.Duration {
	rows, err := w.queries.ListQueuedJobsRetryInfo(ctx)
	if err != nil {
		w.logger().Debug("failed to compute next retry wakeup", "error", err)
		return nil
	}
	var earliest *time.Time
	for _, r := range rows {
		if !r.RetryAt.Valid {
			continue
		}
		t := r.RetryAt.Time
		if earliest == nil || t.Before(*earliest) {
			earliest = &t
		}
	}
	if earliest == nil {
		return nil
	}
	remaining := earliest.Sub(w.now())
	if remaining <= 0 {
		return nil
	}
	return &remaining
}

// Enqueue schedules jobs (starting the scheduler if needed), re-checks
// battery-parked jobs, promotes due retries, and broadcasts.
func (w *Worker) Enqueue(ctx context.Context, jobIDs []int64) error {
	if err := w.Start(ctx); err != nil {
		return err
	}
	w.promoteDueRetries(ctx)
	w.mu.Lock()
	w.requeueDeferredLocked()
	w.queue = append(w.queue, jobIDs...)
	w.mu.Unlock()
	w.wakeUp()
	w.Broadcast(ctx)
	return nil
}

// ScheduleJobIDsSync is the synchronous enqueue for completion hooks.
func (w *Worker) ScheduleJobIDsSync(ctx context.Context, jobIDs []int64) {
	if len(jobIDs) == 0 {
		return
	}
	w.promoteDueRetries(ctx)
	w.mu.Lock()
	w.requeueDeferredLocked()
	w.queue = append(w.queue, jobIDs...)
	w.mu.Unlock()
	w.wakeUp()
	w.Broadcast(ctx)
}

// ---- scheduler -------------------------------------------------------------

func (w *Worker) popNextJobID(ctx context.Context) (int64, bool) {
	w.mu.Lock()
	drained := w.queue
	w.queue = nil
	if len(drained) > 0 {
		// Counted as starting atomically with the dequeue so a
		// concurrent poll-exit idle check cannot stop the engine
		// between pop and tryStart's active mark.
		w.starting++
	}
	w.mu.Unlock()
	if len(drained) == 0 {
		return 0, false
	}
	// Unique, order-preserving.
	seen := map[int64]bool{}
	unique := []int64{}
	for _, id := range drained {
		if !seen[id] {
			seen[id] = true
			unique = append(unique, id)
		}
	}
	type info struct {
		priority int64
		created  time.Time
		has      bool
	}
	infos := map[int64]info{}
	for _, id := range unique {
		job, err := w.queries.GetDownloadJob(ctx, id)
		if err == nil {
			infos[id] = info{priority: job.Priority, created: job.CreatedAt, has: true}
		}
	}
	var best int64
	found := false
	for _, id := range unique {
		inf, ok := infos[id]
		if !ok {
			continue
		}
		if !found || inf.priority > infos[best].priority ||
			(inf.priority == infos[best].priority && inf.created.Before(infos[best].created)) ||
			(inf.priority == infos[best].priority && inf.created.Equal(infos[best].created) && id < best) {
			best = id
			found = true
		}
	}
	if !found {
		best = unique[0]
	}
	w.mu.Lock()
	for _, id := range unique {
		if id != best {
			w.queue = append(w.queue, id)
		}
	}
	if w.startingIDs == nil {
		w.startingIDs = map[int64]int{}
	}
	w.startingIDs[best]++
	w.mu.Unlock()
	return best, true
}

func (w *Worker) schedulerLoop(ctx context.Context, done chan struct{}) {
	defer close(done)
	for {
		w.iterations.Add(1)
		// Drain wake (edge-triggered semantics via buffered chan clear).
		select {
		case <-w.wake:
		default:
		}
		w.promoteDueRetries(ctx)
		for {
			w.mu.Lock()
			stopping := w.stopping
			activeCount := len(w.active)
			queueLen := len(w.queue)
			w.mu.Unlock()
			limits := w.GetLimits()
			if stopping || limits.QueuePaused || activeCount >= int(limits.MaxConcurrentDownloads) || queueLen == 0 {
				break
			}
			jobID, ok := w.popNextJobID(ctx)
			if !ok {
				break
			}
			started, err := w.tryStart(ctx, jobID)
			w.mu.Lock()
			w.starting--
			if !started {
				// No poller will register for this attempt; release
				// this attempt's starting guard refcount (spawnPoll
				// releases it on the started path once the poller
				// is registered).
				if n := w.startingIDs[jobID]; n > 1 {
					w.startingIDs[jobID] = n - 1
				} else {
					delete(w.startingIDs, jobID)
				}
			}
			w.mu.Unlock()
			if err != nil {
				w.logger().Warn("failed to start job", "job_id", jobID, "error", err)
				if ferr := w.failJob(ctx, jobID, startFailureMessage(err, ""), err); ferr != nil {
					w.logger().Warn("failed to mark job error", "job_id", jobID, "error", ferr)
				}
				started = false
			}
			if started {
				w.spawnPoll(jobID)
			}
		}
		w.mu.Lock()
		stopping := w.stopping
		w.mu.Unlock()
		if stopping {
			return
		}
		w.maybeStopWhenIdle(ctx)
		var timer *time.Timer
		var timeoutCh <-chan time.Time
		if !w.GetLimits().QueuePaused {
			if timeout := w.nextRetryTimeout(ctx); timeout != nil {
				timer = time.NewTimer(*timeout)
				timeoutCh = timer.C
			}
		}
		select {
		case <-ctx.Done():
			if timer != nil {
				timer.Stop()
			}
			return
		case <-w.wake:
			if timer != nil {
				timer.Stop()
			}
		case <-timeoutCh:
		}
	}
}

func (w *Worker) isIdleLocked() bool {
	return len(w.queue) == 0 && len(w.active) == 0 && w.starting == 0
}

func (w *Worker) maybeStopWhenIdle(ctx context.Context) {
	w.mu.Lock()
	idle := w.isIdleLocked() && !w.stopping
	w.mu.Unlock()
	if !idle {
		return
	}
	if w.engine != nil && w.engine.Running() {
		if err := w.engine.Stop(ctx); err != nil {
			w.logger().Warn("failed to stop aria2 when idle", "error", err)
		}
	}
}

func (w *Worker) batteryLowNow() bool {
	if !w.cfg.PauseOnLowBattery {
		return false
	}
	capacity, discharging := w.opts.BatteryReader()
	return BatteryIsLow(capacity, discharging)
}
