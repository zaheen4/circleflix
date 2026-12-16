package api

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/zaheen4/circleflix/internal/db/sqlc"
)

// dateTime marshals as Python's naive ISO output: "2026-01-01T12:00:00"
// (no timezone suffix, no fractional seconds).
type dateTime struct{ time.Time }

func (d dateTime) MarshalJSON() ([]byte, error) {
	return []byte(strconv.Quote(d.Format("2006-01-02T15:04:05"))), nil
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

// parseStoredDateTime parses SQLite-stored datetimes
// ("2026-01-01 12:00:00.000000" and variants) for aggregate strings.
func parseStoredDateTime(s string) *dateTime {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil
	}
	for _, layout := range []string{
		"2006-01-02 15:04:05.999999999",
		"2006-01-02 15:04:05",
		"2006-01-02T15:04:05.999999999",
		"2006-01-02T15:04:05",
		"2006-01-02 15:04",
		time.RFC3339,
	} {
		if t, err := time.Parse(layout, s); err == nil {
			return dtPtr(t)
		}
	}
	return nil
}

func anyString(v any) string {
	switch t := v.(type) {
	case nil:
		return ""
	case string:
		return t
	case []byte:
		return string(t)
	default:
		return fmt.Sprint(t)
	}
}

func int64Ptr(v sql.NullInt64) *int64 {
	if !v.Valid {
		return nil
	}
	return &v.Int64
}

func floatPtr(v sql.NullFloat64) *float64 {
	if !v.Valid {
		return nil
	}
	return &v.Float64
}

func strPtr(v sql.NullString) *string {
	if !v.Valid {
		return nil
	}
	return &v.String
}

// coerceGenres mirrors schemas._coerce_genres: always a non-empty slice
// (never null in JSON), stored JSON-text or plain text coerced to a list.
func coerceGenres(raw string) []string {
	if len(raw) == 0 {
		return []string{}
	}
	text := strings.TrimSpace(raw)
	if text == "" || text == "null" {
		return []string{}
	}
	var list []string
	if err := json.Unmarshal([]byte(raw), &list); err == nil {
		out := []string{}
		for _, s := range list {
			if strings.TrimSpace(s) != "" {
				out = append(out, s)
			}
		}
		return out
	}
	if s := strings.Trim(text, `"`); s != text {
		// JSON string scalar.
		var one string
		if err := json.Unmarshal([]byte(raw), &one); err == nil {
			if strings.TrimSpace(one) == "" {
				return []string{}
			}
			return []string{one}
		}
	}
	if strings.TrimSpace(text) == "" {
		return []string{}
	}
	return []string{text}
}

// HealthResponse mirrors schemas.HealthResponse. Port is the actual
// listening port (Phase 0 decision; equals configured port normally).
type HealthResponse struct {
	Status string `json:"status"`
	Port   int    `json:"port"`
}

// aggregates mirrors library.py episode aggregates for one title.
type aggregates struct {
	watched     int64
	total       int64
	downloaded  int64
	lastWatched *dateTime
	hasRuntime  bool
	fraction    float64
}

func aggregatesFromEpisodes(eps []sqlc.Episode) aggregates {
	agg := aggregates{total: int64(len(eps))}
	var last *time.Time
	sum := 0.0
	for _, ep := range eps {
		if ep.WatchedAt.Valid {
			agg.watched++
			if last == nil || ep.WatchedAt.Time.After(*last) {
				t := ep.WatchedAt.Time
				last = &t
			}
			sum += 1.0
		} else if ep.RuntimeSeconds.Valid && ep.RuntimeSeconds.Int64 > 0 && ep.ProgressSeconds > 0 {
			frac := float64(ep.ProgressSeconds) / float64(ep.RuntimeSeconds.Int64)
			if frac > 1 {
				frac = 1
			}
			if frac < 0 {
				frac = 0
			}
			sum += frac
		}
		if ep.Status == "downloaded" {
			agg.downloaded++
		}
		if ep.RuntimeSeconds.Valid {
			agg.hasRuntime = true
		}
	}
	if last != nil {
		agg.lastWatched = dtPtr(*last)
	}
	if agg.total > 0 {
		agg.fraction = sum / float64(agg.total)
		if agg.fraction > 1 {
			agg.fraction = 1
		}
		if agg.fraction < 0 {
			agg.fraction = 0
		}
	}
	return agg
}

func aggregatesFromRow(row sqlc.TitleEpisodeAggregatesRow) aggregates {
	agg := aggregates{
		watched:     row.WatchedEpisodes,
		total:       row.TotalEpisodes,
		downloaded:  row.DownloadedEpisodes,
		lastWatched: parseStoredDateTime(anyString(row.LastWatchedAt)),
		hasRuntime:  row.HasRuntime != 0,
	}
	if row.TotalEpisodes > 0 {
		agg.fraction = row.ProgressSum / float64(row.TotalEpisodes)
		if agg.fraction > 1 {
			agg.fraction = 1
		}
		if agg.fraction < 0 {
			agg.fraction = 0
		}
	}
	return agg
}

func metadataComplete(genres []string, kind string, hasRuntime bool) bool {
	if len(genres) == 0 {
		return false
	}
	k := strings.ToLower(strings.TrimSpace(kind))
	if k == "movie" || strings.HasSuffix(k, ".movie") {
		return true
	}
	return hasRuntime
}

// TitleOut mirrors schemas.TitleOut (field order preserved for parity).
type TitleOut struct {
	ID                    int64     `json:"id"`
	Kind                  string    `json:"kind"`
	Name                  string    `json:"name"`
	Year                  *int64    `json:"year"`
	Synopsis              *string   `json:"synopsis"`
	Genres                []string  `json:"genres"`
	Rating                *float64  `json:"rating"`
	PosterRelpath         *string   `json:"poster_relpath"`
	BackdropRelpath       *string   `json:"backdrop_relpath"`
	TvmazeID              *int64    `json:"tvmaze_id"`
	TmdbID                *int64    `json:"tmdb_id"`
	SourceURL             *string   `json:"source_url"`
	AutoDownloadNext      bool      `json:"auto_download_next"`
	WatchedEpisodes       int64     `json:"watched_episodes"`
	TotalEpisodes         int64     `json:"total_episodes"`
	DownloadedEpisodes    int64     `json:"downloaded_episodes"`
	LastWatchedAt         *dateTime `json:"last_watched_at"`
	WatchProgressFraction float64   `json:"watch_progress_fraction"`
	CreatedAt             dateTime  `json:"created_at"`
	MetadataComplete      bool      `json:"metadata_complete"`
}

func titleOutFrom(t sqlc.Title, agg aggregates) TitleOut {
	genres := coerceGenres(t.Genres)
	return TitleOut{
		ID:                    t.ID,
		Kind:                  t.Kind,
		Name:                  t.Name,
		Year:                  int64Ptr(t.Year),
		Synopsis:              strPtr(t.Synopsis),
		Genres:                genres,
		Rating:                floatPtr(t.Rating),
		PosterRelpath:         strPtr(t.PosterRelpath),
		BackdropRelpath:       strPtr(t.BackdropRelpath),
		TvmazeID:              int64Ptr(t.TvmazeID),
		TmdbID:                int64Ptr(t.TmdbID),
		SourceURL:             strPtr(t.SourceUrl),
		AutoDownloadNext:      t.AutoDownloadNext,
		WatchedEpisodes:       agg.watched,
		TotalEpisodes:         agg.total,
		DownloadedEpisodes:    agg.downloaded,
		LastWatchedAt:         agg.lastWatched,
		WatchProgressFraction: agg.fraction,
		CreatedAt:             dateTime{t.CreatedAt},
		MetadataComplete:      metadataComplete(genres, t.Kind, agg.hasRuntime),
	}
}

// TitleDetailOut mirrors schemas.TitleDetailOut.
type TitleDetailOut struct {
	TitleOut
	Seasons  []SeasonOut  `json:"seasons"`
	Episodes []EpisodeOut `json:"episodes"`
	Sources  []SourceOut  `json:"sources"`
}

// SeasonOut mirrors schemas.SeasonOut.
type SeasonOut struct {
	ID      int64 `json:"id"`
	TitleID int64 `json:"title_id"`
	Number  int64 `json:"number"`
}

func seasonOutFrom(s sqlc.Season) SeasonOut {
	return SeasonOut{ID: s.ID, TitleID: s.TitleID, Number: s.Number}
}

// EpisodeOut mirrors schemas.EpisodeOut.
type EpisodeOut struct {
	ID              int64     `json:"id"`
	TitleID         int64     `json:"title_id"`
	SeasonNumber    *int64    `json:"season_number"`
	Number          *int64    `json:"number"`
	Name            *string   `json:"name"`
	Airdate         *string   `json:"airdate"`
	Filename        *string   `json:"filename"`
	FileURL         *string   `json:"file_url"`
	SizeBytes       *int64    `json:"size_bytes"`
	Quality         *string   `json:"quality"`
	Host            *string   `json:"host"`
	Status          string    `json:"status"`
	WatchedAt       *dateTime `json:"watched_at"`
	ProgressSeconds int64     `json:"progress_seconds"`
	RuntimeSeconds  *int64    `json:"runtime_seconds"`
	ThumbRelpath    *string   `json:"thumb_relpath"`
}

func episodeOutFrom(e sqlc.Episode) EpisodeOut {
	return EpisodeOut{
		ID:              e.ID,
		TitleID:         e.TitleID,
		SeasonNumber:    int64Ptr(e.SeasonNumber),
		Number:          int64Ptr(e.Number),
		Name:            strPtr(e.Name),
		Airdate:         strPtr(e.Airdate),
		Filename:        strPtr(e.Filename),
		FileURL:         strPtr(e.FileUrl),
		SizeBytes:       int64Ptr(e.SizeBytes),
		Quality:         strPtr(e.Quality),
		Host:            strPtr(e.Host),
		Status:          e.Status,
		WatchedAt:       dtFromNullTime(e.WatchedAt),
		ProgressSeconds: e.ProgressSeconds,
		RuntimeSeconds:  int64Ptr(e.RuntimeSeconds),
		ThumbRelpath:    strPtr(e.ThumbRelpath),
	}
}

// SourceOut mirrors schemas.SourceOut.
type SourceOut struct {
	ID          int64   `json:"id"`
	TitleID     int64   `json:"title_id"`
	BaseURL     string  `json:"base_url"`
	Host        *string `json:"host"`
	Quality     *string `json:"quality"`
	IsPreferred bool    `json:"is_preferred"`
}

func sourceOutFrom(s sqlc.Source) SourceOut {
	return SourceOut{
		ID: s.ID, TitleID: s.TitleID, BaseURL: s.BaseUrl,
		Host: strPtr(s.Host), Quality: strPtr(s.Quality), IsPreferred: s.IsPreferred,
	}
}

// LibraryStatsOut mirrors schemas.LibraryStatsOut.
type LibraryStatsOut struct {
	LibraryBytes             int64 `json:"library_bytes"`
	FreeBytes                int64 `json:"free_bytes"`
	TotalBytes               int64 `json:"total_bytes"`
	TitleCount               int64 `json:"title_count"`
	DownloadedEpisodes       int64 `json:"downloaded_episodes"`
	WatchedEpisodes          int64 `json:"watched_episodes"`
	WatchedDownloadedBytes   int64 `json:"watched_downloaded_bytes"`
	WatchedDownloadedCount   int64 `json:"watched_downloaded_count"`
	UnwatchedDownloadedBytes int64 `json:"unwatched_downloaded_bytes"`
	UnwatchedDownloadedCount int64 `json:"unwatched_downloaded_count"`
	StreamCacheBytes         int64 `json:"stream_cache_bytes"`
	StreamCacheMaxBytes      int64 `json:"stream_cache_max_bytes"`
}

// DownloadJobOut mirrors schemas.DownloadJobOut.
type DownloadJobOut struct {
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

// episodeCodeFrom mirrors schemas.episode_code_from.
func episodeCodeFrom(season, number *int64) *string {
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
