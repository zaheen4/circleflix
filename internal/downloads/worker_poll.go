package downloads

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/zaheen4/circleflix/internal/db/sqlc"
	"github.com/zaheen4/circleflix/internal/scraper"
)

// spawnPoll registers and starts a per-job poll goroutine. An existing
// registration is reused (Python poller-reuse semantics): pause/cancel
// never cancel the poller, which exits on its next tick when the job
// leaves active state.
func (w *Worker) spawnPoll(jobID int64) {
	w.mu.Lock()
	// The poller registration (or its pre-existing reuse) is what
	// protects this job from reconcile demotion, so this attempt's
	// starting-guard refcount is released here — atomically with
	// registration — never between tryStart returning and it.
	if n := w.startingIDs[jobID]; n > 1 {
		w.startingIDs[jobID] = n - 1
	} else {
		delete(w.startingIDs, jobID)
	}
	if w.lifeCtx == nil {
		w.mu.Unlock()
		return
	}
	if _, ok := w.pollCancels[jobID]; ok {
		w.mu.Unlock()
		return
	}
	w.pollSeq++
	gen := w.pollSeq
	pollCtx, cancel := context.WithCancel(w.lifeCtx)
	w.pollCancels[jobID] = &pollEntry{cancel: cancel, gen: gen}
	w.active[jobID] = true
	w.mu.Unlock()
	go w.pollLoop(pollCtx, jobID, gen)
}

// tryStart mirrors worker._try_start. Returns (started, error) where a
// non-nil error means the scheduler should fail the job with the start
// failure message (addUri/engine-start failures inside are already
// routed through failJob and return (false, nil) like Python).
func (w *Worker) tryStart(ctx context.Context, jobID int64) (bool, error) {
	// Serialize starts: a second concurrent tryStart for the same
	// job re-reads status only after the first has activated (or
	// adopted/failed) it, so it cannot duplicate the engine start.
	w.tryStartMu.Lock()
	defer w.tryStartMu.Unlock()
	job, err := w.queries.GetDownloadJob(ctx, jobID)
	if err != nil {
		return false, nil // missing/gone: discard like Python
	}
	if job.Status != "queued" {
		return false, nil
	}
	limits := w.GetLimits()
	if limits.QueuePaused {
		w.mu.Lock()
		w.queue = append(w.queue, jobID)
		w.mu.Unlock()
		return false, nil
	}
	var episode *sqlc.Episode
	if job.EpisodeID.Valid {
		if ep, err := w.queries.GetEpisode(ctx, job.EpisodeID.Int64); err == nil {
			episode = &ep
		}
	}
	// Defense in depth: a queued job whose episode was superseded
	// (merge race, or a retry queued before the RetryJob guard)
	// must never start — starting it flips the hidden copy back
	// to a visible downloading/downloading state.
	if episode != nil && episode.Status == "superseded" {
		w.failJobLogged(ctx, jobID, "Superseded copy; not downloading.", nil)
		w.maybeStopWhenIdle(ctx)
		return false, nil
	}
	urlStr := job.Url
	destPath := job.DestPath
	// Python: needed is episode.size_bytes when the episode row exists
	// (None skips the check); job.total_bytes only when there is no episode.
	var needed *int64
	if episode != nil {
		if episode.SizeBytes.Valid {
			needed = &episode.SizeBytes.Int64
		}
	} else if job.TotalBytes.Valid {
		needed = &job.TotalBytes.Int64
	}
	episodeID := job.EpisodeID
	existingGID := job.Aria2Gid
	retryAt := job.RetryAt

	if retryAt.Valid && retryAt.Time.After(w.now()) {
		w.mu.Lock()
		w.retryWaiting[jobID] = true
		w.mu.Unlock()
		return false, nil
	}
	w.mu.Lock()
	delete(w.retryWaiting, jobID)
	w.mu.Unlock()

	if w.batteryLowNow() {
		w.mu.Lock()
		w.deferred[jobID] = true
		w.mu.Unlock()
		return false, nil
	}

	// Adoption: the destination file already exists complete (e.g.
	// the title was removed without deleting files and re-added, or
	// the file was placed manually). The filename check is inherent
	// — destPath's leaf is the episode filename (DestPathFor) — and
	// when the expected size is known it must match exactly. An
	// aria2 control file means a partial transfer: never adopt.
	if size, ok := adoptableFile(destPath, needed); ok {
		if err := w.withTx(ctx, func(q *sqlc.Queries) error {
			if episodeID.Valid && episode != nil {
				if err := q.SetEpisodeStatus(ctx, sqlc.SetEpisodeStatusParams{Status: "downloaded", ID: episodeID.Int64}); err != nil {
					return err
				}
			}
			return q.CompleteJob(ctx, sqlc.CompleteJobParams{BytesDownloaded: size, ID: jobID})
		}); err != nil {
			return false, err
		}
		w.logger().Info("adopted existing library file for job", "job_id", jobID, "path", destPath, "bytes", size)
		func() {
			defer func() {
				if r := recover(); r != nil {
					w.logger().Warn("auto-next enqueue after adoption failed", "title_id", job.TitleID, "panic", r)
				}
			}()
			if id, err := w.MaybeEnqueueNext(ctx, job.TitleID); err == nil && id != nil {
				w.ScheduleJobIDsSync(ctx, []int64{*id})
			}
		}()
		var notifyTitle, notifyCode *string
		if episode != nil {
			notifyCode = EpisodeCodeFrom(nullInt64(episode.SeasonNumber), nullInt64(episode.Number))
		}
		if title, err := w.queries.GetTitle(ctx, job.TitleID); err == nil {
			name := title.Name
			notifyTitle = &name
		}
		w.dispatchNotify(notifyTitle, notifyCode)
		w.Broadcast(ctx)
		return false, nil
	}

	// Post-content links come from less-trusted upstream HTML and
	// historically reached aria2 unchecked: only CircleFTP hosts
	// may be fetched (SSRF into LAN services otherwise).
	if err := scraper.ValidateURL(job.Url); err != nil {
		w.failJobLogged(ctx, jobID, "Download link is not from CircleFTP; refusing to fetch it.", err)
		w.maybeStopWhenIdle(ctx)
		return false, nil
	}

	if _, err := w.checkFitsCommitted(ctx, needed); err != nil {
		var insufficient *InsufficientSpaceError
		if errors.As(err, &insufficient) {
			fresh, ferr := w.queries.GetDownloadJob(ctx, jobID)
			if ferr == nil && fresh.Status == "queued" {
				if err := w.queries.SetJobErrorAndPaused(ctx, sqlc.SetJobErrorAndPausedParams{
					Error: sql.NullString{String: insufficient.Error(), Valid: true}, ID: jobID,
				}); err != nil {
					return false, err
				}
			}
			w.Broadcast(ctx)
			return false, nil
		}
		return false, err
	}

	clientWasRunning := w.engine.Running()
	if err := w.EnsureClientStarted(ctx); err != nil {
		var unavail *Aria2Unavailable
		if errors.As(err, &unavail) {
			w.failJobLogged(ctx, jobID, err.Error(), err)
		} else {
			w.failJobLogged(ctx, jobID, startFailureMessage(err, "failed to start download engine"), err)
		}
		w.maybeStopWhenIdle(ctx)
		return false, nil
	}

	destDir := filepath.Dir(destPath)
	destName := filepath.Base(destPath)
	if err := os.MkdirAll(destDir, 0o755); err != nil {
		w.failJobLogged(ctx, jobID, startFailureMessage(err, ""), err)
		w.maybeStopWhenIdle(ctx)
		return false, nil
	}
	var gid string
	if existingGID.Valid && existingGID.String != "" && clientWasRunning {
		if err := w.engine.Unpause(ctx, existingGID.String); err == nil {
			gid = existingGID.String
		} else {
			w.logger().Warn("unpause of gid failed; starting fresh download", "job_id", jobID, "error", err)
		}
	}
	if gid == "" {
		newGID, err := w.engine.AddURI(ctx, urlStr, destDir, destName, map[string]string{
			"max-connection-per-server": fmt.Sprintf("%d", limits.ConnectionsPerFile),
		})
		if err != nil {
			w.failJobLogged(ctx, jobID, startFailureMessage(err, ""), err)
			w.maybeStopWhenIdle(ctx)
			return false, nil
		}
		gid = newGID
	}

	fresh, err := w.queries.GetDownloadJob(ctx, jobID)
	if err != nil {
		return false, nil
	}
	if fresh.Status != "queued" {
		if gid != "" {
			_ = w.engine.Remove(ctx, gid)
		}
		return false, nil
	}
	// Job activation + episode transition commit atomically.
	if err := w.withTx(ctx, func(q *sqlc.Queries) error {
		if err := q.SetJobActive(ctx, sqlc.SetJobActiveParams{
			Aria2Gid: sql.NullString{String: gid, Valid: true}, ID: jobID,
		}); err != nil {
			return err
		}
		if episodeID.Valid && episode != nil {
			return q.SetEpisodeStatus(ctx, sqlc.SetEpisodeStatusParams{Status: "downloading", ID: episodeID.Int64})
		}
		return nil
	}); err != nil {
		_ = w.engine.Remove(ctx, gid)
		return false, err
	}
	w.mu.Lock()
	w.active[jobID] = true
	w.mu.Unlock()
	w.Broadcast(ctx)
	return true, nil
}

// adoptableFile reports whether destPath already holds the complete
// file for a queued job and returns its size. Requirements: a
// regular non-empty file at the exact destination, no aria2 control
// file beside it, and an exact size match against a KNOWN expected
// size. Unknown expected size never adopts: filename+existence
// alone cannot distinguish a complete file from a truncated or
// placeholder copy, and adoption marks the job complete and
// cascades AutoNext.
func adoptableFile(destPath string, expectedSize *int64) (int64, bool) {
	if destPath == "" || expectedSize == nil || *expectedSize <= 0 {
		return 0, false
	}
	info, err := os.Stat(destPath)
	if err != nil || !info.Mode().IsRegular() || info.Size() <= 0 {
		return 0, false
	}
	if _, err := os.Stat(destPath + ".aria2"); err == nil {
		return 0, false
	}
	if info.Size() != *expectedSize {
		return 0, false
	}
	return info.Size(), true
}

// pollLoop mirrors worker._poll_job: ticker only while active; every
// per-poll fault (snapshot, DB get, status RPC, apply writes) counts
// toward the consecutive-failure limit; a recovered DB can still
// complete the job until the limit fails it.
func (w *Worker) pollLoop(ctx context.Context, jobID int64, gen uint64) {
	defer func() {
		w.mu.Lock()
		// Delete only this generation's registration: a respawned
		// poller for the same job must survive this defer.
		if entry, ok := w.pollCancels[jobID]; ok && entry.gen == gen {
			delete(w.pollCancels, jobID)
			delete(w.active, jobID)
		}
		stopping := w.stopping
		w.mu.Unlock()
		w.wakeUp()
		if !stopping {
			w.maybeStopWhenIdle(context.Background())
		}
	}()
	ticker := time.NewTicker(w.pollInt)
	defer ticker.Stop()
	failures := 0
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		terminal, err := w.pollOnce(ctx, jobID)
		if err != nil {
			failures++
			w.logger().Warn("poll failed for job", "job_id", jobID, "attempt", failures, "error", err)
			if failures >= pollFailureLimit {
				if ferr := w.failJob(ctx, jobID, fmt.Sprintf("download polling failed: %v", err), nil); ferr != nil {
					// Fail-marking itself failed: reset and keep
					// polling so a recovered DB can still finish it.
					failures = 0
					continue
				}
				return
			}
			continue
		}
		failures = 0
		if terminal {
			return
		}
	}
}

// pollOnce performs one poll tick including the before/after snapshot
// projection gate. Any error propagates to the failure counter.
func (w *Worker) pollOnce(ctx context.Context, jobID int64) (bool, error) {
	beforeSnap, err := w.Snapshot(ctx)
	if err != nil {
		return false, err
	}
	before := snapshotProjection(beforeSnap)

	job, err := w.queries.GetDownloadJob(ctx, jobID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return true, nil
		}
		return false, err
	}
	if job.Status != "active" {
		return true, nil
	}
	if !job.Aria2Gid.Valid || job.Aria2Gid.String == "" {
		return true, nil
	}
	st, err := w.engine.Status(ctx, job.Aria2Gid.String)
	if err != nil {
		return false, err
	}
	terminal, err := w.applyStatus(ctx, jobID, st)
	if err != nil {
		return false, err
	}
	afterSnap, err := w.Snapshot(ctx)
	if err != nil {
		return false, err
	}
	if snapshotProjection(afterSnap) != before {
		w.BroadcastSnapshot(afterSnap)
	}
	return terminal, nil
}

// applyStatus mirrors worker._apply_status. Returns (terminal, error):
// write failures propagate so the poller counts them and retries.
func (w *Worker) applyStatus(ctx context.Context, jobID int64, st StatusResult) (bool, error) {
	job, err := w.queries.GetDownloadJob(ctx, jobID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return true, nil
		}
		return false, err
	}
	if job.Status != "active" {
		return true, nil
	}
	completed := false
	var completedTitleID int64
	var notifyTitle *string
	var notifyCode *string

	switch st.Status {
	case "active", "waiting", "error", "":
		if err := w.queries.ApplyJobProgress(ctx, sqlc.ApplyJobProgressParams{
			BytesDownloaded: st.Completed, DownloadSpeedBps: st.DownloadSpeed, ID: jobID,
		}); err != nil {
			return false, err
		}
		if st.Total != nil {
			if err := w.queries.SetJobTotalBytes(ctx, sqlc.SetJobTotalBytesParams{
				TotalBytes: sql.NullInt64{Int64: *st.Total, Valid: true}, ID: jobID,
			}); err != nil {
				return false, err
			}
		}
		if st.Status == "error" {
			msg := "download failed"
			if st.Error != nil && *st.Error != "" {
				msg = *st.Error
			}
			if err := w.applyFailure(ctx, job, msg, st.ErrorCode, nil); err != nil {
				return false, err
			}
			return true, nil
		}
	case "paused":
		if err := w.queries.SetJobPaused(ctx, jobID); err != nil {
			return false, err
		}
		return true, nil
	case "complete":
		bytesDone := st.Completed
		var total *int64
		if st.Total != nil {
			total = st.Total
		} else if job.TotalBytes.Valid {
			total = &job.TotalBytes.Int64
		}
		if total != nil && bytesDone == 0 {
			bytesDone = *total
		}
		var ep *sqlc.Episode
		if job.EpisodeID.Valid {
			if e, err := w.queries.GetEpisode(ctx, job.EpisodeID.Int64); err == nil {
				ep = &e
				notifyCode = EpisodeCodeFrom(nullInt64(e.SeasonNumber), nullInt64(e.Number))
			}
		}
		// Episode transition + completion commit atomically; the
		// terminal job write is inside the same transaction.
		if err := w.withTx(ctx, func(q *sqlc.Queries) error {
			if st.Total != nil {
				if err := q.SetJobTotalBytes(ctx, sqlc.SetJobTotalBytesParams{
					TotalBytes: sql.NullInt64{Int64: *st.Total, Valid: true}, ID: jobID,
				}); err != nil {
					return err
				}
			}
			if ep != nil {
				// Never resurrect a superseded copy: if the row was
				// hidden as a non-primary duplicate while this job
				// ran, completion must not flip it back to
				// downloaded over the chosen primary. Re-read
				// inside the tx so a concurrent make-primary wins.
				cur, gerr := q.GetEpisode(ctx, ep.ID)
				if gerr != nil {
					return gerr
				}
				if cur.Status != "superseded" {
					if err := q.SetEpisodeStatus(ctx, sqlc.SetEpisodeStatusParams{Status: "downloaded", ID: ep.ID}); err != nil {
						return err
					}
				}
			}
			return q.CompleteJob(ctx, sqlc.CompleteJobParams{BytesDownloaded: bytesDone, ID: jobID})
		}); err != nil {
			return false, err
		}
		completedTitleID = job.TitleID
		if title, err := w.queries.GetTitle(ctx, job.TitleID); err == nil {
			name := title.Name
			notifyTitle = &name
		}
		completed = true
	case "removed":
		if err := w.applyFailure(ctx, job, "download removed", nil, nil); err != nil {
			return false, err
		}
		return true, nil
	default:
		if err := w.queries.ApplyJobProgress(ctx, sqlc.ApplyJobProgressParams{
			BytesDownloaded: st.Completed, DownloadSpeedBps: st.DownloadSpeed, ID: jobID,
		}); err != nil {
			return false, err
		}
		if st.Total != nil {
			if err := w.queries.SetJobTotalBytes(ctx, sqlc.SetJobTotalBytesParams{
				TotalBytes: sql.NullInt64{Int64: *st.Total, Valid: true}, ID: jobID,
			}); err != nil {
				return false, err
			}
		}
	}

	if completed {
		func() {
			defer func() {
				if r := recover(); r != nil {
					w.logger().Warn("auto-next enqueue after completion failed", "title_id", completedTitleID, "panic", r)
				}
			}()
			if id, err := w.MaybeEnqueueNext(ctx, completedTitleID); err == nil && id != nil {
				w.ScheduleJobIDsSync(ctx, []int64{*id})
			} else if err != nil {
				w.logger().Warn("auto-next enqueue after completion failed", "title_id", completedTitleID, "error", err)
			}
		}()
		w.dispatchNotify(notifyTitle, notifyCode)
	}
	return completed, nil
}

func nullInt64(v sql.NullInt64) *int64 {
	if !v.Valid {
		return nil
	}
	return &v.Int64
}

// dispatchNotify runs the completion sink bounded (semaphore) and
// recovered, off the poll loop; failures never affect completion.
func (w *Worker) dispatchNotify(titleName, episodeCode *string) {
	if w.opts.Notify == nil {
		return
	}
	select {
	case w.notifySem <- struct{}{}:
	default:
		w.logger().Warn("download-complete notification dropped (dispatch saturated)")
		return
	}
	fn := w.opts.Notify
	go func() {
		defer func() {
			<-w.notifySem
			if r := recover(); r != nil {
				w.logger().Warn("download-complete notification panicked", "panic", r)
			}
		}()
		fn(titleName, episodeCode)
	}()
}

// applyFailure mirrors worker._apply_failure: episode return to
// available and the job failure write commit atomically.
func (w *Worker) applyFailure(ctx context.Context, job sqlc.DownloadJob, message string, errorCode *int64, exc error) error {
	retryable := classifyFailure(message, errorCode, exc)
	attempts := job.Attempts
	isRetry := attempts < maxRetryAttempts && retryable
	var retryAt time.Time
	if isRetry {
		retryAt = w.now().Add(w.backoff[attempts])
	}
	err := w.withTx(ctx, func(q *sqlc.Queries) error {
		if job.EpisodeID.Valid {
			if ep, err := q.GetEpisode(ctx, job.EpisodeID.Int64); err == nil && ep.Status != "downloaded" && ep.Status != "superseded" {
				if err := q.SetEpisodeStatus(ctx, sqlc.SetEpisodeStatusParams{Status: "available", ID: ep.ID}); err != nil {
					return err
				}
			} else if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return err
			}
		}
		if isRetry {
			return q.FailJobRetryQueued(ctx, sqlc.FailJobRetryQueuedParams{
				Error:    sql.NullString{String: message, Valid: true},
				Attempts: attempts + 1,
				RetryAt:  sql.NullTime{Time: retryAt, Valid: true},
				ID:       job.ID,
			})
		}
		return q.FailJobTerminal(ctx, sqlc.FailJobTerminalParams{
			Error: sql.NullString{String: message, Valid: true}, ID: job.ID,
		})
	})
	if err != nil {
		return err
	}
	w.mu.Lock()
	if isRetry {
		w.retryWaiting[job.ID] = true
	} else {
		delete(w.retryWaiting, job.ID)
	}
	w.mu.Unlock()
	return nil
}

// failJobLogged fails a job and logs (never propagates) a marking failure.
func (w *Worker) failJobLogged(ctx context.Context, jobID int64, message string, exc error) {
	if err := w.failJob(ctx, jobID, message, exc); err != nil {
		w.logger().Warn("failed to mark job error", "job_id", jobID, "error", err)
	}
}

// failJob mirrors worker._fail_job; a missing job is a no-op success.
func (w *Worker) failJob(ctx context.Context, jobID int64, message string, exc error) error {
	job, err := w.queries.GetDownloadJob(ctx, jobID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := w.applyFailure(ctx, job, message, nil, exc); err != nil {
		return err
	}
	w.wakeUp()
	w.Broadcast(ctx)
	return nil
}
