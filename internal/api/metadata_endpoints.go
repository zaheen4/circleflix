package api

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"image"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"

	"github.com/danielgtaylor/huma/v2"

	"github.com/zaheen4/circleflix/internal/config"
	"github.com/zaheen4/circleflix/internal/db/sqlc"
	"github.com/zaheen4/circleflix/internal/downloads"
	"github.com/zaheen4/circleflix/internal/metadata"
	"github.com/zaheen4/circleflix/internal/scraper"
)

// EnrichOut mirrors schemas.EnrichOut.
type EnrichOut struct {
	Status string `json:"status"`
}

// PosterFallbackOut mirrors schemas.PosterFallbackOut.
type PosterFallbackOut struct {
	PosterRelpath *string `json:"poster_relpath"`
	SourcePostID  *int64  `json:"source_post_id"`
}

type matchInput struct {
	TitleID int64 `path:"title_id"`
	Body    struct {
		Candidate metadataCandidate `json:"candidate" doc:"Chosen metadata candidate"`
	}
}

type enrichInput struct {
	TitleID int64 `path:"title_id"`
}

type enrichOutput struct{ Body EnrichOut }
type posterFallbackOutput struct{ Body PosterFallbackOut }
type matchOutput struct{ Body TitleDetailOut }

func registerMetadataEndpoints(api huma.API, s *Server) {
	huma.Register(api, huma.Operation{
		OperationID: "match_title_api_titles__title_id__match_post",
		Method:      http.MethodPost,
		Path:        "/api/titles/{title_id}/match",
		Summary:     "Match Title",
		Tags:        []string{"library"},
	}, func(ctx context.Context, in *matchInput) (*matchOutput, error) {
		title, err := s.getTitleOr404(ctx, in.TitleID)
		if err != nil {
			return nil, err
		}
		candidate := in.Body.Candidate
		// Serialize guard+apply with add-time auto-match: external
		// IDs have no unique index, so the check-then-apply sequence
		// needs the lock to mean anything.
		s.metadataApplyMu.Lock()
		defer s.metadataApplyMu.Unlock()
		// Collision guard: an external id may belong to only one title
		// (re-matching this title to its own id is fine).
		var holder *sqlc.Title
		switch candidate.ExternalSource {
		case "tvmaze":
			found, ferr := s.deps.Queries.GetTitleByExternalID(ctx, sql.NullInt64{Int64: candidate.ExternalID, Valid: true})
			if ferr == nil && found.ID != title.ID {
				holder = &found
			} else if ferr != nil && !errors.Is(ferr, sql.ErrNoRows) {
				return nil, internalErr(s, "match collision check", ferr)
			}
		case "tmdb":
			found, ferr := s.deps.Queries.GetTitleByTMDBID(ctx, sql.NullInt64{Int64: candidate.ExternalID, Valid: true})
			if ferr == nil && found.ID != title.ID {
				holder = &found
			} else if ferr != nil && !errors.Is(ferr, sql.ErrNoRows) {
				return nil, internalErr(s, "match collision check", ferr)
			}
		}
		if holder != nil {
			return nil, httpErr(http.StatusConflict, fmt.Sprintf("This %s title is already in your library as %s", candidate.ExternalSource, holder.Name))
		}
		// Re-matching to a different identity replaces wholesale
		// (other provider ID cleared, artwork cleared unless the new
		// candidate's downloads succeed); first-time matches preserve
		// blanks as before.
		isRematch := false
		if title.TvmazeID.Valid || title.TmdbID.Valid {
			switch candidate.ExternalSource {
			case "tvmaze":
				isRematch = !title.TvmazeID.Valid || title.TvmazeID.Int64 != candidate.ExternalID || title.TmdbID.Valid
			case "tmdb":
				isRematch = !title.TmdbID.Valid || title.TmdbID.Int64 != candidate.ExternalID || title.TvmazeID.Valid
			}
		}
		if isRematch {
			// Atomic claim: blocks a concurrent enrichment spawn
			// for the rest of the rematch (Load-then-Store raced).
			if _, busy := s.enrichRunning.LoadOrStore(title.ID, true); busy {
				return nil, httpErr(http.StatusConflict, "Enrichment is running for this title — try matching again in a moment")
			}
			defer s.enrichRunning.Delete(title.ID)
		}
		if err := s.applyCandidateMode(ctx, title.ID, &candidate, isRematch,
			&candidateIdentity{name: candidate.Name, year: candidate.Year}); err != nil {
			return nil, internalErr(s, "apply candidate", err)
		}
		if isRematch {
			if err := s.deps.Queries.ClearEpisodeEnrichmentByTitle(ctx, title.ID); err != nil {
				return nil, internalErr(s, "clear episode enrichment", err)
			}
		}
		detail, err := s.getTitleDetail(ctx, title.ID)
		if err != nil {
			return nil, err
		}
		return &matchOutput{Body: detail.Body}, nil
	})

	huma.Register(api, huma.Operation{
		OperationID:   "enrich_title_api_titles__title_id__enrich_post",
		Method:        http.MethodPost,
		Path:          "/api/titles/{title_id}/enrich",
		Summary:       "Enrich Title",
		Tags:          []string{"library"},
		DefaultStatus: http.StatusAccepted,
	}, func(ctx context.Context, in *enrichInput) (*enrichOutput, error) {
		title, err := s.getTitleOr404(ctx, in.TitleID)
		if err != nil {
			return nil, err
		}
		if !title.TvmazeID.Valid {
			return nil, httpErr(http.StatusConflict, "title has no TVmaze match yet")
		}
		if _, busy := s.enrichRunning.Load(title.ID); busy {
			return &enrichOutput{Body: EnrichOut{Status: "already_running"}}, nil
		}
		if s.metadataComplete(ctx, title) {
			return &enrichOutput{Body: EnrichOut{Status: "already_complete"}}, nil
		}
		if s.deps.Worker != nil && !s.deps.Worker.IsIdle() {
			return &enrichOutput{Body: EnrichOut{Status: "skipped_busy"}}, nil
		}
		if s.batteryLowNow() {
			return &enrichOutput{Body: EnrichOut{Status: "skipped_battery"}}, nil
		}
		if _, busy := s.enrichRunning.LoadOrStore(title.ID, true); busy {
			return &enrichOutput{Body: EnrichOut{Status: "already_running"}}, nil
		}
		go func(titleID int64) {
			defer s.enrichRunning.Delete(titleID)
			s.runLazyEnrichment(context.Background(), titleID)
		}(title.ID)
		return &enrichOutput{Body: EnrichOut{Status: "scheduled"}}, nil
	})

	huma.Register(api, huma.Operation{
		OperationID: "poster_fallback_api_titles__title_id__poster_fallback_post",
		Method:      http.MethodPost,
		Path:        "/api/titles/{title_id}/poster-fallback",
		Summary:     "Poster Fallback",
		Tags:        []string{"library"},
	}, func(ctx context.Context, in *enrichInput) (*posterFallbackOutput, error) {
		title, err := s.getTitleOr404(ctx, in.TitleID)
		if err != nil {
			return nil, err
		}
		if title.PosterRelpath.Valid && title.PosterRelpath.String != "" && posterFileExists(s.deps.Config, title.PosterRelpath.String) {
			existing := title.PosterRelpath.String
			return &posterFallbackOutput{Body: PosterFallbackOut{PosterRelpath: &existing}}, nil
		}
		if title.PosterRelpath.Valid && title.PosterRelpath.String != "" {
			// Relpath set but the file is gone (state dir moved or
			// partially restored): first re-download in place from
			// TVmaze by stored show ID (deterministic, same
			// filename); failing that, heal through the CircleFTP
			// fallback with the stale relpath cleared for its
			// guards. A failed heal leaves the relpath untouched.
			if healed, ok := s.healPosterFromTVmaze(ctx, title); ok {
				return &posterFallbackOutput{Body: PosterFallbackOut{PosterRelpath: &healed}}, nil
			}
			title.PosterRelpath = sql.NullString{}
		}
		relpath, postID := s.ensurePostFallback(ctx, title)
		return &posterFallbackOutput{Body: PosterFallbackOut{PosterRelpath: relpath, SourcePostID: postID}}, nil
	})
}

// posterFileExists reports whether the artwork file a stored
// relpath points at is present and decodable in the posters dir.
// A nil config (unusual wiring) preserves the legacy
// assume-present behaviour.
func posterFileExists(cfg *config.Config, relpath string) bool {
	if cfg == nil {
		return true
	}
	full := filepath.Join(cfg.PostersDir(), filepath.Base(relpath))
	info, err := os.Stat(full)
	if err != nil || info.IsDir() || info.Size() == 0 {
		return false
	}
	f, err := os.Open(full)
	if err != nil {
		return false
	}
	defer func() { _ = f.Close() }()
	_, _, err = image.DecodeConfig(f)
	return err == nil
}

// healPosterFromTVmaze re-downloads a missing poster file from
// TVmaze by the title's stored show ID. Downloads land as JPEG
// (see DownscaleImageBytes), so a non-.jpg stored basename is
// normalized to .jpg and the relpath updated to match. Returns
// the relpath to serve; ok=false when no TVmaze identity/image
// is available or the download/repoint fails.
func (s *Server) healPosterFromTVmaze(ctx context.Context, title sqlc.Title) (string, bool) {
	if !title.TvmazeID.Valid || s.deps.TVmaze == nil || s.deps.Config == nil {
		return "", false
	}
	show, err := s.deps.TVmaze.Show(ctx, title.TvmazeID.Int64)
	if err != nil || show == nil || show.PosterURL == nil || *show.PosterURL == "" {
		return "", false
	}
	base := filepath.Base(title.PosterRelpath.String)
	destName := strings.TrimSuffix(base, filepath.Ext(base)) + ".jpg"
	dest := filepath.Join(s.deps.Config.PostersDir(), destName)
	if !metadata.DownloadImage(ctx, *show.PosterURL, dest) {
		return "", false
	}
	if destName == base {
		return title.PosterRelpath.String, true
	}
	relpath := "data/posters/" + destName
	if err := s.deps.Queries.UpdateTitlePosterRelpath(ctx, sqlc.UpdateTitlePosterRelpathParams{
		PosterRelpath: sql.NullString{String: relpath, Valid: true}, ID: title.ID,
	}); err != nil {
		s.deps.Logger.Warn("poster heal: repoint relpath failed", "title_id", title.ID, "error", err)
		return "", false
	}
	return relpath, true
}

// metadataComplete mirrors library._is_metadata_complete for one title.
func (s *Server) metadataComplete(ctx context.Context, title sqlc.Title) bool {
	genres := coerceGenres(title.Genres)
	if len(genres) == 0 {
		return false
	}
	if title.Kind == "movie" {
		return true
	}
	episodes, err := s.deps.Queries.ListEpisodesByTitle(ctx, title.ID)
	if err != nil {
		return false
	}
	for _, ep := range episodes {
		if ep.RuntimeSeconds.Valid {
			return true
		}
	}
	return false
}

// batteryLowNow mirrors library._battery_low_now (settings-gated).
func (s *Server) batteryLowNow() bool {
	if s.deps.Config != nil && !s.deps.Config.PauseOnLowBattery {
		return false
	}
	capacity, discharging := downloads.ReadBattery("")
	return downloads.BatteryIsLow(capacity, discharging)
}

// runLazyEnrichment mirrors library._run_lazy_enrichment (background,
// never raises): scalar genres/rating, per-episode name/airdate/
// runtime, episode still downloads, then the TMDB backdrop backfill.
func (s *Server) runLazyEnrichment(ctx context.Context, titleID int64) {
	title, err := s.deps.Queries.GetTitle(ctx, titleID)
	if err != nil {
		return
	}
	if !title.TvmazeID.Valid {
		return
	}
	if s.metadataComplete(ctx, title) {
		return
	}
	if s.deps.Worker != nil && !s.deps.Worker.IsIdle() {
		return
	}
	if s.batteryLowNow() {
		return
	}
	genres := coerceGenres(title.Genres)
	var lazyIMDbID *string
	if len(genres) == 0 || !title.Rating.Valid {
		show, err := s.deps.TVmaze.Show(ctx, title.TvmazeID.Int64)
		if err == nil && show != nil {
			lazyIMDbID = show.IMDbID
			changed := false
			if len(genres) == 0 && len(show.Genres) > 0 {
				genres = show.Genres
				changed = true
			}
			var rating sql.NullFloat64
			if title.Rating.Valid {
				rating = title.Rating
			} else if show.Rating != nil {
				rating = sql.NullFloat64{Float64: *show.Rating, Valid: true}
				changed = true
			}
			if changed {
				genreJSON, _ := jsonMarshalStrings(genres)
				if err := s.deps.Queries.UpdateTitleGenresRating(ctx, sqlc.UpdateTitleGenresRatingParams{
					Genres: genreJSON, Rating: rating, ID: title.ID,
				}); err != nil {
					s.deps.Logger.Warn("lazy enrichment: genre/rating update failed", "title_id", titleID, "error", err)
				}
			}
		}
	}
	episodes, err := s.deps.TVmaze.Episodes(ctx, title.TvmazeID.Int64)
	if err != nil {
		s.deps.Logger.Warn("lazy enrichment: TVmaze episodes fetch failed", "title_id", titleID, "error", err)
		return
	}
	// Re-validate before writing episode rows: a re-match may have
	// replaced the TVmaze identity while the fetch was in flight.
	if fresh, ferr := s.deps.Queries.GetTitle(ctx, titleID); ferr != nil || !fresh.TvmazeID.Valid || fresh.TvmazeID.Int64 != title.TvmazeID.Int64 {
		return
	}
	for _, meta := range episodes {
		if meta.Season == nil || meta.Number == nil {
			continue
		}
		var name, airdate sql.NullString
		var runtime sql.NullInt64
		if meta.Name != nil {
			name = sql.NullString{String: *meta.Name, Valid: true}
		}
		if meta.Airdate != nil {
			airdate = sql.NullString{String: *meta.Airdate, Valid: true}
		}
		if meta.RuntimeSeconds != nil {
			runtime = sql.NullInt64{Int64: *meta.RuntimeSeconds, Valid: true}
		}
		if err := s.deps.Queries.UpdateEpisodeEnrichmentBySeasonNumber(ctx, sqlc.UpdateEpisodeEnrichmentBySeasonNumberParams{
			Name: name, Airdate: airdate, RuntimeSeconds: runtime,
			TitleID: title.ID, SeasonNumber: sql.NullInt64{Int64: *meta.Season, Valid: true}, Number: sql.NullInt64{Int64: *meta.Number, Valid: true},
		}); err != nil {
			s.deps.Logger.Warn("lazy enrichment: episode update failed", "title_id", titleID, "error", err)
			return
		}
	}
	s.enrichEpisodeThumbs(ctx, title, episodes)
	s.ensureTMDBBackdrop(ctx, title, lazyIMDbID)
}

// enrichEpisodeThumbs mirrors the still downloads in
// _enrich_episodes_with_tvmaze: episodes whose thumb_relpath does
// not already name ep-<tvmaze-id>.jpg get the still downloaded to
// the posters dir. Downloads run on a bounded goroutine pool
// (4 workers — the stills are small image-CDN fetches, IO-bound,
// and Python bounded the same batch at 4); DB updates ride the
// sql.DB pool. The busy/battery guard is consulted once before
// the batch; a tripped guard skips stills only. Every per-item
// failure is logged and swallowed.
func (s *Server) enrichEpisodeThumbs(ctx context.Context, title sqlc.Title, metas []metadata.EpisodeMeta) {
	if s.deps.Config == nil {
		return
	}
	dbEpisodes, err := s.deps.Queries.ListEpisodesByTitle(ctx, title.ID)
	if err != nil {
		s.deps.Logger.Warn("lazy enrichment: episode list for thumbs failed", "title_id", title.ID, "error", err)
		return
	}
	type pending struct {
		episodeID int64
		imageURL  string
		external  int64
	}
	var pend []pending
	for _, meta := range metas {
		if meta.ImageURL == nil || meta.ExternalID == nil || meta.Season == nil || meta.Number == nil {
			continue
		}
		expected := fmt.Sprintf("ep-%d.jpg", *meta.ExternalID)
		for _, ep := range dbEpisodes {
			if !ep.SeasonNumber.Valid || !ep.Number.Valid {
				continue
			}
			if ep.SeasonNumber.Int64 != *meta.Season || ep.Number.Int64 != *meta.Number {
				continue
			}
			existing := ""
			if ep.ThumbRelpath.Valid {
				existing = ep.ThumbRelpath.String
			}
			if path.Base(existing) != expected {
				pend = append(pend, pending{episodeID: ep.ID, imageURL: *meta.ImageURL, external: *meta.ExternalID})
			}
			break
		}
	}
	if len(pend) == 0 {
		return
	}
	if s.deps.Worker != nil && !s.deps.Worker.IsIdle() || s.batteryLowNow() {
		s.deps.Logger.Info("lazy enrichment: skipping episode still downloads (guard tripped)", "title_id", title.ID)
		return
	}
	postersDir := s.deps.Config.PostersDir()
	const thumbWorkers = 4
	jobs := make(chan pending)
	var wg sync.WaitGroup
	for i := 0; i < thumbWorkers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for p := range jobs {
				dest := filepath.Join(postersDir, fmt.Sprintf("ep-%d.jpg", p.external))
				if !metadata.DownloadImage(ctx, p.imageURL, dest) {
					s.deps.Logger.Warn("lazy enrichment: episode still download failed", "title_id", title.ID, "episode_id", p.episodeID)
					continue
				}
				relpath := fmt.Sprintf("posters/ep-%d.jpg", p.external)
				if err := s.deps.Queries.UpdateEpisodeThumbRelpath(ctx, sqlc.UpdateEpisodeThumbRelpathParams{
					ThumbRelpath: sql.NullString{String: relpath, Valid: true}, ID: p.episodeID,
				}); err != nil {
					s.deps.Logger.Warn("lazy enrichment: episode thumb update failed", "title_id", title.ID, "episode_id", p.episodeID, "error", err)
				}
			}
		}()
	}
	for _, p := range pend {
		jobs <- p
	}
	close(jobs)
	wg.Wait()
}

// ensureTMDBBackdrop mirrors matcher.ensure_tmdb_backdrop: TV titles
// without a backdrop get one from TMDB (key-gated inside the client
// methods), resolving the TMDB id from the title or via the IMDb id
// (lazyIMDbID from the show fetch, else a TVmaze show fetch). Every
// failure is logged and swallowed.
func (s *Server) ensureTMDBBackdrop(ctx context.Context, title sqlc.Title, lazyIMDbID *string) {
	if title.BackdropRelpath.Valid && title.BackdropRelpath.String != "" {
		return
	}
	if title.Kind != "tv" || s.deps.Config == nil || s.deps.TMDB == nil {
		return
	}
	var tmdbID int64
	resolved := false
	var backdropPath *string
	if title.TmdbID.Valid {
		tmdbID = title.TmdbID.Int64
		backdropPath = s.deps.TMDB.FetchBackdropPath(ctx, "tv", tmdbID)
	} else {
		imdbID := ""
		if lazyIMDbID != nil {
			imdbID = *lazyIMDbID
		}
		if imdbID == "" && title.TvmazeID.Valid && s.deps.TVmaze != nil {
			if show, err := s.deps.TVmaze.Show(ctx, title.TvmazeID.Int64); err == nil && show != nil && show.IMDbID != nil {
				imdbID = *show.IMDbID
			}
		}
		if imdbID == "" {
			return
		}
		result := s.deps.TMDB.FindResult(ctx, "tv", imdbID)
		if result == nil {
			return
		}
		id, ok := result["id"].(float64)
		if !ok {
			return
		}
		tmdbID = int64(id)
		resolved = true
		if p, ok := result["backdrop_path"].(string); ok && p != "" {
			backdropPath = &p
		} else {
			backdropPath = s.deps.TMDB.FetchBackdropPath(ctx, "tv", tmdbID)
		}
	}
	if backdropPath == nil || *backdropPath == "" {
		return
	}
	imageURL := metadata.ImageURL(backdropPath, "w500")
	if imageURL == nil {
		return
	}
	dest := filepath.Join(s.deps.Config.PostersDir(), fmt.Sprintf("tmdb-%d-backdrop.jpg", tmdbID))
	if !metadata.DownloadImage(ctx, *imageURL, dest) {
		s.deps.Logger.Warn("lazy enrichment: TMDB backdrop download failed", "title_id", title.ID, "tmdb_id", tmdbID)
		return
	}
	relpath := fmt.Sprintf("posters/tmdb-%d-backdrop.jpg", tmdbID)
	if err := s.deps.Queries.UpdateTitleBackdropRelpath(ctx, sqlc.UpdateTitleBackdropRelpathParams{
		BackdropRelpath: sql.NullString{String: relpath, Valid: true}, ID: title.ID,
	}); err != nil {
		s.deps.Logger.Warn("lazy enrichment: backdrop update failed", "title_id", title.ID, "error", err)
		return
	}
	if resolved {
		if err := s.deps.Queries.UpdateTitleTmdbID(ctx, sqlc.UpdateTitleTmdbIDParams{
			TmdbID: sql.NullInt64{Int64: tmdbID, Valid: true}, ID: title.ID,
		}); err != nil {
			s.deps.Logger.Warn("lazy enrichment: tmdb id update failed", "title_id", title.ID, "error", err)
		}
	}
}

func jsonMarshalStrings(values []string) (string, error) {
	quoted := make([]string, len(values))
	for i, v := range values {
		quoted[i] = fmt.Sprintf("%q", v)
	}
	return "[" + strings.Join(quoted, ",") + "]", nil
}

// ensurePostFallback mirrors posts.ensure_poster_from_posts_search,
// expanded: exact-match name search, then poster + cover (backdrop)
// downloads, synopsis from the post description, and movie runtime
// from the post watchTime label — all from the one matched CircleFTP
// post, needing no TMDB/TVmaze key. Blank title fields only are
// filled; every failure is swallowed (nil, nil) except that
// poster-less results still keep any synopsis/runtime fills. The
// returned relpath/postID describe the poster outcome for the
// poster-fallback endpoint.
func (s *Server) ensurePostFallback(ctx context.Context, title sqlc.Title) (*string, *int64) {
	query := strings.TrimSpace(title.Name)
	if title.Year.Valid {
		query += fmt.Sprintf(" %d", title.Year.Int64)
	}
	results, err := s.deps.Scraper.SearchPosts(ctx, query)
	if err != nil {
		s.deps.Logger.Warn("CircleFTP post fallback name-search failed", "title_id", title.ID, "error", err)
		return nil, nil
	}
	match := findExactPostMatch(title, results)
	if match == nil {
		return nil, nil
	}
	// Best-effort detail fetch for cover/metaData/watchTime; the
	// search summary already carries synopsis + watchTime.
	var detail map[string]any
	if d, derr := s.deps.Scraper.FetchPostDetail(ctx, fmt.Sprint(match.PostID)); derr == nil {
		detail = d
	} else {
		s.deps.Logger.Warn("CircleFTP post fallback detail fetch failed", "title_id", title.ID, "post_id", match.PostID, "error", derr)
	}
	detailString := func(key string) string {
		if detail == nil {
			return ""
		}
		if v, ok := detail[key].(string); ok {
			return strings.TrimSpace(v)
		}
		return ""
	}
	if s.deps.Config != nil {
		postersDir := s.deps.Config.PostersDir()
		var posterRelpath *string
		if match.ImageFilename != nil && (!title.PosterRelpath.Valid || title.PosterRelpath.String == "") {
			if rel, ok := s.writePostImage(ctx, postersDir, *match.ImageFilename, fmt.Sprintf("circleftp-%d.jpg", match.PostID)); ok {
				if err := s.deps.Queries.UpdateTitlePosterRelpath(ctx, sqlc.UpdateTitlePosterRelpathParams{
					PosterRelpath: sql.NullString{String: rel, Valid: true}, ID: title.ID,
				}); err != nil {
					s.deps.Logger.Warn("CircleFTP post fallback poster commit failed", "title_id", title.ID, "error", err)
				} else {
					posterRelpath = &rel
				}
			}
		}
		if !title.BackdropRelpath.Valid || title.BackdropRelpath.String == "" {
			if cover := scraper.ValidImageFilename(detailString("cover")); cover != nil {
				if rel, ok := s.writePostImage(ctx, postersDir, *cover, fmt.Sprintf("circleftp-%d-backdrop.jpg", match.PostID)); ok {
					if err := s.deps.Queries.UpdateTitleBackdropRelpath(ctx, sqlc.UpdateTitleBackdropRelpathParams{
						BackdropRelpath: sql.NullString{String: rel, Valid: true}, ID: title.ID,
					}); err != nil {
						s.deps.Logger.Warn("CircleFTP post fallback backdrop commit failed", "title_id", title.ID, "error", err)
					}
				}
			}
		}
		// Synopsis + runtime fills proceed even if artwork failed.
		synopsisText := detailString("metaData")
		if synopsisText == "" && match.Synopsis != nil {
			synopsisText = *match.Synopsis
		}
		if (!title.Synopsis.Valid || title.Synopsis.String == "") && synopsisText != "" {
			if stripped := metadata.StripHTML(&synopsisText); stripped != nil && *stripped != "" {
				if err := s.deps.Queries.UpdateTitleSynopsis(ctx, sqlc.UpdateTitleSynopsisParams{
					Synopsis: sql.NullString{String: *stripped, Valid: true}, ID: title.ID,
				}); err != nil {
					s.deps.Logger.Warn("CircleFTP post fallback synopsis commit failed", "title_id", title.ID, "error", err)
				}
			}
		}
		if title.Kind == "movie" {
			watchText := detailString("watchTime")
			if watchText == "" && match.WatchTime != nil {
				watchText = *match.WatchTime
			}
			if secs := parseWatchTime(watchText); secs > 0 {
				if err := s.deps.Queries.SetMovieRuntimeByTitle(ctx, sqlc.SetMovieRuntimeByTitleParams{
					RuntimeSeconds: sql.NullInt64{Int64: secs, Valid: true}, TitleID: title.ID,
				}); err != nil {
					s.deps.Logger.Warn("CircleFTP post fallback runtime commit failed", "title_id", title.ID, "error", err)
				}
			}
		}
		if posterRelpath != nil {
			postID := match.PostID
			return posterRelpath, &postID
		}
		return nil, nil
	}
	return nil, nil
}

// writePostImage downloads an uploads image and atomically writes it
// under postersDir, returning its data/posters relpath.
func (s *Server) writePostImage(ctx context.Context, postersDir, imageFilename, destName string) (string, bool) {
	data, ok := s.deps.Scraper.FetchPosterBytes(ctx, imageFilename)
	if !ok {
		return "", false
	}
	data = metadata.DownscaleImageBytes(data)
	if err := os.MkdirAll(postersDir, 0o755); err != nil {
		return "", false
	}
	dest := filepath.Join(postersDir, destName)
	tmpFile, err := os.CreateTemp(postersDir, "."+destName+".*.tmp")
	if err != nil {
		return "", false
	}
	tmp := tmpFile.Name()
	if _, err := tmpFile.Write(data); err != nil {
		_ = tmpFile.Close()
		_ = os.Remove(tmp)
		return "", false
	}
	if err := tmpFile.Close(); err != nil {
		_ = os.Remove(tmp)
		return "", false
	}
	if err := os.Rename(tmp, dest); err != nil {
		_ = os.Remove(tmp)
		return "", false
	}
	return "data/posters/" + destName, true
}

var (
	watchHoursRe = regexp.MustCompile(`(\d+)\s*h`)
	watchMinsRe  = regexp.MustCompile(`(\d+)\s*m`)
)

// parseWatchTime parses a post watchTime label ("2h 49m", "45m") into
// seconds; 0 when no component is present.
func parseWatchTime(text string) int64 {
	var total int64
	if m := watchHoursRe.FindStringSubmatch(text); m != nil {
		if h, err := strconv.ParseInt(m[1], 10, 64); err == nil {
			total += h * 3600
		}
	}
	if m := watchMinsRe.FindStringSubmatch(text); m != nil {
		if mins, err := strconv.ParseInt(m[1], 10, 64); err == nil {
			total += mins * 60
		}
	}
	return total
}

var tvPostTypes = map[string]bool{"series": true, "tv": true, "show": true}
var moviePostTypes = map[string]bool{"singleVideo": true, "multiFile": true, "multiVideo": true}

// findExactPostMatch mirrors posts.find_exact_post_match: normalized name
// equal, year compatible, post type compatible with the title kind.
func findExactPostMatch(title sqlc.Title, results []scraper.PostSummary) *scraper.PostSummary {
	target := metadata.NormalizeName(title.Name)
	if target == "" {
		return nil
	}
	var allowed map[string]bool
	switch title.Kind {
	case "tv":
		allowed = tvPostTypes
	case "movie":
		allowed = moviePostTypes
	default:
		return nil
	}
	resultYearMatches := func(resultYear *string, year sql.NullInt64) bool {
		if !year.Valid {
			return true
		}
		text := ""
		if resultYear != nil {
			text = strings.TrimSpace(*resultYear)
		}
		// CircleFTP sometimes lists a neighbouring year (festival vs
		// release): accept ±1 alongside the exact normalized-name and
		// kind-type requirements.
		if len(text) < 4 {
			return false
		}
		postYear, err := strconv.ParseInt(text[:4], 10, 64)
		if err != nil {
			return false
		}
		diff := postYear - year.Int64
		return diff >= -1 && diff <= 1
	}
	for i := range results {
		result := results[i]
		if metadata.NormalizeName(result.Name) != target {
			continue
		}
		if !resultYearMatches(result.Year, title.Year) {
			continue
		}
		if !allowed[strings.TrimSpace(result.Type)] {
			continue
		}
		return &results[i]
	}
	return nil
}
