package downloads

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"

	"github.com/zaheen4/circleflix/internal/db/sqlc"
)

// PauseJob mirrors worker.pause_job.
func (w *Worker) PauseJob(ctx context.Context, jobID int64) (JobSnapshot, error) {
	job, err := w.queries.GetDownloadJob(ctx, jobID)
	if errors.Is(err, sql.ErrNoRows) {
		return JobSnapshot{}, &JobNotFound{msg: fmt.Sprintf("Download job %d not found", jobID)}
	}
	if err != nil {
		return JobSnapshot{}, err
	}
	if job.Status == "complete" || job.Status == "error" {
		return JobSnapshot{}, &InvalidJobState{msg: fmt.Sprintf("cannot pause a job in status %s", job.Status)}
	}
	gid := job.Aria2Gid
	if gid.Valid && gid.String != "" && w.engine.Running() {
		if err := w.engine.Pause(ctx, gid.String); err != nil {
			w.logger().Debug("aria2 pause failed for job", "job_id", jobID, "error", err)
		}
	}
	fresh, err := w.queries.GetDownloadJob(ctx, jobID)
	if err != nil {
		return JobSnapshot{}, err
	}
	if fresh.Status == "queued" || fresh.Status == "active" {
		if err := w.queries.SetJobPaused(ctx, jobID); err != nil {
			return JobSnapshot{}, err
		}
	}
	w.discardJobState(jobID)
	out, err := w.jobOut(ctx, jobID)
	if err != nil {
		return JobSnapshot{}, err
	}
	w.Broadcast(ctx)
	return out, nil
}

// discardJobState mirrors Python's set discards on pause/cancel: the
// poll goroutine is not cancelled; it exits on its next tick when it
// observes the non-active status, and resume reuses its registration.
func (w *Worker) discardJobState(jobID int64) {
	w.mu.Lock()
	delete(w.deferred, jobID)
	delete(w.retryWaiting, jobID)
	delete(w.active, jobID)
	w.mu.Unlock()
}

// ResumeJob mirrors worker.resume_job (fast path for live gids,
// scheduler fallthrough otherwise).
func (w *Worker) ResumeJob(ctx context.Context, jobID int64) (JobSnapshot, error) {
	job, err := w.queries.GetDownloadJob(ctx, jobID)
	if errors.Is(err, sql.ErrNoRows) {
		return JobSnapshot{}, &JobNotFound{msg: fmt.Sprintf("Download job %d not found", jobID)}
	}
	if err != nil {
		return JobSnapshot{}, err
	}
	status := job.Status
	if status == "complete" || status == "error" {
		return JobSnapshot{}, &InvalidJobState{msg: fmt.Sprintf("cannot resume a job in status %s", status)}
	}
	gid := job.Aria2Gid
	episodeID := job.EpisodeID

	if status == "active" {
		w.mu.Lock()
		_, polling := w.pollCancels[jobID]
		w.mu.Unlock()
		if polling {
			return w.jobOut(ctx, jobID)
		}
		if err := w.queries.DemoteActiveJob(ctx, jobID); err != nil {
			return JobSnapshot{}, err
		}
		w.mu.Lock()
		delete(w.active, jobID)
		w.mu.Unlock()
		if err := w.Enqueue(ctx, []int64{jobID}); err != nil {
			return JobSnapshot{}, err
		}
		return w.jobOut(ctx, jobID)
	}
	if status == "queued" {
		if err := w.Enqueue(ctx, []int64{jobID}); err != nil {
			return JobSnapshot{}, err
		}
		return w.jobOut(ctx, jobID)
	}

	// Paused: fast path when the gid is live and a slot is free.
	// Serialize with the scheduler's tryStart under tryStartMu:
	// without it, a concurrent scheduler start could AddURI a
	// second gid for the same destination while this fast path
	// unpauses the original gid — two uncontrolled transfers
	// writing one file.
	w.tryStartMu.Lock()
	defer w.tryStartMu.Unlock()
	limits := w.GetLimits()
	w.mu.Lock()
	activeCount := len(w.active)
	w.mu.Unlock()
	if gid.Valid && gid.String != "" && w.engine.Running() && !w.batteryLowNow() &&
		!limits.QueuePaused && int64(activeCount) < limits.MaxConcurrentDownloads {
		if err := w.engine.Unpause(ctx, gid.String); err == nil {
			if err := w.Start(ctx); err != nil {
				return JobSnapshot{}, err
			}
			fresh, err := w.queries.GetDownloadJob(ctx, jobID)
			if err != nil {
				return JobSnapshot{}, err
			}
			if fresh.Status == "paused" {
				var ep *sqlc.Episode
				if episodeID.Valid {
					if e, err := w.queries.GetEpisode(ctx, episodeID.Int64); err == nil && e.Status != "downloaded" {
						ep = &e
					}
				}
				if err := w.withTx(ctx, func(q *sqlc.Queries) error {
					if err := q.SetJobActive(ctx, sqlc.SetJobActiveParams{Aria2Gid: sql.NullString{String: gid.String, Valid: true}, ID: jobID}); err != nil {
						return err
					}
					if ep != nil {
						return q.SetEpisodeStatus(ctx, sqlc.SetEpisodeStatusParams{Status: "downloading", ID: ep.ID})
					}
					return nil
				}); err != nil {
					return JobSnapshot{}, err
				}
			}
			out, err := w.jobOut(ctx, jobID)
			if err != nil {
				return JobSnapshot{}, err
			}
			if out.Status == "active" {
				w.mu.Lock()
				w.active[jobID] = true
				_, hasPoll := w.pollCancels[jobID]
				w.mu.Unlock()
				if !hasPoll {
					w.spawnPoll(jobID)
				}
				w.Broadcast(ctx)
			}
			return out, nil
		} else {
			w.logger().Warn("unpause failed; falling back to fresh start", "job_id", jobID, "error", err)
		}
	}

	if err := w.queries.SetJobQueuedClearError(ctx, jobID); err != nil {
		return JobSnapshot{}, err
	}
	if err := w.Enqueue(ctx, []int64{jobID}); err != nil {
		return JobSnapshot{}, err
	}
	return w.jobOut(ctx, jobID)
}

// CancelJob mirrors worker.cancel_job.
func (w *Worker) CancelJob(ctx context.Context, jobID int64) (JobSnapshot, error) {
	job, err := w.queries.GetDownloadJob(ctx, jobID)
	if errors.Is(err, sql.ErrNoRows) {
		return JobSnapshot{}, &JobNotFound{msg: fmt.Sprintf("Download job %d not found", jobID)}
	}
	if err != nil {
		return JobSnapshot{}, err
	}
	if job.Status == "complete" {
		return JobSnapshot{}, &InvalidJobState{msg: "cannot cancel a completed job"}
	}
	gid := job.Aria2Gid
	episodeID := job.EpisodeID
	if gid.Valid && gid.String != "" && w.engine.Running() {
		if err := w.engine.Remove(ctx, gid.String); err != nil {
			w.logger().Debug("aria2 remove failed for job", "job_id", jobID, "error", err)
		}
	}
	// Cancel is permanent deletion (the UI says the partial file will
	// be deleted): remove the partial destination and its aria2
	// control file. Paused/failed jobs keep theirs for resume.
	removePartialFile(job.DestPath)
	removePartialFile(job.DestPath + ".aria2")
	fresh, err := w.queries.GetDownloadJob(ctx, jobID)
	if err != nil {
		return JobSnapshot{}, err
	}
	if fresh.Status != "error" {
		var ep *sqlc.Episode
		if episodeID.Valid {
			if e, err := w.queries.GetEpisode(ctx, episodeID.Int64); err == nil {
				ep = &e
			}
		}
		if err := w.withTx(ctx, func(q *sqlc.Queries) error {
			if err := q.SetJobCancelled(ctx, jobID); err != nil {
				return err
			}
			if ep != nil && (ep.Status == "queued" || ep.Status == "downloading") {
				return q.SetEpisodeStatus(ctx, sqlc.SetEpisodeStatusParams{Status: "available", ID: ep.ID})
			}
			return nil
		}); err != nil {
			return JobSnapshot{}, err
		}
	}
	w.discardJobState(jobID)
	out, err := w.jobOut(ctx, jobID)
	if err != nil {
		return JobSnapshot{}, err
	}
	w.Broadcast(ctx)
	return out, nil
}

// removePartialFile deletes one partial-download file when it is a
// regular file or symlink (never a directory).
func removePartialFile(path string) {
	if path == "" {
		return
	}
	if info, err := os.Lstat(path); err == nil && !info.IsDir() {
		_ = os.Remove(path)
	}
}

// RetryJob mirrors worker.retry_job (same row reset).
func (w *Worker) RetryJob(ctx context.Context, jobID int64) (JobSnapshot, error) {
	job, err := w.queries.GetDownloadJob(ctx, jobID)
	if errors.Is(err, sql.ErrNoRows) {
		return JobSnapshot{}, &JobNotFound{msg: fmt.Sprintf("Download job %d not found", jobID)}
	}
	if err != nil {
		return JobSnapshot{}, err
	}
	if job.Status != "error" && job.Status != "paused" {
		return JobSnapshot{}, &InvalidJobState{msg: fmt.Sprintf("cannot retry a job in status %s; use retry after error/cancel", job.Status)}
	}
	gid := job.Aria2Gid
	episodeID := job.EpisodeID
	if gid.Valid && gid.String != "" && w.engine.Running() {
		if err := w.engine.Remove(ctx, gid.String); err != nil {
			w.logger().Debug("aria2 remove of old gid failed for job", "job_id", jobID, "error", err)
		}
	}
	superseded := false
	if err := w.withTx(ctx, func(q *sqlc.Queries) error {
		if episodeID.Valid {
			// Re-read inside the tx before requeueing: a merge may
			// have superseded this copy since the job was loaded
			// above. A superseded copy must never be requeued —
			// the worker would start it and resurrect the row.
			fresh, ferr := q.GetEpisode(ctx, episodeID.Int64)
			if ferr != nil {
				if errors.Is(ferr, sql.ErrNoRows) {
					return nil
				}
				return ferr
			}
			if fresh.Status == "superseded" {
				superseded = true
				return nil
			}
			if err := q.ResetJobForRetry(ctx, jobID); err != nil {
				return err
			}
			if fresh.SizeBytes.Valid {
				if err := q.SetJobTotalBytes(ctx, sqlc.SetJobTotalBytesParams{TotalBytes: fresh.SizeBytes, ID: jobID}); err != nil {
					return err
				}
			}
			if fresh.Status != "downloaded" {
				return q.SetEpisodeStatus(ctx, sqlc.SetEpisodeStatusParams{Status: "queued", ID: fresh.ID})
			}
			return nil
		}
		return q.ResetJobForRetry(ctx, jobID)
	}); err != nil {
		return JobSnapshot{}, err
	}
	w.mu.Lock()
	delete(w.retryWaiting, jobID)
	w.mu.Unlock()
	if superseded {
		// Never requeue a superseded copy; the job keeps its
		// error state and the snapshot reflects that.
		return w.jobOut(ctx, jobID)
	}
	if err := w.Enqueue(ctx, []int64{jobID}); err != nil {
		return JobSnapshot{}, err
	}
	return w.jobOut(ctx, jobID)
}

// PauseAll mirrors worker.pause_all.
func (w *Worker) PauseAll(ctx context.Context) (PauseAllResult, error) {
	w.setQueuePaused(true)
	active, err := w.queries.ListActiveJobs(ctx)
	if err != nil {
		return PauseAllResult{}, err
	}
	if len(active) > 0 && w.engine.Running() {
		rpcDone := false
		if err := w.engine.PauseAll(ctx); err == nil {
			rpcDone = true
		} else {
			w.logger().Debug("aria2 pauseAll failed; pausing per-job", "error", err)
		}
		if !rpcDone {
			for _, job := range active {
				if job.Aria2Gid.Valid && job.Aria2Gid.String != "" {
					if err := w.engine.Pause(ctx, job.Aria2Gid.String); err != nil {
						w.logger().Debug("aria2 pause failed for job", "job_id", job.ID, "error", err)
					}
				}
			}
		}
	}
	var paused int64
	for _, job := range active {
		fresh, err := w.queries.GetDownloadJob(ctx, job.ID)
		if err != nil {
			continue
		}
		if fresh.Status == "active" {
			if err := w.queries.SetJobPaused(ctx, job.ID); err == nil {
				paused++
			}
		}
	}
	w.mu.Lock()
	for _, job := range active {
		delete(w.active, job.ID)
		delete(w.deferred, job.ID)
	}
	w.mu.Unlock()
	w.wakeUp()
	w.Broadcast(ctx)
	return PauseAllResult{QueuePaused: true, Paused: paused}, nil
}

// ResumeAll mirrors worker.resume_all.
func (w *Worker) ResumeAll(ctx context.Context) (ResumeAllResult, error) {
	w.setQueuePaused(false)
	jobs, err := w.queries.ListPausedJobs(ctx)
	if err != nil {
		return ResumeAllResult{}, err
	}
	ids := make([]int64, 0, len(jobs))
	for _, job := range jobs {
		ids = append(ids, job.ID)
		if err := w.queries.SetJobQueuedClearError(ctx, job.ID); err != nil {
			return ResumeAllResult{}, err
		}
	}
	if err := w.Enqueue(ctx, ids); err != nil {
		return ResumeAllResult{}, err
	}
	return ResumeAllResult{QueuePaused: false, Resumed: int64(len(ids))}, nil
}

// MovePriority mirrors worker.move_priority.
func (w *Worker) MovePriority(ctx context.Context, jobID int64, direction string) (JobSnapshot, error) {
	if direction != "up" && direction != "down" {
		return JobSnapshot{}, &InvalidJobState{msg: fmt.Sprintf("unknown priority direction '%s'", direction)}
	}
	job, err := w.queries.GetDownloadJob(ctx, jobID)
	if errors.Is(err, sql.ErrNoRows) {
		return JobSnapshot{}, &JobNotFound{msg: fmt.Sprintf("Download job %d not found", jobID)}
	}
	if err != nil {
		return JobSnapshot{}, err
	}
	if job.Status != "queued" && job.Status != "paused" {
		return JobSnapshot{}, &InvalidJobState{msg: fmt.Sprintf("cannot reorder a job in status %s; only queued/paused jobs move", job.Status)}
	}
	ordered, err := w.queries.ListQueuedPausedJobs(ctx)
	if err != nil {
		return JobSnapshot{}, err
	}
	idx := -1
	for i, j := range ordered {
		if j.ID == jobID {
			idx = i
			break
		}
	}
	if idx >= 0 {
		neighbor := idx - 1
		if direction == "down" {
			neighbor = idx + 1
		}
		if neighbor >= 0 && neighbor < len(ordered) {
			ordered[idx], ordered[neighbor] = ordered[neighbor], ordered[idx]
			if err := w.renumberPriorities(ctx, ordered); err != nil {
				return JobSnapshot{}, err
			}
		}
	}
	w.wakeUp()
	out, err := w.jobOut(ctx, jobID)
	if err != nil {
		return JobSnapshot{}, err
	}
	w.Broadcast(ctx)
	return out, nil
}

// renumberPriorities rewrites priorities so ordered[0] is highest.
func (w *Worker) renumberPriorities(ctx context.Context, ordered []sqlc.DownloadJob) error {
	total := int64(len(ordered))
	return w.withTx(ctx, func(q *sqlc.Queries) error {
		for i, oj := range ordered {
			priority := (total - int64(i)) * 10
			if err := q.SetJobPriority(ctx, sqlc.SetJobPriorityParams{Priority: priority, ID: oj.ID}); err != nil {
				return err
			}
		}
		return nil
	})
}

// MoveToPosition moves a queued/paused job to a 1-based position in
// the unified queue (drag-to-reorder), renumbering in one transaction
// and broadcasting once — unlike MovePriority's adjacent swaps.
func (w *Worker) MoveToPosition(ctx context.Context, jobID int64, position int64) (JobSnapshot, error) {
	job, err := w.queries.GetDownloadJob(ctx, jobID)
	if errors.Is(err, sql.ErrNoRows) {
		return JobSnapshot{}, &JobNotFound{msg: fmt.Sprintf("Download job %d not found", jobID)}
	}
	if err != nil {
		return JobSnapshot{}, err
	}
	if job.Status != "queued" && job.Status != "paused" {
		return JobSnapshot{}, &InvalidJobState{msg: fmt.Sprintf("cannot reorder a job in status %s; only queued/paused jobs move", job.Status)}
	}
	ordered, err := w.queries.ListQueuedPausedJobs(ctx)
	if err != nil {
		return JobSnapshot{}, err
	}
	idx := -1
	for i, j := range ordered {
		if j.ID == jobID {
			idx = i
			break
		}
	}
	if idx >= 0 && position >= 1 {
		target := int(position - 1)
		if target >= len(ordered) {
			target = len(ordered) - 1
		}
		if target != idx {
			moved := ordered[idx]
			ordered = append(ordered[:idx], ordered[idx+1:]...)
			ordered = append(ordered, sqlc.DownloadJob{})
			copy(ordered[target+1:], ordered[target:])
			ordered[target] = moved
			if err := w.renumberPriorities(ctx, ordered); err != nil {
				return JobSnapshot{}, err
			}
		}
	}
	w.wakeUp()
	out, err := w.jobOut(ctx, jobID)
	if err != nil {
		return JobSnapshot{}, err
	}
	w.Broadcast(ctx)
	return out, nil
}

// ClearFinished mirrors the clear-finished endpoint logic.
func (w *Worker) ClearFinished(ctx context.Context, statuses []string) (int64, error) {
	requested := statuses
	if requested == nil {
		requested = []string{"complete", "error"}
	}
	var deleted int64
	for _, status := range requested {
		if status != "complete" && status != "error" {
			continue
		}
		n, err := w.queries.DeleteDownloadJobsByStatus(ctx, status)
		if err != nil {
			return deleted, err
		}
		deleted += n
	}
	w.Broadcast(ctx)
	return deleted, nil
}
