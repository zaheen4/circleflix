package api

import (
	"context"
	"net/http"
	"sort"
	"strings"

	"github.com/danielgtaylor/huma/v2"

	"github.com/zaheen4/circleflix/internal/db/sqlc"
)

type listDownloadsInput struct {
	ActiveOnly bool `query:"active_only" doc:"Only queued/active/paused jobs"`
}

type listDownloadsOutput struct {
	Body []DownloadJobOut
}

// registerDownloadsRead implements the read-only downloads surface.
// Job creation/queue mutation and the SSE stream live in the
// downloads write/worker code.
func registerDownloadsRead(api huma.API, s *Server) {
	huma.Register(api, huma.Operation{
		OperationID: "list_downloads_api_downloads_get",
		Method:      http.MethodGet,
		Path:        "/api/downloads",
		Summary:     "List Downloads",
		Tags:        []string{"downloads"},
	}, func(ctx context.Context, in *listDownloadsInput) (*listDownloadsOutput, error) {
		active := int64(0)
		if in.ActiveOnly {
			active = 1
		}
		rows, err := s.deps.Queries.ListDownloadJobsWithLabels(ctx, active)
		if err != nil {
			return nil, internalErr(s, "list download jobs", err)
		}
		positions, err := s.queuePositions(ctx)
		if err != nil {
			return nil, internalErr(s, "queue positions", err)
		}
		out := make([]DownloadJobOut, 0, len(rows))
		for _, row := range rows {
			out = append(out, downloadJobOutFrom(row, positions))
		}
		return &listDownloadsOutput{Body: out}, nil
	})
}

// queuePositions computes 1-based positions among queued+paused jobs in
// scheduler order (priority DESC, created_at ASC, id ASC); jobs in other
// statuses map to no position (null in output).
func (s *Server) queuePositions(ctx context.Context) (map[int64]int64, error) {
	rows, err := s.deps.Queries.ListDownloadJobsWithLabels(ctx, 0)
	if err != nil {
		return nil, err
	}
	var queued []sqlc.ListDownloadJobsWithLabelsRow
	for _, r := range rows {
		if r.Status == "queued" || r.Status == "paused" {
			queued = append(queued, r)
		}
	}
	sort.SliceStable(queued, func(i, j int) bool {
		if queued[i].Priority != queued[j].Priority {
			return queued[i].Priority > queued[j].Priority
		}
		if !queued[i].CreatedAt.Equal(queued[j].CreatedAt) {
			return queued[i].CreatedAt.Before(queued[j].CreatedAt)
		}
		return queued[i].ID < queued[j].ID
	})
	positions := map[int64]int64{}
	for i, r := range queued {
		positions[r.ID] = int64(i + 1)
	}
	return positions, nil
}

func downloadJobOutFrom(row sqlc.ListDownloadJobsWithLabelsRow, positions map[int64]int64) DownloadJobOut {
	var queuePos *int64
	if p, ok := positions[row.ID]; ok {
		queuePos = &p
	}
	// episode_code: always null for movie titles and when the title is
	// missing (schemas._download_job_label_values).
	var episodeCode *string
	if row.TitleKind.Valid {
		kind := row.TitleKind.String
		if kind != "movie" && !strings.HasSuffix(kind, ".movie") {
			episodeCode = episodeCodeFrom(int64Ptr(row.EpisodeSeasonNumber), int64Ptr(row.EpisodeNumber))
		}
	}
	var thumb *string
	if row.EpisodeThumbRelpath.Valid && row.EpisodeThumbRelpath.String != "" {
		thumb = &row.EpisodeThumbRelpath.String
	} else if row.TitlePosterRelpath.Valid && row.TitlePosterRelpath.String != "" {
		thumb = &row.TitlePosterRelpath.String
	}
	return DownloadJobOut{
		ID:               row.ID,
		EpisodeID:        int64Ptr(row.EpisodeID),
		TitleID:          row.TitleID,
		Status:           row.Status,
		DestPath:         row.DestPath,
		BytesDownloaded:  row.BytesDownloaded,
		TotalBytes:       int64Ptr(row.TotalBytes),
		DownloadSpeedBPS: row.DownloadSpeedBps,
		Error:            strPtr(row.Error),
		Priority:         row.Priority,
		QueuePosition:    queuePos,
		Attempts:         row.Attempts,
		RetryAt:          dtFromNullTime(row.RetryAt),
		CreatedAt:        dateTime{row.CreatedAt},
		UpdatedAt:        dateTime{row.UpdatedAt},
		TitleName:        strPtr(row.TitleName),
		EpisodeCode:      episodeCode,
		EpisodeName:      strPtr(row.EpisodeName),
		ThumbRelpath:     thumb,
	}
}
