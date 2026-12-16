package downloads

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"sort"
	"time"

	"github.com/zaheen4/circleflix/internal/db/sqlc"
)

// dateTime marshals naive ISO without timezone (schemas parity).
type dateTime struct{ time.Time }

func (d dateTime) MarshalJSON() ([]byte, error) {
	return []byte(fmt.Sprintf("%q", d.Format("2006-01-02T15:04:05"))), nil
}

func (d *dateTime) UnmarshalJSON(data []byte) error {
	var s string
	if err := json.Unmarshal(data, &s); err != nil {
		return err
	}
	if s == "null" {
		return nil
	}
	t, err := time.Parse("2006-01-02T15:04:05", s)
	if err != nil {
		return err
	}
	d.Time = t
	return nil
}

func dtPtr(t time.Time) *dateTime {
	d := dateTime{t}
	return &d
}

func dtFromNullTime(t sql.NullTime) *dateTime {
	if !t.Valid {
		return nil
	}
	return dtPtr(t.Time)
}

func nullInt64Ptr(v sql.NullInt64) *int64 {
	if !v.Valid {
		return nil
	}
	return &v.Int64
}

func nullStringPtr(v sql.NullString) *string {
	if !v.Valid {
		return nil
	}
	return &v.String
}

// JobSnapshot mirrors schemas.DownloadJobOut on the wire.
type JobSnapshot struct {
	ID               int64     `json:"id"`
	EpisodeID        *int64    `json:"episode_id"`
	TitleID          int64     `json:"title_id"`
	Status           string    `json:"status"`
	DestPath         string    `json:"dest_path"`
	BytesDownloaded  int64     `json:"bytes_downloaded"`
	TotalBytes       *int64    `json:"total_bytes"`
	DownloadSpeedBPS int64     `json:"download_speed_bps"`
	Error            *string   `json:"error"`
	Priority         int64     `json:"priority"`
	QueuePosition    *int64    `json:"queue_position"`
	Attempts         int64     `json:"attempts"`
	RetryAt          *dateTime `json:"retry_at"`
	CreatedAt        dateTime  `json:"created_at"`
	UpdatedAt        dateTime  `json:"updated_at"`
	TitleName        *string   `json:"title_name"`
	EpisodeCode      *string   `json:"episode_code"`
	EpisodeName      *string   `json:"episode_name"`
	ThumbRelpath     *string   `json:"thumb_relpath"`
}

// EpisodeCodeFrom mirrors schemas.episode_code_from.
func EpisodeCodeFrom(season, number *int64) *string {
	var code string
	switch {
	case season != nil && number != nil:
		code = fmt.Sprintf("S%02dE%02d", *season, *number)
	case season != nil:
		code = fmt.Sprintf("S%02d", *season)
	case number != nil:
		code = fmt.Sprintf("E%02d", *number)
	default:
		return nil
	}
	return &code
}

// QueuePositions computes 1-based positions among queued+paused jobs in
// scheduler order (priority DESC, created_at ASC, id ASC).
func QueuePositions(rows []sqlc.ListDownloadJobsWithLabelsRow) map[int64]int64 {
	queued := []sqlc.ListDownloadJobsWithLabelsRow{}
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
	return positions
}

func jobSnapshotFrom(row sqlc.ListDownloadJobsWithLabelsRow, positions map[int64]int64) JobSnapshot {
	var queuePos *int64
	if p, ok := positions[row.ID]; ok {
		queuePos = &p
	}
	var episodeCode *string
	if row.TitleKind.Valid {
		kind := row.TitleKind.String
		isMovie := kind == "movie" || (len(kind) > 6 && kind[len(kind)-6:] == ".movie")
		if !isMovie {
			episodeCode = EpisodeCodeFrom(nullInt64Ptr(row.EpisodeSeasonNumber), nullInt64Ptr(row.EpisodeNumber))
		}
	}
	var thumb *string
	if row.EpisodeThumbRelpath.Valid && row.EpisodeThumbRelpath.String != "" {
		thumb = &row.EpisodeThumbRelpath.String
	} else if row.TitlePosterRelpath.Valid && row.TitlePosterRelpath.String != "" {
		thumb = &row.TitlePosterRelpath.String
	}
	return JobSnapshot{
		ID: row.ID, EpisodeID: nullInt64Ptr(row.EpisodeID), TitleID: row.TitleID,
		Status: row.Status, DestPath: row.DestPath, BytesDownloaded: row.BytesDownloaded,
		TotalBytes: nullInt64Ptr(row.TotalBytes), DownloadSpeedBPS: row.DownloadSpeedBps,
		Error: nullStringPtr(row.Error), Priority: row.Priority, QueuePosition: queuePos,
		Attempts: row.Attempts, RetryAt: dtFromNullTime(row.RetryAt),
		CreatedAt: dateTime{row.CreatedAt}, UpdatedAt: dateTime{row.UpdatedAt},
		TitleName: nullStringPtr(row.TitleName), EpisodeCode: episodeCode,
		EpisodeName: nullStringPtr(row.EpisodeName), ThumbRelpath: thumb,
	}
}

// snapshotProjection mirrors worker._projection over _SNAPSHOT_FIELDS.
func snapshotProjection(snap []JobSnapshot) string {
	projected := make([]map[string]any, len(snap))
	for i, j := range snap {
		projected[i] = map[string]any{
			"id": j.ID, "status": j.Status, "bytes_downloaded": j.BytesDownloaded,
			"total_bytes": j.TotalBytes, "download_speed_bps": j.DownloadSpeedBPS,
			"error": j.Error, "priority": j.Priority, "queue_position": j.QueuePosition,
			"attempts": j.Attempts, "retry_at": j.RetryAt,
		}
	}
	data, err := json.Marshal(projected)
	if err != nil {
		return ""
	}
	return string(data)
}
