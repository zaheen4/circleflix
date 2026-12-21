package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/zaheen4/circleflix/internal/downloads"
)

// DownloadCreateOut mirrors schemas.DownloadCreateOut.
type DownloadCreateOut struct {
	Jobs           []DownloadJobOut `json:"jobs"`
	EstimatedBytes *int64           `json:"estimated_bytes"`
	FreeBytes      int64            `json:"free_bytes"`
}

// DownloadLimitsOut mirrors schemas.DownloadLimitsOut.
type DownloadLimitsOut struct {
	MaxOverallDownloadLimitKBPS int64 `json:"max_overall_download_limit_kbps"`
	MaxConcurrentDownloads      int64 `json:"max_concurrent_downloads"`
	ConnectionsPerFile          int64 `json:"connections_per_file"`
	QueuePaused                 bool  `json:"queue_paused"`
}

// ClearFinishedOut mirrors schemas.ClearFinishedOut.
type ClearFinishedOut struct {
	Deleted int64 `json:"deleted"`
}

// PauseAllOut mirrors schemas.PauseAllOut.
type PauseAllOut struct {
	QueuePaused bool  `json:"queue_paused"`
	Paused      int64 `json:"paused"`
}

// ResumeAllOut mirrors schemas.ResumeAllOut.
type ResumeAllOut struct {
	QueuePaused bool  `json:"queue_paused"`
	Resumed     int64 `json:"resumed"`
}

func snapshotToOut(snap downloads.JobSnapshot) DownloadJobOut {
	var retryAt *dateTime
	if snap.RetryAt != nil {
		d := dateTime{snap.RetryAt.Time}
		retryAt = &d
	}
	return DownloadJobOut{
		ID:               snap.ID,
		EpisodeID:        snap.EpisodeID,
		TitleID:          snap.TitleID,
		Status:           snap.Status,
		DestPath:         snap.DestPath,
		BytesDownloaded:  snap.BytesDownloaded,
		TotalBytes:       snap.TotalBytes,
		DownloadSpeedBPS: snap.DownloadSpeedBPS,
		Error:            snap.Error,
		Priority:         snap.Priority,
		QueuePosition:    snap.QueuePosition,
		Attempts:         snap.Attempts,
		RetryAt:          retryAt,
		CreatedAt:        dateTime{snap.CreatedAt.Time},
		UpdatedAt:        dateTime{snap.UpdatedAt.Time},
		TitleName:        snap.TitleName,
		EpisodeCode:      snap.EpisodeCode,
		EpisodeName:      snap.EpisodeName,
		ThumbRelpath:     snap.ThumbRelpath,
	}
}

func workerErr(s *Server, err error, what string) error {
	var notFound *downloads.JobNotFound
	if errors.As(err, &notFound) {
		return errNotFound(err.Error())
	}
	var invalid *downloads.InvalidJobState
	if errors.As(err, &invalid) {
		return httpErr(http.StatusConflict, err.Error())
	}
	return internalErr(s, what, err)
}

type createDownloadsInput struct {
	Body struct {
		EpisodeIDs []int64 `json:"episode_ids" doc:"Episode ids to download" minLength:"1"`
	}
}

type createDownloadsOutput struct {
	Body DownloadCreateOut
}

type jobIDInput struct {
	JobID int64 `path:"job_id"`
}

type jobOutput struct {
	Body DownloadJobOut
}

type priorityInput struct {
	JobID int64 `path:"job_id"`
	Body  struct {
		Direction string `json:"direction" doc:"up or down" enum:"up,down"`
	}
}

type limitsOutput struct {
	Body DownloadLimitsOut
}

type limitsPatchInput struct {
	Body struct {
		MaxOverallDownloadLimitKBPS *int64 `json:"max_overall_download_limit_kbps,omitempty" nullable:"true"`
		MaxConcurrentDownloads      *int64 `json:"max_concurrent_downloads,omitempty" nullable:"true"`
		ConnectionsPerFile          *int64 `json:"connections_per_file,omitempty" nullable:"true"`
	}
}

type clearFinishedInput struct {
	Body struct {
		Statuses *[]string `json:"statuses,omitempty" nullable:"true"`
	}
}

type clearFinishedOutput struct {
	Body ClearFinishedOut
}

type pauseAllOutput struct {
	Body PauseAllOut
}

type resumeAllOutput struct {
	Body ResumeAllOut
}

func limitsOut(l downloads.Limits) DownloadLimitsOut {
	return DownloadLimitsOut{
		MaxOverallDownloadLimitKBPS: l.MaxOverallDownloadLimitKBPS,
		MaxConcurrentDownloads:      l.MaxConcurrentDownloads,
		ConnectionsPerFile:          l.ConnectionsPerFile,
		QueuePaused:                 l.QueuePaused,
	}
}

var activeJobStatuses = map[string]bool{"queued": true, "active": true, "paused": true}
var skipEpisodeStatuses = map[string]bool{"downloaded": true, "queued": true, "downloading": true}

func registerDownloadsWrite(api huma.API, s *Server) {
	w := s.deps.Worker

	huma.Register(api, huma.Operation{
		OperationID:   "create_downloads_api_downloads_post",
		Method:        http.MethodPost,
		Path:          "/api/downloads",
		Summary:       "Create Downloads",
		Tags:          []string{"downloads"},
		DefaultStatus: http.StatusCreated,
	}, func(ctx context.Context, in *createDownloadsInput) (*createDownloadsOutput, error) {
		// Dedupe, keep order.
		seen := map[int64]bool{}
		ids := []int64{}
		for _, id := range in.Body.EpisodeIDs {
			if !seen[id] {
				seen[id] = true
				ids = append(ids, id)
			}
		}
		type elig struct {
			epID    int64
			titleID int64
		}
		episodes := []elig{}
		var sizes []*int64
		for _, id := range ids {
			ep, err := s.deps.Queries.GetEpisode(ctx, id)
			if errors.Is(err, sql.ErrNoRows) {
				return nil, errNotFound(fmt.Sprintf("Episode %d not found", id))
			}
			if err != nil {
				return nil, internalErr(s, "get episode for downloads", err)
			}
			if skipEpisodeStatuses[ep.Status] {
				continue
			}
			hasURL := ep.FileUrl.Valid && ep.FileUrl.String != ""
			hasName := ep.Filename.Valid && ep.Filename.String != ""
			if !hasURL && !hasName {
				continue
			}
			existing, err := s.deps.Queries.ListJobsForEpisode(ctx, sql.NullInt64{Int64: id, Valid: true})
			if err != nil {
				return nil, internalErr(s, "list episode jobs", err)
			}
			skip := false
			for _, j := range existing {
				if activeJobStatuses[j.Status] {
					skip = true
					break
				}
			}
			if skip {
				continue
			}
			episodes = append(episodes, elig{epID: id, titleID: ep.TitleID})
			if ep.SizeBytes.Valid {
				sz := ep.SizeBytes.Int64
				sizes = append(sizes, &sz)
			} else {
				sizes = append(sizes, nil)
			}
		}
		if msg := libraryUsableErr(s.deps.Config.LibraryPath); msg != "" {
			return nil, errUnprocessable(msg)
		}
		estimated := downloads.EstimateSize(sizes)
		// Enqueue is unconditional: oversize sets land queued and the
		// worker pauses each job that does not fit beyond the reserve,
		// so users can queue now and free space (delete watched files)
		// before resuming. Free bytes is still reported for the UI.
		free, err := w.FreeBytes("")
		if err != nil {
			return nil, internalErr(s, "free bytes", err)
		}
		if len(episodes) == 0 {
			return &createDownloadsOutput{Body: DownloadCreateOut{Jobs: []DownloadJobOut{}, EstimatedBytes: estimated, FreeBytes: free}}, nil
		}
		if err := w.EnsureClientStarted(ctx); err != nil {
			var unavail *downloads.Aria2Unavailable
			if errors.As(err, &unavail) {
				return nil, httpErr(http.StatusServiceUnavailable, err.Error())
			}
			return nil, internalErr(s, "start aria2", err)
		}
		jobIDs := []int64{}
		// Create via the shared path (fresh episode/title rows).
		for _, e := range episodes {
			ep, err := s.deps.Queries.GetEpisode(ctx, e.epID)
			if err != nil {
				return nil, internalErr(s, "reload episode", err)
			}
			title, err := s.deps.Queries.GetTitle(ctx, ep.TitleID)
			if err != nil {
				return nil, internalErr(s, "reload title", err)
			}
			job, err := w.CreateJob(ctx, title, ep)
			if err != nil {
				return nil, internalErr(s, "create download job", err)
			}
			jobIDs = append(jobIDs, job.ID)
		}
		snap, err := w.Snapshot(ctx)
		if err != nil {
			return nil, internalErr(s, "snapshot after create", err)
		}
		byID := map[int64]downloads.JobSnapshot{}
		for _, js := range snap {
			byID[js.ID] = js
		}
		outJobs := []DownloadJobOut{}
		for _, id := range jobIDs {
			if js, ok := byID[id]; ok {
				outJobs = append(outJobs, snapshotToOut(js))
			}
		}
		if err := w.Enqueue(ctx, jobIDs); err != nil {
			return nil, internalErr(s, "enqueue downloads", err)
		}
		return &createDownloadsOutput{Body: DownloadCreateOut{Jobs: outJobs, EstimatedBytes: estimated, FreeBytes: free}}, nil
	})

	huma.Register(api, huma.Operation{
		OperationID: "get_limits_api_downloads_limits_get",
		Method:      http.MethodGet,
		Path:        "/api/downloads/limits",
		Summary:     "Get Limits",
		Tags:        []string{"downloads"},
	}, func(ctx context.Context, _ *struct{}) (*limitsOutput, error) {
		return &limitsOutput{Body: limitsOut(w.GetLimits())}, nil
	})

	huma.Register(api, huma.Operation{
		OperationID: "put_limits_api_downloads_limits_put",
		Method:      http.MethodPut,
		Path:        "/api/downloads/limits",
		Summary:     "Put Limits",
		Tags:        []string{"downloads"},
	}, func(ctx context.Context, in *limitsPatchInput) (*limitsOutput, error) {
		updated, err := w.UpdateLimits(ctx, downloads.LimitsPatch{
			MaxOverallDownloadLimitKBPS: in.Body.MaxOverallDownloadLimitKBPS,
			MaxConcurrentDownloads:      in.Body.MaxConcurrentDownloads,
			ConnectionsPerFile:          in.Body.ConnectionsPerFile,
		})
		if err != nil {
			return nil, errUnprocessable(err.Error())
		}
		return &limitsOutput{Body: limitsOut(updated)}, nil
	})

	registerJobControl := func(opID, path, action string, fn func(context.Context, int64) (downloads.JobSnapshot, error)) {
		huma.Register(api, huma.Operation{
			OperationID: opID,
			Method:      http.MethodPost,
			Path:        path,
			Summary:     action,
			Tags:        []string{"downloads"},
		}, func(ctx context.Context, in *jobIDInput) (*jobOutput, error) {
			snap, err := fn(ctx, in.JobID)
			if err != nil {
				return nil, workerErr(s, err, action)
			}
			return &jobOutput{Body: snapshotToOut(snap)}, nil
		})
	}
	registerJobControl("pause_download_api_downloads__job_id__pause_post", "/api/downloads/{job_id}/pause", "Pause Download", w.PauseJob)
	registerJobControl("resume_download_api_downloads__job_id__resume_post", "/api/downloads/{job_id}/resume", "Resume Download", w.ResumeJob)
	registerJobControl("cancel_download_api_downloads__job_id__cancel_post", "/api/downloads/{job_id}/cancel", "Cancel Download", w.CancelJob)
	registerJobControl("retry_download_api_downloads__job_id__retry_post", "/api/downloads/{job_id}/retry", "Retry Download", w.RetryJob)

	huma.Register(api, huma.Operation{
		OperationID: "move_download_priority_api_downloads__job_id__priority_post",
		Method:      http.MethodPost,
		Path:        "/api/downloads/{job_id}/priority",
		Summary:     "Move Download Priority",
		Tags:        []string{"downloads"},
	}, func(ctx context.Context, in *priorityInput) (*jobOutput, error) {
		snap, err := w.MovePriority(ctx, in.JobID, in.Body.Direction)
		if err != nil {
			return nil, workerErr(s, err, "move priority")
		}
		return &jobOutput{Body: snapshotToOut(snap)}, nil
	})

	huma.Register(api, huma.Operation{
		OperationID: "pause_all_downloads_api_downloads_pause_all_post",
		Method:      http.MethodPost,
		Path:        "/api/downloads/pause-all",
		Summary:     "Pause All Downloads",
		Tags:        []string{"downloads"},
	}, func(ctx context.Context, _ *struct{}) (*pauseAllOutput, error) {
		result, err := w.PauseAll(ctx)
		if err != nil {
			return nil, internalErr(s, "pause all", err)
		}
		return &pauseAllOutput{Body: PauseAllOut(result)}, nil
	})

	huma.Register(api, huma.Operation{
		OperationID: "resume_all_downloads_api_downloads_resume_all_post",
		Method:      http.MethodPost,
		Path:        "/api/downloads/resume-all",
		Summary:     "Resume All Downloads",
		Tags:        []string{"downloads"},
	}, func(ctx context.Context, _ *struct{}) (*resumeAllOutput, error) {
		result, err := w.ResumeAll(ctx)
		if err != nil {
			return nil, internalErr(s, "resume all", err)
		}
		return &resumeAllOutput{Body: ResumeAllOut(result)}, nil
	})

	huma.Register(api, huma.Operation{
		OperationID: "clear_finished_api_downloads_clear_finished_post",
		Method:      http.MethodPost,
		Path:        "/api/downloads/clear-finished",
		Summary:     "Clear Finished",
		Tags:        []string{"downloads"},
	}, func(ctx context.Context, in *clearFinishedInput) (*clearFinishedOutput, error) {
		var statuses []string
		if in.Body.Statuses != nil {
			statuses = *in.Body.Statuses
			allowed := map[string]bool{"complete": true, "error": true, "queued": true, "active": true, "paused": true}
			for _, st := range statuses {
				if !allowed[st] {
					return nil, errUnprocessable(fmt.Sprintf("Invalid status '%s'", st))
				}
			}
		}
		deleted, err := w.ClearFinished(ctx, statuses)
		if err != nil {
			return nil, internalErr(s, "clear finished", err)
		}
		return &clearFinishedOutput{Body: ClearFinishedOut{Deleted: deleted}}, nil
	})
}

// downloadsStreamHandler serves GET /api/downloads/stream (SSE, no
// heartbeat): initial snapshot, then change-only snapshots.
func (s *Server) downloadsStreamHandler(w http.ResponseWriter, r *http.Request) {
	worker := s.deps.Worker
	if worker == nil {
		notFoundStdlib(w, r)
		return
	}
	sub := worker.Subscribe()
	defer worker.Unsubscribe(sub)

	initial, err := worker.Snapshot(r.Context())
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, notFoundBody{Detail: "Internal Server Error"})
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")
	rc := http.NewResponseController(w)
	_ = rc.SetWriteDeadline(time.Time{})

	writeSnap := func(snap []downloads.JobSnapshot) bool {
		data, err := json.Marshal(snap)
		if err != nil {
			return false
		}
		if _, err := fmt.Fprintf(w, "data: %s\n\n", data); err != nil {
			return false
		}
		return rc.Flush() == nil
	}
	if !writeSnap(initial) {
		return
	}
	for {
		select {
		case <-r.Context().Done():
			return
		case <-sub.Dropped:
			return
		case snap := <-sub.Ch:
			if !writeSnap(snap) {
				return
			}
		}
	}
}

// downloadMovePositionHandler serves
// POST /api/downloads/{job_id}/move-position {position} (runtime-only
// like the SSE streams): drag-to-reorder a queued/paused job to a
// 1-based position in the unified queue.
func (s *Server) downloadMovePositionHandler(w http.ResponseWriter, r *http.Request) {
	worker := s.deps.Worker
	if worker == nil {
		notFoundStdlib(w, r)
		return
	}
	jobID, err := strconv.ParseInt(r.PathValue("job_id"), 10, 64)
	if err != nil {
		writeJSON(w, http.StatusNotFound, notFoundBody{Detail: "Download job not found"})
		return
	}
	var body struct {
		Position int64 `json:"position"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Position < 1 {
		writeJSON(w, http.StatusUnprocessableEntity, notFoundBody{Detail: "position must be a positive integer"})
		return
	}
	snap, err := worker.MoveToPosition(r.Context(), jobID, body.Position)
	if err != nil {
		var notFound *downloads.JobNotFound
		var invalid *downloads.InvalidJobState
		switch {
		case errors.As(err, &notFound):
			writeJSON(w, http.StatusNotFound, notFoundBody{Detail: err.Error()})
		case errors.As(err, &invalid):
			writeJSON(w, http.StatusConflict, notFoundBody{Detail: err.Error()})
		default:
			writeJSON(w, http.StatusInternalServerError, notFoundBody{Detail: "Internal Server Error"})
		}
		return
	}
	writeJSON(w, http.StatusOK, snapshotToOut(snap))
}
