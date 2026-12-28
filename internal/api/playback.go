package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"sort"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/zaheen4/circleflix/internal/db/sqlc"
	"github.com/zaheen4/circleflix/internal/downloads"
	"github.com/zaheen4/circleflix/internal/playback"
)

// ---- open guards (library.enforce_open_guards) ----------------------------

type remoteAddrKey struct{}

func remoteAddrMiddleware(ctx huma.Context, next func(huma.Context)) {
	if withCtx, ok := ctx.(interface {
		WithContext(context.Context) huma.Context
	}); ok {
		next(withCtx.WithContext(context.WithValue(ctx.Context(), remoteAddrKey{}, ctx.RemoteAddr())))
		return
	}
	next(ctx)
}

func remoteAddrFromCtx(ctx context.Context) string {
	if v, ok := ctx.Value(remoteAddrKey{}).(string); ok {
		return v
	}
	return ""
}

func isLoopbackHost(host string) bool {
	if host == "" {
		return false
	}
	if host == "testclient" {
		return true
	}
	if ip := net.ParseIP(host); ip != nil {
		return ip.IsLoopback()
	}
	return host == "localhost"
}

// openGuards mirrors enforce_open_guards for a remote addr string.
func (s *Server) openGuards(remoteAddr string) error {
	if s.deps.Config != nil && s.deps.Config.LAN {
		return httpErr(http.StatusForbidden, "Open is disabled in LAN mode — open the file from the host machine")
	}
	host := remoteAddr
	if h, _, err := net.SplitHostPort(remoteAddr); err == nil {
		host = h
	}
	if !isLoopbackHost(host) {
		return httpErr(http.StatusForbidden, "Open is only available from the host machine (localhost)")
	}
	return nil
}

// resolveEpisodeFile mirrors library.resolve_episode_file.
func (s *Server) resolveEpisodeFile(ctx context.Context, ep sqlc.Episode) (string, error) {
	if job, err := s.deps.Queries.GetLatestCompleteJobForEpisode(ctx, sql.NullInt64{Int64: ep.ID, Valid: true}); err == nil && job.DestPath != "" {
		if _, serr := os.Stat(job.DestPath); serr == nil && withinResolvedDir(s.deps.Config.LibraryPath, job.DestPath) {
			return job.DestPath, nil
		}
		return "", httpErr(http.StatusNotFound, "Downloaded file not found on disk")
	}
	title, err := s.deps.Queries.GetTitle(ctx, ep.TitleID)
	if err != nil {
		return "", errNotFound("Title not found")
	}
	path := downloads.DestPathFor(s.deps.Config.LibraryPath, title.Name, int64PtrNullable(title.Year), title.Kind,
		ep.ID, strPtrOrNil(ep.Filename), strPtrOrNil(ep.Name), strPtrOrNil(ep.FileUrl),
		int64PtrNullable(ep.SeasonNumber))
	if _, serr := os.Stat(path); serr != nil || !withinResolvedDir(s.deps.Config.LibraryPath, path) {
		return "", httpErr(http.StatusNotFound, "Downloaded file not found on disk")
	}
	return path, nil
}

func int64PtrNullable(v sql.NullInt64) *int64 {
	if !v.Valid {
		return nil
	}
	return &v.Int64
}

func strPtrOrNil(v sql.NullString) *string {
	if !v.Valid {
		return nil
	}
	return &v.String
}

func (s *Server) getEpisodeOr404(ctx context.Context, episodeID int64) (sqlc.Episode, error) {
	ep, err := s.deps.Queries.GetEpisode(ctx, episodeID)
	if errors.Is(err, sql.ErrNoRows) {
		return sqlc.Episode{}, errNotFound("Episode not found")
	}
	return ep, err
}

// ---- shapes ---------------------------------------------------------------

// PlayOut mirrors POST /api/episodes/{id}/play's response dict.
type PlayOut struct {
	Mode           string `json:"mode"`
	EpisodeID      int64  `json:"episode_id"`
	ResumedFrom    int64  `json:"resumed_from"`
	AlreadyPlaying bool   `json:"already_playing"`
}

// OpenOut mirrors POST /api/episodes/{id}/open's response dict.
type OpenOut struct {
	Opened bool   `json:"opened"`
	Path   string `json:"path"`
}

// PlaylistPlayOut mirrors POST /api/playlists/play's response dict.
type PlaylistPlayOut struct {
	Mode                  string  `json:"mode"`
	EpisodeIDs            []int64 `json:"episode_ids"`
	PlayerEpisodesStarted int     `json:"player_episodes_started"`
	EpisodeID             int64   `json:"episode_id"`
	ResumedFrom           int64   `json:"resumed_from"`
}

// ActiveOut mirrors GET /api/playback/active's response dict.
type ActiveOut struct {
	Session *playback.SessionSnapshot `json:"session"`
}

// SeasonWatchedOut mirrors schemas.SeasonWatchedOut.
type SeasonWatchedOut struct {
	Updated int64 `json:"updated"`
	Watched bool  `json:"watched"`
}

type playOutput struct{ Body PlayOut }
type openOutput struct{ Body OpenOut }
type playlistOutput struct{ Body PlaylistPlayOut }
type activeOutput struct{ Body ActiveOut }

type playlistPlayInput struct {
	Body struct {
		TitleID       int64 `json:"title_id" doc:"Title id"`
		FromEpisodeID int64 `json:"from_episode_id" doc:"Episode to start from (inclusive)"`
	}
}

type progressInput struct {
	EpisodeID int64 `path:"episode_id"`
	Body      struct {
		ProgressSeconds int64 `json:"progress_seconds" doc:"Progress in seconds" minimum:"0"`
	}
}

type watchedInput struct {
	EpisodeID int64 `path:"episode_id"`
	Body      struct {
		Watched bool `json:"watched" doc:"Mark watched (true) or unwatched (false)"`
	}
}

type makePrimaryInput struct {
	EpisodeID int64 `path:"episode_id"`
}

type titleWatchedInput struct {
	TitleID int64 `path:"title_id"`
	Body    struct {
		Watched bool `json:"watched" doc:"Mark all episodes watched/unwatched"`
	}
}

type seasonWatchedInput struct {
	TitleID int64 `path:"title_id"`
	Season  int64 `path:"season"`
	Body    struct {
		Watched bool `json:"watched" doc:"Mark season watched/unwatched"`
	}
}

type seasonWatchedOutput struct{ Body SeasonWatchedOut }

type titlePatchInput struct {
	TitleID int64 `path:"title_id"`
	Body    struct {
		AutoDownloadNext bool `json:"auto_download_next" doc:"Keep-next-episode-ready toggle"`
	}
}

type titlePatchOutput struct{ Body TitleOut }

func episodeOrderKey(ep sqlc.Episode) (season int64, numberNull bool, number int64, id int64) {
	season = 1
	if ep.SeasonNumber.Valid {
		season = ep.SeasonNumber.Int64
	}
	if ep.Number.Valid {
		number = ep.Number.Int64
	} else {
		numberNull = true
	}
	return season, numberNull, number, ep.ID
}

// playbackStreamHandler serves GET /api/playback/stream (SSE, runtime
// only like /api/downloads/stream): an initial ActiveOut snapshot,
// then a fresh one on session start, persisted progress, playlist
// advance, and session end. No heartbeat, no idle traffic.
func (s *Server) playbackStreamHandler(w http.ResponseWriter, r *http.Request) {
	svc := s.deps.Playback
	if svc == nil {
		notFoundStdlib(w, r)
		return
	}
	sub, initial := svc.InitialActive()
	defer svc.Unsubscribe(sub)

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")
	rc := http.NewResponseController(w)
	_ = rc.SetWriteDeadline(time.Time{})

	writeSnap := func(session *playback.SessionSnapshot) bool {
		data, err := json.Marshal(ActiveOut{Session: session})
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

func registerPlayback(api huma.API, s *Server) {
	guard := huma.Middlewares{remoteAddrMiddleware}

	huma.Register(api, huma.Operation{
		OperationID: "play_episode_api_episodes__episode_id__play_post",
		Method:      http.MethodPost,
		Path:        "/api/episodes/{episode_id}/play",
		Summary:     "Play Episode",
		Tags:        []string{"playback"},
		Middlewares: guard,
	}, func(ctx context.Context, in *episodeIDInput) (*playOutput, error) {
		if err := s.openGuards(remoteAddrFromCtx(ctx)); err != nil {
			return nil, err
		}
		ep, err := s.getEpisodeOr404(ctx, in.EpisodeID)
		if err != nil {
			return nil, err
		}
		path, err := s.resolveEpisodeFile(ctx, ep)
		if err != nil {
			return nil, err
		}
		result, err := s.deps.Playback.Play(ctx, ep.ID, path)
		if err != nil {
			if errors.Is(err, playback.ErrEpisodeNotFound) {
				return nil, errNotFound(fmt.Sprintf("Episode %d not found", ep.ID))
			}
			if errors.Is(err, playback.ErrPlaySuperseded) {
				return nil, httpErr(http.StatusConflict, "Playback was superseded by a newer request")
			}
			return nil, internalErr(s, "open episode in player", err)
		}
		return &playOutput{Body: PlayOut{
			Mode: result.Mode, EpisodeID: result.EpisodeID,
			ResumedFrom: result.ResumedFrom, AlreadyPlaying: result.AlreadyPlaying,
		}}, nil
	})

	huma.Register(api, huma.Operation{
		OperationID: "open_episode_api_episodes__episode_id__open_post",
		Method:      http.MethodPost,
		Path:        "/api/episodes/{episode_id}/open",
		Summary:     "Open Episode",
		Tags:        []string{"library"},
		Middlewares: guard,
	}, func(ctx context.Context, in *episodeIDInput) (*openOutput, error) {
		if err := s.openGuards(remoteAddrFromCtx(ctx)); err != nil {
			return nil, err
		}
		ep, err := s.getEpisodeOr404(ctx, in.EpisodeID)
		if err != nil {
			return nil, err
		}
		path, err := s.resolveEpisodeFile(ctx, ep)
		if err != nil {
			return nil, err
		}
		if err := s.openFile(ctx, path); err != nil {
			return nil, internalErr(s, "open episode in player", err)
		}
		return &openOutput{Body: OpenOut{Opened: true, Path: path}}, nil
	})

	huma.Register(api, huma.Operation{
		OperationID: "play_playlist_api_playlists_play_post",
		Method:      http.MethodPost,
		Path:        "/api/playlists/play",
		Summary:     "Play Playlist",
		Tags:        []string{"playback"},
		Middlewares: guard,
	}, func(ctx context.Context, in *playlistPlayInput) (*playlistOutput, error) {
		if err := s.openGuards(remoteAddrFromCtx(ctx)); err != nil {
			return nil, err
		}
		title, err := s.deps.Queries.GetTitle(ctx, in.Body.TitleID)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, errNotFound("Title not found")
		}
		if err != nil {
			return nil, internalErr(s, "get title", err)
		}
		fromEp, err := s.getEpisodeOr404(ctx, in.Body.FromEpisodeID)
		if err != nil {
			return nil, err
		}
		if fromEp.TitleID != title.ID {
			return nil, httpErr(http.StatusConflict, "Episode does not belong to this title")
		}
		episodes, err := s.deps.Queries.ListEpisodesByTitle(ctx, title.ID)
		if err != nil {
			return nil, internalErr(s, "list episodes", err)
		}
		completeIDs := map[int64]bool{}
		for _, ep := range episodes {
			jobs, jerr := s.deps.Queries.ListJobsForEpisode(ctx, sql.NullInt64{Int64: ep.ID, Valid: true})
			if jerr != nil {
				return nil, internalErr(s, "list episode jobs", jerr)
			}
			for _, j := range jobs {
				if j.Status == "complete" {
					completeIDs[ep.ID] = true
				}
			}
		}
		isDownloaded := func(ep sqlc.Episode) bool {
			return ep.Status == "downloaded" || completeIDs[ep.ID]
		}
		if !isDownloaded(fromEp) {
			return nil, httpErr(http.StatusConflict, "Episode is not downloaded")
		}
		sort.SliceStable(episodes, func(i, j int) bool {
			return episodeLessTV(episodes[i], episodes[j])
		})
		fromSeason, fromNull, fromNumber, fromID := episodeOrderKey(fromEp)
		items := []playback.PlaylistItem{}
		for _, ep := range episodes {
			if !isDownloaded(ep) {
				continue
			}
			sn, nn, nu, id := episodeOrderKey(ep)
			cmp := compareKeys(sn, nn, nu, id, fromSeason, fromNull, fromNumber, fromID)
			if cmp < 0 {
				continue
			}
			path, err := s.resolveEpisodeFile(ctx, ep)
			if err != nil {
				return nil, err
			}
			items = append(items, playback.PlaylistItem{EpisodeID: ep.ID, Path: path})
		}
		if len(items) == 0 {
			return nil, httpErr(http.StatusConflict, "No downloaded episodes to play")
		}
		result, err := s.deps.Playback.PlayPlaylist(ctx, items)
		if err != nil {
			if errors.Is(err, playback.ErrEpisodeNotFound) {
				return nil, errNotFound(fmt.Sprintf("Episode %d not found", items[0].EpisodeID))
			}
			if errors.Is(err, playback.ErrPlaySuperseded) {
				return nil, httpErr(http.StatusConflict, "Playback was superseded by a newer request")
			}
			return nil, internalErr(s, "open playlist in player", err)
		}
		return &playlistOutput{Body: PlaylistPlayOut{
			Mode: result.Mode, EpisodeIDs: result.EpisodeIDs,
			PlayerEpisodesStarted: result.PlayerEpisodesStarted,
			EpisodeID:             result.EpisodeID, ResumedFrom: result.ResumedFrom,
		}}, nil
	})

	huma.Register(api, huma.Operation{
		OperationID: "get_active_playback_api_playback_active_get",
		Method:      http.MethodGet,
		Path:        "/api/playback/active",
		Summary:     "Get Active Playback",
		Tags:        []string{"playback"},
	}, func(ctx context.Context, _ *struct{}) (*activeOutput, error) {
		return &activeOutput{Body: ActiveOut{Session: s.deps.Playback.Active()}}, nil
	})

	huma.Register(api, huma.Operation{
		OperationID: "set_progress_api_episodes__episode_id__progress_post",
		Method:      http.MethodPost,
		Path:        "/api/episodes/{episode_id}/progress",
		Summary:     "Set Episode Progress",
		Tags:        []string{"library"},
	}, func(ctx context.Context, in *progressInput) (*episodeOutput, error) {
		ep, err := s.getEpisodeOr404(ctx, in.EpisodeID)
		if err != nil {
			return nil, err
		}
		if err := s.deps.Queries.UpdateEpisodeProgress(ctx, sqlc.UpdateEpisodeProgressParams{
			ProgressSeconds: in.Body.ProgressSeconds, ID: ep.ID,
		}); err != nil {
			return nil, internalErr(s, "set progress", err)
		}
		got, err := s.deps.Queries.GetEpisode(ctx, ep.ID)
		if err != nil {
			return nil, internalErr(s, "reload episode", err)
		}
		return &episodeOutput{Body: episodeOutFrom(got)}, nil
	})

	huma.Register(api, huma.Operation{
		OperationID: "set_watched_api_episodes__episode_id__watched_post",
		Method:      http.MethodPost,
		Path:        "/api/episodes/{episode_id}/watched",
		Summary:     "Set Episode Watched",
		Tags:        []string{"library"},
	}, func(ctx context.Context, in *watchedInput) (*episodeOutput, error) {
		ep, err := s.getEpisodeOr404(ctx, in.EpisodeID)
		if err != nil {
			return nil, err
		}
		var watchedAt sql.NullTime
		if in.Body.Watched {
			watchedAt = sql.NullTime{Time: time.Now().UTC(), Valid: true}
		}
		if err := s.deps.Queries.SetEpisodeWatchedAt(ctx, sqlc.SetEpisodeWatchedAtParams{
			WatchedAt: watchedAt, ID: ep.ID,
		}); err != nil {
			return nil, internalErr(s, "set watched", err)
		}
		if in.Body.Watched && s.deps.Worker != nil {
			s.deps.Worker.NotifyWatched(ctx, ep.TitleID)
		}
		got, err := s.deps.Queries.GetEpisode(ctx, ep.ID)
		if err != nil {
			return nil, internalErr(s, "reload episode", err)
		}
		return &episodeOutput{Body: episodeOutFrom(got)}, nil
	})

	// make_primary: promote one copy of a duplicated episode/movie to
	// the primary copy. Siblings (same season+number for TV, all other
	// episode rows for movies) are hidden with status "superseded"
	// (their progress/watched transfer to the primary first: max
	// progress, earliest watched_at), so no schema change is needed
	// and the choice is reversible by promoting another copy.
	huma.Register(api, huma.Operation{
		OperationID: "make_primary_api_episodes__episode_id__make_primary_post",
		Method:      http.MethodPost,
		Path:        "/api/episodes/{episode_id}/make-primary",
		Summary:     "Make Episode Primary Copy",
		Tags:        []string{"library"},
	}, func(ctx context.Context, in *makePrimaryInput) (*episodeOutput, error) {
		ep, err := s.getEpisodeOr404(ctx, in.EpisodeID)
		if err != nil {
			return nil, err
		}
		var watchedTransferred bool
		err = s.withTxQueries(ctx, func(q *sqlc.Queries) error {
			title, terr := q.GetTitle(ctx, ep.TitleID)
			if terr != nil {
				return internalErr(s, "make primary: load title", terr)
			}
			all, lerr := q.ListEpisodesByTitle(ctx, ep.TitleID)
			if lerr != nil {
				return internalErr(s, "make primary: list episodes", lerr)
			}
			sameSeason := func(a, b sql.NullInt64) bool {
				return (a.Valid && b.Valid && a.Int64 == b.Int64) || (!a.Valid && !b.Valid)
			}
			var siblings []sqlc.Episode
			for _, other := range all {
				if other.ID == ep.ID || other.Status == "superseded" {
					continue
				}
				if title.Kind == "movie" {
					siblings = append(siblings, other)
					continue
				}
				if ep.Number.Valid && other.Number.Valid &&
					ep.Number.Int64 == other.Number.Int64 &&
					sameSeason(ep.SeasonNumber, other.SeasonNumber) {
					siblings = append(siblings, other)
				}
			}
			if len(siblings) == 0 {
				return nil
			}
			// Refuse while a sibling copy is queued/active: hiding
			// it would strand its job, whose completion would
			// resurrect the superseded row over the new primary.
			for _, sib := range siblings {
				jobs, jerr := q.ListIncompleteJobsByEpisode(ctx, sql.NullInt64{Int64: sib.ID, Valid: true})
				if jerr != nil {
					return internalErr(s, "make primary: list sibling jobs", jerr)
				}
				if len(jobs) > 0 {
					return httpErr(http.StatusConflict, "Another copy of this episode is still downloading. Wait for it to finish or cancel it before switching the primary copy.")
				}
			}
			transferred, perr := promoteEpisodeCopy(ctx, q, ep, siblings)
			if perr != nil {
				return internalErr(s, "make primary: promote copy", perr)
			}
			watchedTransferred = transferred
			return nil
		})
		if err != nil {
			return nil, err
		}
		if watchedTransferred && s.deps.Worker != nil {
			s.deps.Worker.NotifyWatched(ctx, ep.TitleID)
		}
		got, err := s.deps.Queries.GetEpisode(ctx, ep.ID)
		if err != nil {
			return nil, internalErr(s, "reload episode", err)
		}
		return &episodeOutput{Body: episodeOutFrom(got)}, nil
	})

	huma.Register(api, huma.Operation{
		OperationID: "set_title_watched_api_titles__title_id__watched_post",
		Method:      http.MethodPost,
		Path:        "/api/titles/{title_id}/watched",
		Summary:     "Set Title Watched",
		Tags:        []string{"library"},
	}, func(ctx context.Context, in *titleWatchedInput) (*seasonWatchedOutput, error) {
		if _, err := s.getTitleOr404(ctx, in.TitleID); err != nil {
			return nil, err
		}
		var watchedAt sql.NullTime
		if in.Body.Watched {
			watchedAt = sql.NullTime{Time: time.Now().UTC(), Valid: true}
		}
		updated, err := s.deps.Queries.SetAllEpisodesWatchedByTitle(ctx, sqlc.SetAllEpisodesWatchedByTitleParams{
			WatchedAt: watchedAt, TitleID: in.TitleID,
		})
		if err != nil {
			return nil, internalErr(s, "bulk watched", err)
		}
		if in.Body.Watched && s.deps.Worker != nil {
			s.deps.Worker.NotifyWatched(ctx, in.TitleID)
		}
		return &seasonWatchedOutput{Body: SeasonWatchedOut{Updated: updated, Watched: in.Body.Watched}}, nil
	})

	huma.Register(api, huma.Operation{
		OperationID: "set_season_watched_api_titles__title_id__seasons__season__watched_post",
		Method:      http.MethodPost,
		Path:        "/api/titles/{title_id}/seasons/{season}/watched",
		Summary:     "Set Season Watched",
		Tags:        []string{"library"},
	}, func(ctx context.Context, in *seasonWatchedInput) (*seasonWatchedOutput, error) {
		if _, err := s.getTitleOr404(ctx, in.TitleID); err != nil {
			return nil, err
		}
		var watchedAt sql.NullTime
		if in.Body.Watched {
			watchedAt = sql.NullTime{Time: time.Now().UTC(), Valid: true}
		}
		updated, err := s.deps.Queries.SetSeasonEpisodesWatched(ctx, sqlc.SetSeasonEpisodesWatchedParams{
			WatchedAt: watchedAt, TitleID: in.TitleID, SeasonNumber: sql.NullInt64{Int64: in.Season, Valid: true},
		})
		if err != nil {
			return nil, internalErr(s, "bulk season watched", err)
		}
		if in.Body.Watched && s.deps.Worker != nil {
			s.deps.Worker.NotifyWatched(ctx, in.TitleID)
		}
		return &seasonWatchedOutput{Body: SeasonWatchedOut{Updated: updated, Watched: in.Body.Watched}}, nil
	})

	huma.Register(api, huma.Operation{
		OperationID: "patch_title_api_titles__title_id__patch",
		Method:      http.MethodPatch,
		Path:        "/api/titles/{title_id}",
		Summary:     "Patch Title",
		Tags:        []string{"library"},
	}, func(ctx context.Context, in *titlePatchInput) (*titlePatchOutput, error) {
		title, err := s.getTitleOr404(ctx, in.TitleID)
		if err != nil {
			return nil, err
		}
		if err := s.deps.Queries.SetTitleAutoDownloadNext(ctx, sqlc.SetTitleAutoDownloadNextParams{
			AutoDownloadNext: in.Body.AutoDownloadNext, ID: title.ID,
		}); err != nil {
			return nil, internalErr(s, "patch title", err)
		}
		if in.Body.AutoDownloadNext && s.deps.Worker != nil {
			s.deps.Worker.NotifyWatched(ctx, title.ID)
		}
		return s.titleOutResponse(ctx, title.ID)
	})
}

// promoteEpisodeCopy aggregates history across ep + siblings (max
// progress, earliest watched_at), writes it to ep, restores a
// superseded ep's status from its download state, then supersedes
// siblings and clears their history. Returns true when a watched_at
// was transferred onto ep.
func promoteEpisodeCopy(ctx context.Context, q *sqlc.Queries, ep sqlc.Episode, siblings []sqlc.Episode) (bool, error) {
	progress := ep.ProgressSeconds
	watchedAt := ep.WatchedAt
	for _, sib := range siblings {
		if sib.ProgressSeconds > progress {
			progress = sib.ProgressSeconds
		}
		if sib.WatchedAt.Valid && (!watchedAt.Valid || sib.WatchedAt.Time.Before(watchedAt.Time)) {
			watchedAt = sib.WatchedAt
		}
	}
	if progress != ep.ProgressSeconds {
		if err := q.UpdateEpisodeProgress(ctx, sqlc.UpdateEpisodeProgressParams{
			ProgressSeconds: progress, ID: ep.ID,
		}); err != nil {
			return false, fmt.Errorf("transfer progress: %w", err)
		}
	}
	watchedTransferred := false
	if watchedAt.Valid && (!ep.WatchedAt.Valid || watchedAt.Time.Before(ep.WatchedAt.Time)) {
		if err := q.SetEpisodeWatchedAt(ctx, sqlc.SetEpisodeWatchedAtParams{
			WatchedAt: watchedAt, ID: ep.ID,
		}); err != nil {
			return false, fmt.Errorf("transfer watched: %w", err)
		}
		watchedTransferred = true
	}
	if ep.Status == "superseded" {
		// Promoting a previously hidden copy: restore the
		// status its download state implies.
		status := "available"
		jobs, jerr := q.ListCompleteJobsByEpisode(ctx, sql.NullInt64{Int64: ep.ID, Valid: true})
		if jerr != nil {
			return false, fmt.Errorf("list complete jobs: %w", jerr)
		}
		if len(jobs) > 0 {
			status = "downloaded"
		}
		if err := q.SetEpisodeStatus(ctx, sqlc.SetEpisodeStatusParams{
			Status: status, ID: ep.ID,
		}); err != nil {
			return false, fmt.Errorf("restore status: %w", err)
		}
	}
	for _, sib := range siblings {
		if err := q.SetEpisodeStatus(ctx, sqlc.SetEpisodeStatusParams{
			Status: "superseded", ID: sib.ID,
		}); err != nil {
			return false, fmt.Errorf("supersede sibling: %w", err)
		}
		if err := q.UpdateEpisodeProgress(ctx, sqlc.UpdateEpisodeProgressParams{
			ProgressSeconds: 0, ID: sib.ID,
		}); err != nil {
			return false, fmt.Errorf("clear sibling progress: %w", err)
		}
		if sib.WatchedAt.Valid {
			if err := q.SetEpisodeWatchedAt(ctx, sqlc.SetEpisodeWatchedAtParams{
				WatchedAt: sql.NullTime{}, ID: sib.ID,
			}); err != nil {
				return false, fmt.Errorf("clear sibling watched: %w", err)
			}
		}
	}
	return watchedTransferred, nil
}

// cancelNonTerminalEpisodeJobs cancels queued/active/paused download
// jobs for the given episodes via the worker. No-op without a worker.
func (s *Server) cancelNonTerminalEpisodeJobs(ctx context.Context, episodeIDs []int64) error {
	if s.deps.Worker == nil || s.deps.Queries == nil {
		return nil
	}
	var firstErr error
	for _, id := range episodeIDs {
		jobs, err := s.deps.Queries.ListCancellableJobsByEpisode(ctx, sql.NullInt64{Int64: id, Valid: true})
		if err != nil {
			if firstErr == nil {
				firstErr = fmt.Errorf("list cancellable jobs for episode %d: %w", id, err)
			}
			continue
		}
		for _, job := range jobs {
			if _, cerr := s.deps.Worker.CancelJob(ctx, job.ID); cerr != nil && firstErr == nil {
				firstErr = fmt.Errorf("cancel job %d: %w", job.ID, cerr)
			}
		}
	}
	return firstErr
}

func (s *Server) getTitleOr404(ctx context.Context, titleID int64) (sqlc.Title, error) {
	title, err := s.deps.Queries.GetTitle(ctx, titleID)
	if errors.Is(err, sql.ErrNoRows) {
		return sqlc.Title{}, errNotFound("Title not found")
	}
	return title, err
}

func (s *Server) titleOutResponse(ctx context.Context, titleID int64) (*titlePatchOutput, error) {
	detail, err := s.getTitleDetail(ctx, titleID)
	if err != nil {
		return nil, err
	}
	base := detail.Body.TitleOut
	return &titlePatchOutput{Body: base}, nil
}

func compareKeys(aSeason int64, aNull bool, aNumber, aID int64, bSeason int64, bNull bool, bNumber, bID int64) int {
	if aSeason != bSeason {
		if aSeason < bSeason {
			return -1
		}
		return 1
	}
	if aNull != bNull {
		if bNull {
			return -1
		}
		return 1
	}
	if aNumber != bNumber {
		if aNumber < bNumber {
			return -1
		}
		return 1
	}
	switch {
	case aID < bID:
		return -1
	case aID > bID:
		return 1
	default:
		return 0
	}
}

func episodeLessTV(a, b sqlc.Episode) bool {
	return compareEpisodeOrder(a, b) < 0
}

func compareEpisodeOrder(a, b sqlc.Episode) int {
	sa, na, nu, ia := episodeOrderKey(a)
	sb, nb, nv, ib := episodeOrderKey(b)
	return compareKeys(sa, na, nu, ia, sb, nb, nv, ib)
}

// openFile launches the OS default handler for a path (Deps seam).
func (s *Server) openFile(ctx context.Context, path string) error {
	if s.deps.OpenFile != nil {
		return s.deps.OpenFile(path)
	}
	return playback.DefaultLaunchFallback(ctx, path)
}
