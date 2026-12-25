package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/zaheen4/circleflix/internal/db/sqlc"
	"github.com/zaheen4/circleflix/internal/downloads"
	"github.com/zaheen4/circleflix/internal/metadata"
	"github.com/zaheen4/circleflix/internal/scraper"
)

// DeleteTitleOut mirrors schemas.DeleteTitleOut.
type DeleteTitleOut struct {
	Deleted      bool  `json:"deleted"`
	FilesDeleted int64 `json:"files_deleted"`
}

// DeleteFilesOut mirrors schemas.DeleteFilesOut.
type DeleteFilesOut struct {
	DeletedFiles int64   `json:"deleted_files"`
	FreedBytes   int64   `json:"freed_bytes"`
	Skipped      int64   `json:"skipped"`
	EpisodeIDs   []int64 `json:"episode_ids"`
}

type deleteTitleOutput struct{ Body DeleteTitleOut }
type deleteFilesOutput struct{ Body DeleteFilesOut }

type addTitleInput struct {
	Body struct {
		SourceURL         string             `json:"source_url" doc:"CircleFTP source URL" minLength:"1"`
		Quality           *string            `json:"quality,omitempty" nullable:"true"`
		MetadataCandidate *metadataCandidate `json:"metadata_candidate,omitempty"`
		AsSeparateTitle   *bool              `json:"as_separate_title,omitempty"`
	}
}

// metadataCandidate is the request-side add payload (MetadataCandidateOut
// subset of fields used by the server).
type metadataCandidate struct {
	ExternalSource string   `json:"external_source" enum:"tvmaze,tmdb"`
	ExternalID     int64    `json:"external_id"`
	Name           string   `json:"name"`
	Year           *int64   `json:"year,omitempty" nullable:"true"`
	PosterURL      *string  `json:"poster_url,omitempty" nullable:"true"`
	Overview       *string  `json:"overview,omitempty" nullable:"true"`
	BackdropURL    *string  `json:"backdrop_url,omitempty" nullable:"true"`
	Genres         []string `json:"genres,omitempty"`
	Rating         *float64 `json:"rating,omitempty" nullable:"true"`
}

type addTitleOutput struct {
	Status int `yaml:"-"`
	Body   TitleDetailOut
}

type deleteFilesInput struct {
	Body struct {
		Scope   string `json:"scope" enum:"watched,unwatched" doc:"watched or unwatched partition"`
		TitleID *int64 `json:"title_id,omitempty" nullable:"true"`
		Season  *int64 `json:"season,omitempty" nullable:"true"`
	}
}

func (o *addTitleOutput) GetStatus() int { return o.Status }

func registerLibraryWrites(api huma.API, s *Server) {
	huma.Register(api, huma.Operation{
		OperationID: "add_title_api_titles_post",
		Method:      http.MethodPost,
		Path:        "/api/titles",
		Summary:     "Add Title",
		Tags:        []string{"library"},
	}, func(ctx context.Context, in *addTitleInput) (*addTitleOutput, error) {
		return s.addTitle(ctx, in)
	})

	huma.Register(api, huma.Operation{
		OperationID: "delete_title_api_titles__title_id__delete",
		Method:      http.MethodDelete,
		Path:        "/api/titles/{title_id}",
		Summary:     "Delete Title",
		Tags:        []string{"library"},
	}, func(ctx context.Context, in *deleteTitleInput) (*deleteTitleOutput, error) {
		out, err := s.deleteTitle(ctx, in.TitleID, in.DeleteFiles)
		if err != nil {
			return nil, err
		}
		return &deleteTitleOutput{Body: *out}, nil
	})

	huma.Register(api, huma.Operation{
		OperationID: "delete_files_api_library_delete_files_post",
		Method:      http.MethodPost,
		Path:        "/api/library/delete-files",
		Summary:     "Delete Files",
		Tags:        []string{"library"},
	}, func(ctx context.Context, in *deleteFilesInput) (*deleteFilesOutput, error) {
		if in.Body.Season != nil && in.Body.TitleID == nil {
			return nil, errUnprocessable("season scopes within a title; supply title_id")
		}
		if in.Body.TitleID != nil {
			if _, err := s.getTitleOr404(ctx, *in.Body.TitleID); err != nil {
				return nil, err
			}
		}
		if in.Body.Scope != "watched" && in.Body.Scope != "unwatched" {
			return nil, errUnprocessable(fmt.Sprintf("Invalid scope '%s'", in.Body.Scope))
		}
		result, err := s.deleteEpisodeFiles(ctx, in.Body.Scope, in.Body.TitleID, in.Body.Season)
		if err != nil {
			return nil, err
		}
		if s.deps.Worker != nil {
			s.deps.Worker.Broadcast(ctx)
		}
		return &deleteFilesOutput{Body: *result}, nil
	})
}

type deleteTitleInput struct {
	TitleID     int64 `path:"title_id"`
	DeleteFiles bool  `query:"delete_files" doc:"Also delete library files of complete jobs"`
}

// findTitleByExternalID returns the title matching a candidate's
// external id, or nil when the candidate has none / no title matches.
func (s *Server) findTitleByExternalID(ctx context.Context, candidate *metadataCandidate) (*sqlc.Title, error) {
	if candidate == nil {
		return nil, nil
	}
	var found sqlc.Title
	var err error
	switch candidate.ExternalSource {
	case "tvmaze":
		found, err = s.deps.Queries.GetTitleByExternalID(ctx, sql.NullInt64{Int64: candidate.ExternalID, Valid: true})
	case "tmdb":
		found, err = s.deps.Queries.GetTitleByTMDBID(ctx, sql.NullInt64{Int64: candidate.ExternalID, Valid: true})
	default:
		return nil, nil
	}
	if err == nil {
		return &found, nil
	}
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return nil, err
}

// findTitleBySourceURL returns the first title with this exact or
// normalized source_url, or nil.
func (s *Server) findTitleBySourceURL(ctx context.Context, sourceURL string) (*sqlc.Title, error) {
	for _, candidateURL := range []string{sourceURL, normalizeSourceURL(sourceURL)} {
		if candidateURL == "" {
			continue
		}
		matches, err := s.deps.Queries.SearchTitlesBySourceURL(ctx, sql.NullString{String: candidateURL, Valid: true})
		if err != nil {
			return nil, err
		}
		if len(matches) > 0 {
			return &matches[0], nil
		}
	}
	return nil, nil
}

// candidateConflictsWithTitle reports whether a candidate's external
// id contradicts the external id already stored on a title.
func candidateConflictsWithTitle(candidate *metadataCandidate, t *sqlc.Title) bool {
	if candidate == nil || t == nil {
		return false
	}
	switch candidate.ExternalSource {
	case "tmdb":
		return t.TmdbID.Valid && t.TmdbID.Int64 != candidate.ExternalID
	case "tvmaze":
		return t.TvmazeID.Valid && t.TvmazeID.Int64 != candidate.ExternalID
	}
	return false
}

// normalizeSourceURL strips a trailing slash and lowercases scheme+host.
func normalizeSourceURL(raw string) string {
	trimmed := strings.TrimRight(strings.TrimSpace(raw), "/")
	if trimmed == "" {
		return ""
	}
	if idx := strings.Index(trimmed, "://"); idx >= 0 {
		rest := trimmed[idx+3:]
		if slash := strings.Index(rest, "/"); slash >= 0 {
			return strings.ToLower(trimmed[:idx+3]+rest[:slash]) + rest[slash:]
		}
		return strings.ToLower(trimmed)
	}
	return trimmed
}

func (s *Server) addTitle(ctx context.Context, in *addTitleInput) (*addTitleOutput, error) {
	sourceURL := strings.TrimSpace(in.Body.SourceURL)
	quality := ""
	if in.Body.Quality != nil {
		quality = strings.ToLower(strings.TrimSpace(*in.Body.Quality))
	}
	candidate := in.Body.MetadataCandidate

	byExternal, err := s.findTitleByExternalID(ctx, candidate)
	if err != nil {
		return nil, internalErr(s, "find existing title by external id", err)
	}
	byURL, err := s.findTitleBySourceURL(ctx, sourceURL)
	if err != nil {
		return nil, internalErr(s, "find existing title by source url", err)
	}
	// Conflicting identity signals (URL points at one title, the
	// candidate's external id at another) veto merging entirely.
	identityConflict := byExternal != nil && byURL != nil && byExternal.ID != byURL.ID
	asSeparate := in.Body.AsSeparateTitle != nil && *in.Body.AsSeparateTitle
	if byURL != nil && !identityConflict && !asSeparate {
		// Same source re-added: no-op, as before.
		detail, err := s.getTitleDetail(ctx, byURL.ID)
		if err != nil {
			return nil, err
		}
		return &addTitleOutput{Status: http.StatusOK, Body: detail.Body}, nil
	}
	var mergeTarget *sqlc.Title
	if byExternal != nil && byURL == nil {
		mergeTarget = byExternal
	}

	folders, err := s.deps.Scraper.ResolveSourceURL(ctx, sourceURL)
	if err != nil {
		var unres *scraper.UnresolvableSourceError
		if errors.As(err, &unres) {
			return nil, errUnprocessable(err.Error())
		}
		return nil, errUnprocessable(err.Error())
	}
	preview := buildPreview(folders, sourceURL)
	kind := preview.KindGuess

	var selected []selectedFolder
	for _, fp := range preview.Folders {
		eps := []PreviewEpisodeOut{}
		for _, ep := range fp.Episodes {
			if quality == "" {
				eps = append(eps, ep)
				continue
			}
			epQuality := ""
			if ep.Quality != nil {
				epQuality = strings.ToLower(*ep.Quality)
			}
			if epQuality == quality {
				eps = append(eps, ep)
			}
		}
		if len(eps) > 0 {
			selected = append(selected, selectedFolder{folder: fp, episodes: eps})
		}
	}
	if len(selected) == 0 {
		if quality != "" {
			return nil, errUnprocessable(fmt.Sprintf("No video files found for quality '%s' in the resolved folders. Please pick another quality or paste a direct CircleFTP folder URL.", quality))
		}
		return nil, errUnprocessable("No video files found in the resolved folders. Please paste a direct CircleFTP folder URL instead.")
	}
	if kind == "tv" {
		selected = dedupeTVEpisodes(selected)
	} else {
		selected = dedupeMovieEpisodes(selected)
	}

	name := ""
	var year *int64
	if candidate != nil && candidate.Name != "" {
		name = candidate.Name
		year = candidate.Year
	} else {
		name, year = deriveIdentity(folders, preview)
	}
	kindValue := "movie"
	if kind == "tv" {
		kindValue = "tv"
	}

	// External-id merge targets must agree on kind: TMDB ids are
	// namespaced per media type, so a TV candidate can numerically
	// collide with an existing movie (and vice versa).
	if mergeTarget != nil && (preview.KindGuess == "tv" || preview.KindGuess == "movie") && mergeTarget.Kind != preview.KindGuess {
		mergeTarget = nil
	}
	if mergeTarget == nil && !identityConflict && !asSeparate {
		derivedName, derivedYear := deriveIdentity(folders, preview)
		match, derr := s.findDuplicateTitle(ctx, metadata.NormalizeName(derivedName), derivedYear, preview.KindGuess)
		if derr != nil {
			return nil, internalErr(s, "find duplicate title", derr)
		}
		if match != nil && !candidateConflictsWithTitle(candidate, match) {
			mergeTarget = match
		}
	}
	if mergeTarget != nil && !asSeparate {
		merr := s.mergeSourceIntoTitle(ctx, mergeTarget, sourceURL, quality, selected, candidate)
		if merr == nil {
			detail, derr := s.getTitleDetail(ctx, mergeTarget.ID)
			if derr != nil {
				return nil, derr
			}
			return &addTitleOutput{Status: http.StatusOK, Body: detail.Body}, nil
		}
		if !errors.Is(merr, errNoMatchedEpisodes) {
			return nil, internalErr(s, "merge source into title", merr)
		}
		// No incoming episode matched an existing slot: fall through
		// to the separate-title insert with the existing title untouched.
	}

	createdID, err := s.insertTitleGraph(ctx, kindValue, name, year, sourceURL, quality, selected)
	if err != nil {
		return nil, err
	}
	if candidate != nil {
		if err := s.applyCandidate(ctx, createdID, candidate); err != nil {
			return nil, internalErr(s, "apply metadata candidate", err)
		}
	} else {
		s.autoMatchFreshTitle(ctx, createdID, name, year, kindValue)
	}
	s.autoPostFallback(ctx, createdID)
	detail, err := s.getTitleDetail(ctx, createdID)
	if err != nil {
		return nil, err
	}
	return &addTitleOutput{Status: http.StatusCreated, Body: detail.Body}, nil
}

// autoMatchFreshTitle best-effort applies a confident TVmaze/TMDB
// match to a freshly inserted title. Every failure mode (provider
// unavailable, ambiguous candidates, external-id collision, apply
// errors) logs and leaves the title for manual matching — the add
// itself already succeeded and must not fail because of metadata.
// autoMatchTimeout bounds the whole auto-match step (provider
// searches plus artwork downloads) so a slow provider can never
// slow-roll the add request that already committed the title.
const autoMatchTimeout = 20 * time.Second

func (s *Server) autoMatchFreshTitle(ctx context.Context, titleID int64, name string, year *int64, kind string) {
	ctx, cancel := context.WithTimeout(ctx, autoMatchTimeout)
	defer cancel()
	// Search providers without FindCandidates' dedupe: dedupe would
	// collapse two distinct same-name+year shows from one provider
	// into one candidate and hide the ambiguity from the picker.
	// A TVmaze failure aborts auto-match entirely: without that
	// provider's results uniqueness cannot be proven, so a lone
	// TMDB hit must not auto-apply (manual panel remains).
	var candidates []metadata.Candidate
	if kind == "tv" && s.deps.TVmaze != nil {
		tvCandidates, terr := s.deps.TVmaze.Search(ctx, name)
		if terr != nil {
			s.deps.Logger.Warn("auto-match: TVmaze search failed, skipping", "title_id", titleID, "error", terr)
			return
		}
		candidates = append(candidates, tvCandidates...)
	}
	if s.deps.TMDB != nil {
		candidates = append(candidates, s.deps.TMDB.Search(ctx, name, kind)...)
	}
	pick := metadata.PickConfidentMatch(candidates, name, year)
	if pick == nil {
		return
	}
	s.metadataApplyMu.Lock()
	defer s.metadataApplyMu.Unlock()
	var holder *sqlc.Title
	switch pick.ExternalSource {
	case "tvmaze":
		if found, ferr := s.deps.Queries.GetTitleByExternalID(ctx, sql.NullInt64{Int64: pick.ExternalID, Valid: true}); ferr == nil && found.ID != titleID {
			holder = &found
		} else if ferr != nil && !errors.Is(ferr, sql.ErrNoRows) {
			s.deps.Logger.Warn("auto-match: collision check failed", "title_id", titleID, "error", ferr)
			return
		}
	case "tmdb":
		if found, ferr := s.deps.Queries.GetTitleByTMDBID(ctx, sql.NullInt64{Int64: pick.ExternalID, Valid: true}); ferr == nil && found.ID != titleID {
			holder = &found
		} else if ferr != nil && !errors.Is(ferr, sql.ErrNoRows) {
			s.deps.Logger.Warn("auto-match: collision check failed", "title_id", titleID, "error", ferr)
			return
		}
	default:
		return
	}
	if holder != nil {
		s.deps.Logger.Warn("auto-match: external id already held by another title", "title_id", titleID, "holder_id", holder.ID, "source", pick.ExternalSource, "external_id", pick.ExternalID)
		return
	}
	cand := &metadataCandidate{
		ExternalSource: pick.ExternalSource,
		ExternalID:     pick.ExternalID,
		Name:           pick.Name,
		Year:           pick.Year,
		PosterURL:      pick.PosterURL,
		Overview:       pick.Overview,
		BackdropURL:    pick.BackdropURL,
		Genres:         pick.Genres,
		Rating:         pick.Rating,
	}
	if err := s.applyCandidateMode(ctx, titleID, cand, false, &candidateIdentity{name: pick.Name, year: pick.Year}); err != nil {
		s.deps.Logger.Warn("auto-match: apply candidate failed", "title_id", titleID, "error", err)
		return
	}
}

// autoPostFallback best-effort fills poster/backdrop/synopsis (and
// movie runtime) from the exact-matched CircleFTP post when the
// fresh title still has no poster after candidate/auto-match — the
// tokenless path (no TMDB key, no confident provider match). Bounded
// by the same aggregate deadline as auto-match; never fails the add.
func (s *Server) autoPostFallback(ctx context.Context, titleID int64) {
	if s.deps.Config == nil || s.deps.Scraper == nil || s.deps.Queries == nil {
		return
	}
	title, err := s.deps.Queries.GetTitle(ctx, titleID)
	if err != nil {
		return
	}
	hasPoster := title.PosterRelpath.Valid && title.PosterRelpath.String != ""
	hasBackdrop := title.BackdropRelpath.Valid && title.BackdropRelpath.String != ""
	if hasPoster && hasBackdrop {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, autoMatchTimeout)
	defer cancel()
	s.ensurePostFallback(ctx, title)
}

// errNoMatchedEpisodes aborts a merge when no incoming episode
// matched an existing slot; the caller falls back to a separate-title
// insert with the existing title untouched.
var errNoMatchedEpisodes = errors.New("no matched episodes to merge")

type episodeSlot struct{ season, number int64 }

// mergeSourceIntoTitle merges a newly resolved source into an existing
// title: incoming episodes are inserted (or promoted when the exact
// file_url already exists as a copy) as the primary copies, watched
// history migrates from the previous copies, and the new source
// becomes the title's preferred source. Runs in one transaction;
// title-level updates happen only after at least one episode matched.
func (s *Server) mergeSourceIntoTitle(ctx context.Context, target *sqlc.Title, sourceURL, quality string, selected []selectedFolder, candidate *metadataCandidate) error {
	isMovie := target.Kind == "movie"
	var supersededIDs []int64
	watchedAny := false
	err := s.withTxQueries(ctx, func(q *sqlc.Queries) error {
		existing, err := q.ListEpisodesByTitle(ctx, target.ID)
		if err != nil {
			return fmt.Errorf("merge: list episodes: %w", err)
		}
		slots := map[episodeSlot][]sqlc.Episode{}
		for _, ep := range existing {
			if isMovie {
				// Movies have no S/E identity: every pre-existing row
				// is a copy of the single slot (make-primary treats
				// all movie rows as copies too).
				key := episodeSlot{season: 1, number: 1}
				slots[key] = append(slots[key], ep)
				continue
			}
			if ep.SeasonNumber.Valid && ep.Number.Valid {
				key := episodeSlot{season: ep.SeasonNumber.Int64, number: ep.Number.Int64}
				slots[key] = append(slots[key], ep)
			}
		}
		matched := 0
		for _, sel := range selected {
			for _, ep := range sel.episodes {
				var key episodeSlot
				if isMovie {
					key = episodeSlot{season: 1, number: 1}
				} else {
					if !ep.Matched || ep.SeasonNumber == nil || ep.Number == nil {
						s.deps.Logger.Warn("merge: skipping unmatched incoming file", "title_id", target.ID, "filename", ep.Filename)
						continue
					}
					key = episodeSlot{season: *ep.SeasonNumber, number: *ep.Number}
				}
				if _, serr := q.GetSeasonByTitleNumber(ctx, sqlc.GetSeasonByTitleNumberParams{TitleID: target.ID, Number: key.season}); serr != nil {
					if !errors.Is(serr, sql.ErrNoRows) {
						return fmt.Errorf("merge: load season %d: %w", key.season, serr)
					}
					if _, ierr := q.InsertSeason(ctx, sqlc.InsertSeasonParams{TitleID: target.ID, Number: key.season}); ierr != nil {
						return fmt.Errorf("merge: insert season %d: %w", key.season, ierr)
					}
				}
				copies := slots[key]
				var row *sqlc.Episode
				for i := range copies {
					if copies[i].FileUrl.Valid && ep.FileURL != "" && sameFileURL(copies[i].FileUrl.String, ep.FileURL) {
						row = &copies[i]
						break
					}
				}
				if row == nil {
					// Gap-fill from existing copies, old primary
					// first: display name prefers the primary's,
					// runtime/airdate/thumb take the first non-null
					// value across copies (a superseded copy may hold
					// values the current primary lacks).
					ordered := make([]sqlc.Episode, 0, len(copies))
					for _, c := range copies {
						if c.Status != "superseded" {
							ordered = append(ordered, c)
						}
					}
					for _, c := range copies {
						if c.Status == "superseded" {
							ordered = append(ordered, c)
						}
					}
					gapName := ""
					var gapRuntime sql.NullInt64
					var gapAirdate, gapThumb sql.NullString
					for i := range ordered {
						c := &ordered[i]
						if gapName == "" && c.Name.Valid && c.Name.String != "" {
							gapName = c.Name.String
						}
						if !gapRuntime.Valid && c.RuntimeSeconds.Valid {
							gapRuntime = c.RuntimeSeconds
						}
						if !gapAirdate.Valid && c.Airdate.Valid {
							gapAirdate = c.Airdate
						}
						if !gapThumb.Valid && c.ThumbRelpath.Valid {
							gapThumb = c.ThumbRelpath
						}
					}
					stem := strings.TrimSuffix(filepath.Base(ep.Filename), filepath.Ext(ep.Filename))
					if cleanedStem, _ := scraper.CleanReleaseName(stem); cleanedStem != "" {
						stem = cleanedStem
					}
					if gapName == "" {
						gapName = stem
					}
					var seasonParam, numberParam sql.NullInt64
					seasonParam = sql.NullInt64{Int64: key.season, Valid: true}
					numberParam = sql.NullInt64{Int64: key.number, Valid: true}
					inserted, ierr := q.InsertEpisode(ctx, sqlc.InsertEpisodeParams{
						TitleID:         target.ID,
						SeasonNumber:    seasonParam,
						Number:          numberParam,
						Name:            sql.NullString{String: gapName, Valid: gapName != ""},
						Airdate:         gapAirdate,
						Filename:        sql.NullString{String: ep.Filename, Valid: ep.Filename != ""},
						FileUrl:         sql.NullString{String: ep.FileURL, Valid: ep.FileURL != ""},
						SizeBytes:       sqlNullInt64(ep.SizeBytes),
						Quality:         sqlNullString(ep.Quality),
						Host:            sql.NullString{String: sel.folder.Host, Valid: sel.folder.Host != ""},
						Status:          "available",
						RuntimeSeconds:  gapRuntime,
						ThumbRelpath:    gapThumb,
						ProgressSeconds: 0,
					})
					if ierr != nil {
						return fmt.Errorf("merge: insert episode: %w", ierr)
					}
					row = &inserted
					copies = append(copies, inserted)
					slots[key] = copies
				}
				var siblings []sqlc.Episode
				for _, c := range copies {
					if c.ID != row.ID {
						siblings = append(siblings, c)
					}
				}
				transferred, perr := promoteEpisodeCopy(ctx, q, *row, siblings)
				if perr != nil {
					return fmt.Errorf("merge: promote episode: %w", perr)
				}
				if transferred {
					watchedAny = true
				}
				for _, sib := range siblings {
					supersededIDs = append(supersededIDs, sib.ID)
				}
				matched++
			}
		}
		if matched == 0 {
			return errNoMatchedEpisodes
		}
		if err := q.UpdateTitleSourceURL(ctx, sqlc.UpdateTitleSourceURLParams{
			SourceUrl: sql.NullString{String: sourceURL, Valid: true}, ID: target.ID,
		}); err != nil {
			return fmt.Errorf("merge: update title source_url: %w", err)
		}
		if err := q.SetSourcesNotPreferred(ctx, target.ID); err != nil {
			return fmt.Errorf("merge: demote sources: %w", err)
		}
		existingSources, serr := q.ListSourcesByTitle(ctx, target.ID)
		if serr != nil {
			return fmt.Errorf("merge: list sources: %w", serr)
		}
		sourceByBaseURL := map[string]sqlc.Source{}
		for _, src := range existingSources {
			if _, dup := sourceByBaseURL[src.BaseUrl]; !dup {
				sourceByBaseURL[src.BaseUrl] = src
			}
		}
		firstSource := true
		for _, sel := range selected {
			folderQuality := quality
			if folderQuality == "" {
				for _, ep := range sel.episodes {
					if ep.Quality != nil {
						folderQuality = *ep.Quality
						break
					}
				}
			}
			var qualityParam sql.NullString
			if folderQuality != "" {
				qualityParam = sql.NullString{String: folderQuality, Valid: true}
			}
			hostParam := sql.NullString{String: sel.folder.Host, Valid: sel.folder.Host != ""}
			if existing, ok := sourceByBaseURL[sel.folder.BaseURL]; ok {
				if uerr := q.UpdateSourceByID(ctx, sqlc.UpdateSourceByIDParams{
					Host: hostParam, Quality: qualityParam, IsPreferred: firstSource, ID: existing.ID,
				}); uerr != nil {
					return fmt.Errorf("merge: update source: %w", uerr)
				}
			} else if _, ierr := q.InsertSource(ctx, sqlc.InsertSourceParams{
				TitleID: target.ID, BaseUrl: sel.folder.BaseURL,
				Host: hostParam, Quality: qualityParam, IsPreferred: firstSource,
			}); ierr != nil {
				return fmt.Errorf("merge: insert source: %w", ierr)
			}
			firstSource = false
		}
		return nil
	})
	if err != nil {
		return err
	}
	if cerr := s.cancelNonTerminalEpisodeJobs(ctx, supersededIDs); cerr != nil {
		s.deps.Logger.Warn("merge: failed to cancel superseded copy jobs", "title_id", target.ID, "error", cerr)
	}
	if watchedAny && s.deps.Worker != nil {
		s.deps.Worker.NotifyWatched(ctx, target.ID)
	}
	if candidate != nil {
		if err := s.applyCandidate(ctx, target.ID, candidate); err != nil {
			return fmt.Errorf("merge: apply candidate: %w", err)
		}
	}
	return nil
}

// sameFileURL compares two file URLs ignoring percent-encoding
// differences (listings escape &, parentheses, + inconsistently).
// Comparison is per path segment on the escaped form, so an encoded
// %2F inside one segment does not collide with a literal separator.
func sameFileURL(a, b string) bool {
	ua, errA := url.Parse(a)
	ub, errB := url.Parse(b)
	if errA != nil || errB != nil {
		unescape := func(s string) string {
			if u, err := url.PathUnescape(s); err == nil {
				return u
			}
			return s
		}
		return unescape(a) == unescape(b)
	}
	if !strings.EqualFold(ua.Scheme, ub.Scheme) || !strings.EqualFold(ua.Host, ub.Host) {
		return false
	}
	unescapeSeg := func(s string) string {
		if u, err := url.PathUnescape(s); err == nil {
			return u
		}
		return s
	}
	sa := strings.Split(ua.EscapedPath(), "/")
	sb := strings.Split(ub.EscapedPath(), "/")
	if len(sa) != len(sb) {
		return false
	}
	for i := range sa {
		if unescapeSeg(sa[i]) != unescapeSeg(sb[i]) {
			return false
		}
	}
	return true
}

type selectedFolder struct {
	folder   PreviewFolderOut
	episodes []PreviewEpisodeOut
}

type flatEpisode struct {
	folderIdx int
	ep        PreviewEpisodeOut
}

// dedupeTVEpisodes keeps one episode per (season, number): largest
// size wins (nil smallest), ties keep the first; unmatched files always
// pass through. Folder grouping order is preserved.
func dedupeTVEpisodes(selected []selectedFolder) []selectedFolder {
	var flat []flatEpisode
	for i, sel := range selected {
		for _, ep := range sel.episodes {
			flat = append(flat, flatEpisode{folderIdx: i, ep: ep})
		}
	}
	sizeValue := func(size *int64) int64 {
		if size == nil {
			return -1
		}
		return *size
	}
	type key struct{ season, number int64 }
	winners := map[key]flatEpisode{}
	keyOf := func(e flatEpisode) (key, bool) {
		if !e.ep.Matched || e.ep.SeasonNumber == nil || e.ep.Number == nil {
			return key{}, false
		}
		return key{*e.ep.SeasonNumber, *e.ep.Number}, true
	}
	for _, e := range flat {
		k, ok := keyOf(e)
		if !ok {
			continue
		}
		current, exists := winners[k]
		if !exists || sizeValue(e.ep.SizeBytes) > sizeValue(current.ep.SizeBytes) {
			winners[k] = e
		}
	}
	winnerURLs := map[string]bool{}
	for _, winner := range winners {
		winnerURLs[winner.ep.FileURL] = true
	}
	grouped := map[int][]PreviewEpisodeOut{}
	for _, e := range flat {
		if _, ok := keyOf(e); ok && !winnerURLs[e.ep.FileURL] {
			continue
		}
		grouped[e.folderIdx] = append(grouped[e.folderIdx], e.ep)
	}
	out := make([]selectedFolder, 0, len(selected))
	for i, sel := range selected {
		if eps := grouped[i]; len(eps) > 0 {
			out = append(out, selectedFolder{folder: sel.folder, episodes: eps})
		}
	}
	return out
}

// dedupeMovieEpisodes keeps only the largest file (nil smallest,
// ties keep the first) across all selected folders: a movie has no
// (season, number) identity to dedupe on, so multiple copies would
// otherwise become sequential fake episode rows. The surviving
// folder is the only source row created.
func dedupeMovieEpisodes(selected []selectedFolder) []selectedFolder {
	var winner *flatEpisode
	sizeValue := func(size *int64) int64 {
		if size == nil {
			return -1
		}
		return *size
	}
	for i, sel := range selected {
		for _, ep := range sel.episodes {
			cand := flatEpisode{folderIdx: i, ep: ep}
			if winner == nil || sizeValue(ep.SizeBytes) > sizeValue(winner.ep.SizeBytes) {
				c := cand
				winner = &c
			}
		}
	}
	if winner == nil {
		return selected
	}
	return []selectedFolder{{
		folder:   selected[winner.folderIdx].folder,
		episodes: []PreviewEpisodeOut{winner.ep},
	}}
}

// insertTitleGraph creates the title and its seasons/sources/episodes in
// one transaction.
func (s *Server) insertTitleGraph(ctx context.Context, kind, name string, year *int64, sourceURL, quality string, selected []selectedFolder) (int64, error) {
	cleanedName, cleanedYear := scraper.CleanReleaseName(name)
	if cleanedName != "" {
		name = cleanedName
	}
	if year == nil && cleanedYear > 0 {
		y := int64(cleanedYear)
		year = &y
	}
	var createdID int64
	err := s.withTxQueries(ctx, func(q *sqlc.Queries) error {
		title, err := q.InsertTitle(ctx, sqlc.InsertTitleParams{
			Kind:      kind,
			Name:      name,
			Year:      sqlNullInt64(year),
			SourceUrl: sql.NullString{String: sourceURL, Valid: true},
			Genres:    "[]",
		})
		if err != nil {
			return err
		}
		createdID = title.ID

		seasonNumbers := []int64{}
		if kind == "tv" {
			seen := map[int64]bool{}
			for _, sel := range selected {
				for _, ep := range sel.episodes {
					if ep.SeasonNumber != nil && !seen[*ep.SeasonNumber] {
						seen[*ep.SeasonNumber] = true
						seasonNumbers = append(seasonNumbers, *ep.SeasonNumber)
					}
				}
			}
			sort.Slice(seasonNumbers, func(i, j int) bool { return seasonNumbers[i] < seasonNumbers[j] })
		} else {
			seasonNumbers = []int64{1}
		}
		for _, number := range seasonNumbers {
			if _, err := q.InsertSeason(ctx, sqlc.InsertSeasonParams{TitleID: title.ID, Number: number}); err != nil {
				return err
			}
		}

		firstSource := true
		for _, sel := range selected {
			folderQuality := quality
			if folderQuality == "" {
				for _, ep := range sel.episodes {
					if ep.Quality != nil {
						folderQuality = *ep.Quality
						break
					}
				}
			}
			host := sel.folder.Host
			var qualityParam sql.NullString
			if folderQuality != "" {
				qualityParam = sql.NullString{String: folderQuality, Valid: true}
			}
			if _, err := q.InsertSource(ctx, sqlc.InsertSourceParams{
				TitleID: title.ID, BaseUrl: sel.folder.BaseURL,
				Host:    sql.NullString{String: host, Valid: host != ""},
				Quality: qualityParam, IsPreferred: firstSource,
			}); err != nil {
				return err
			}
			firstSource = false
		}

		movieCounter := int64(0)
		for _, sel := range selected {
			for _, ep := range sel.episodes {
				var seasonNumber, number sql.NullInt64
				status := "available"
				if kind == "tv" {
					if ep.SeasonNumber != nil {
						seasonNumber = sql.NullInt64{Int64: *ep.SeasonNumber, Valid: true}
					}
					if ep.Number != nil {
						number = sql.NullInt64{Int64: *ep.Number, Valid: true}
					}
					if !ep.Matched {
						status = "unmatched"
					}
				} else {
					movieCounter++
					seasonNumber = sql.NullInt64{Int64: 1, Valid: true}
					number = sql.NullInt64{Int64: movieCounter, Valid: true}
				}
				stem := strings.TrimSuffix(filepath.Base(ep.Filename), filepath.Ext(ep.Filename))
				if cleanedStem, _ := scraper.CleanReleaseName(stem); cleanedStem != "" {
					stem = cleanedStem
				}
				host := sel.folder.Host
				var qualityParam sql.NullString
				if ep.Quality != nil {
					qualityParam = sql.NullString{String: *ep.Quality, Valid: true}
				}
				if _, err := q.InsertEpisode(ctx, sqlc.InsertEpisodeParams{
					TitleID: title.ID, SeasonNumber: seasonNumber, Number: number,
					Name:      sql.NullString{String: stem, Valid: stem != ""},
					Filename:  sql.NullString{String: ep.Filename, Valid: ep.Filename != ""},
					FileUrl:   sql.NullString{String: ep.FileURL, Valid: ep.FileURL != ""},
					SizeBytes: sqlNullInt64(ep.SizeBytes),
					Quality:   qualityParam,
					Host:      sql.NullString{String: host, Valid: host != ""},
					Status:    status,
				}); err != nil {
					return err
				}
			}
		}
		return nil
	})
	if err != nil {
		return 0, internalErr(s, "create title", err)
	}
	return createdID, nil
}

func nullInt64Slice(ids []int64) []sql.NullInt64 {
	out := make([]sql.NullInt64, len(ids))
	for i, id := range ids {
		out[i] = sql.NullInt64{Int64: id, Valid: true}
	}
	return out
}

func sqlNullInt64(v *int64) sql.NullInt64 {
	if v == nil {
		return sql.NullInt64{}
	}
	return sql.NullInt64{Int64: *v, Valid: true}
}

// withTxQueries runs fn in one transaction when a DB handle exists.
func (s *Server) withTxQueries(ctx context.Context, fn func(q *sqlc.Queries) error) error {
	if s.deps.DB == nil {
		return fn(s.deps.Queries)
	}
	tx, err := s.deps.DB.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	if err := fn(s.deps.Queries.WithTx(tx)); err != nil {
		_ = tx.Rollback()
		return err
	}
	return tx.Commit()
}

// applyCandidate writes the candidate's scalar metadata onto the title
// and downloads its poster/backdrop artwork (when URLs are present)
// into the posters dir. The two downloads run concurrently and fail
// independently: a failure is logged and swallowed, preserving any
// existing relpath while the scalar write still commits.
func (s *Server) applyCandidate(ctx context.Context, titleID int64, candidate *metadataCandidate) error {
	return s.applyCandidateMode(ctx, titleID, candidate, false, nil)
}

// candidateIdentity carries the name/year to write atomically with
// the metadata update (match endpoint and auto-match rename paths).
type candidateIdentity struct {
	name string
	year *int64
}

// applyCandidateMode writes candidate metadata onto a title. In
// default (initial-match) mode, existing artwork survives a
// failed/absent download (Python apply_metadata semantics) and blank
// candidate scalars keep the title's existing synopsis/genres/rating
// and the other external ID, so a sparse candidate applied on merge
// cannot wipe metadata the title already has. In replace mode
// (re-matching a wrong identity), every field starts blank: both
// external IDs reset to the candidate's pair, scalars come only from
// the candidate, and artwork relpaths clear unless the candidate's
// artwork downloads successfully.
func (s *Server) applyCandidateMode(ctx context.Context, titleID int64, candidate *metadataCandidate, replace bool, identity *candidateIdentity) error {
	existing, err := s.deps.Queries.GetTitle(ctx, titleID)
	if err != nil {
		return err
	}
	synopsis := existing.Synopsis
	if replace {
		synopsis = sql.NullString{}
	}
	if candidate.Overview != nil && *candidate.Overview != "" {
		synopsis = sql.NullString{String: *candidate.Overview, Valid: true}
	}
	genreJSON := existing.Genres
	if replace {
		genreJSON = "[]"
	}
	if len(candidate.Genres) > 0 {
		raw, merr := json.Marshal(candidate.Genres)
		if merr != nil {
			return merr
		}
		genreJSON = string(raw)
	}
	if genreJSON == "" {
		genreJSON = "[]"
	}
	rating := existing.Rating
	if replace {
		rating = sql.NullFloat64{}
	}
	if candidate.Rating != nil {
		rating = sql.NullFloat64{Float64: *candidate.Rating, Valid: true}
	}
	tvmazeID, tmdbID := existing.TvmazeID, existing.TmdbID
	if replace {
		tvmazeID, tmdbID = sql.NullInt64{}, sql.NullInt64{}
	}
	switch candidate.ExternalSource {
	case "tvmaze":
		tvmazeID = sql.NullInt64{Int64: candidate.ExternalID, Valid: true}
	case "tmdb":
		tmdbID = sql.NullInt64{Int64: candidate.ExternalID, Valid: true}
	}
	posterRelpath := existing.PosterRelpath
	backdropRelpath := existing.BackdropRelpath
	if replace {
		posterRelpath = sql.NullString{}
		backdropRelpath = sql.NullString{}
	}
	if s.deps.Config != nil {
		source := strings.ToLower(strings.TrimSpace(candidate.ExternalSource))
		postersDir := s.deps.Config.PostersDir()
		var wg sync.WaitGroup
		var posterOK, backdropOK bool
		if candidate.PosterURL != nil && *candidate.PosterURL != "" {
			wg.Add(1)
			go func() {
				defer wg.Done()
				dest := filepath.Join(postersDir, fmt.Sprintf("%s-%d.jpg", source, candidate.ExternalID))
				if metadata.DownloadImage(ctx, *candidate.PosterURL, dest) {
					posterOK = true
				} else {
					s.deps.Logger.Warn("candidate poster download failed", "title_id", titleID, "external_source", source, "external_id", candidate.ExternalID)
				}
			}()
		}
		if candidate.BackdropURL != nil && *candidate.BackdropURL != "" {
			wg.Add(1)
			go func() {
				defer wg.Done()
				dest := filepath.Join(postersDir, fmt.Sprintf("%s-%d-backdrop.jpg", source, candidate.ExternalID))
				if metadata.DownloadImage(ctx, *candidate.BackdropURL, dest) {
					backdropOK = true
				} else {
					s.deps.Logger.Warn("candidate backdrop download failed", "title_id", titleID, "external_source", source, "external_id", candidate.ExternalID)
				}
			}()
		}
		wg.Wait()
		if posterOK {
			posterRelpath = sql.NullString{String: fmt.Sprintf("posters/%s-%d.jpg", source, candidate.ExternalID), Valid: true}
		}
		if backdropOK {
			backdropRelpath = sql.NullString{String: fmt.Sprintf("posters/%s-%d-backdrop.jpg", source, candidate.ExternalID), Valid: true}
		}
	}

	finalName, finalYear := existing.Name, existing.Year
	if identity != nil {
		finalName = identity.name
		finalYear = sqlNullInt64(identity.year)
	}
	return s.deps.Queries.UpdateTitleMetadata(ctx, sqlc.UpdateTitleMetadataParams{
		Name:            finalName,
		Year:            finalYear,
		Synopsis:        synopsis,
		Genres:          genreJSON,
		Rating:          rating,
		TvmazeID:        tvmazeID,
		TmdbID:          tmdbID,
		PosterRelpath:   posterRelpath,
		BackdropRelpath: backdropRelpath,
		ID:              titleID,
	})
}

func sqlNullString(v *string) sql.NullString {
	if v == nil {
		return sql.NullString{}
	}
	return sql.NullString{String: *v, Valid: true}
}

// deleteTitle mirrors library.delete_title: rows commit first, then
// files/artwork/stream-cache cleanup.
func (s *Server) deleteTitle(ctx context.Context, titleID int64, deleteFiles bool) (*DeleteTitleOut, error) {
	title, err := s.getTitleOr404(ctx, titleID)
	if err != nil {
		return nil, err
	}
	jobs, err := s.deps.Queries.ListJobsByTitle(ctx, title.ID)
	if err != nil {
		return nil, internalErr(s, "list title jobs", err)
	}
	var activeIDs []int64
	var completeDests []string
	for _, job := range jobs {
		if job.Status == "active" {
			activeIDs = append(activeIDs, job.ID)
		}
		if job.Status == "complete" && job.DestPath != "" {
			completeDests = append(completeDests, job.DestPath)
		}
	}
	posterRelpath := strPtrOrNil(title.PosterRelpath)
	backdropRelpath := strPtrOrNil(title.BackdropRelpath)
	episodes, err := s.deps.Queries.ListEpisodesByTitle(ctx, title.ID)
	if err != nil {
		return nil, internalErr(s, "list title episodes", err)
	}
	episodeIDs := make([]int64, len(episodes))
	for i, ep := range episodes {
		episodeIDs[i] = ep.ID
	}
	if s.deps.Worker != nil {
		for _, jobID := range activeIDs {
			if _, err := s.deps.Worker.CancelJob(ctx, jobID); err != nil {
				s.deps.Logger.Warn("failed to cancel active job before title delete", "job_id", jobID, "error", err)
			}
		}
	}
	if err := s.withTxQueries(ctx, func(q *sqlc.Queries) error {
		if err := q.DeleteJobsByTitle(ctx, title.ID); err != nil {
			return err
		}
		if err := q.DeleteEpisodesByTitle(ctx, title.ID); err != nil {
			return err
		}
		if err := q.DeleteSourcesByTitle(ctx, title.ID); err != nil {
			return err
		}
		if err := q.DeleteSeasonsByTitle(ctx, title.ID); err != nil {
			return err
		}
		return q.DeleteTitleRow(ctx, title.ID)
	}); err != nil {
		return nil, internalErr(s, "delete title rows", err)
	}

	var filesDeleted int64
	if deleteFiles {
		libraryRoot := resolvePath(s.deps.Config.LibraryPath)
		for _, destPath := range completeDests {
			dest := resolvePath(destPath)
			if !pathWithin(dest, libraryRoot) {
				continue
			}
			if info, err := os.Stat(dest); err == nil && !info.IsDir() {
				if err := os.Remove(dest); err == nil {
					filesDeleted++
					removeAria2Sidecar(dest)
					pruneEmptyDirs(libraryRoot, filepath.Dir(dest))
				} else {
					s.deps.Logger.Warn("failed to delete library file", "path", dest, "error", err)
				}
			}
		}
	}
	if s.deps.StreamCache != nil && len(episodeIDs) > 0 {
		s.deps.StreamCache.PurgeAll(episodeIDs)
	}
	s.unlinkArtwork(posterRelpath)
	s.unlinkArtwork(backdropRelpath)
	s.deps.Logger.Info("deleted title", "title_id", titleID, "jobs", len(jobs), "files_deleted", filesDeleted)
	return &DeleteTitleOut{Deleted: true, FilesDeleted: filesDeleted}, nil
}

// unlinkArtwork mirrors library._unlink_artwork (basename-scoped).
func (s *Server) unlinkArtwork(relpath *string) {
	if relpath == nil || *relpath == "" {
		return
	}
	postersRoot := resolvePath(s.deps.Config.PostersDir())
	candidates := []string{
		resolvePath(filepath.Join(postersRoot, filepath.Base(*relpath))),
		resolvePath(filepath.Join(filepath.Dir(postersRoot), *relpath)),
	}
	for _, candidate := range candidates {
		if !pathWithin(candidate, postersRoot) {
			continue
		}
		if info, err := os.Stat(candidate); err == nil && !info.IsDir() {
			_ = os.Remove(candidate)
			return
		}
	}
}

// deleteEpisodeFiles mirrors library.delete_episode_files.
func (s *Server) deleteEpisodeFiles(ctx context.Context, scope string, titleID, season *int64) (*DeleteFilesOut, error) {
	libraryRoot := resolvePath(s.deps.Config.LibraryPath)
	var titleParam sql.NullInt64
	if titleID != nil {
		titleParam = sql.NullInt64{Int64: *titleID, Valid: true}
	}
	candidates, err := s.deps.Queries.ListDownloadedCandidates(ctx, sqlc.ListDownloadedCandidatesParams{
		Column1: scope, Column2: scope, Column3: titleParam, TitleID: titleParam.Int64,
	})
	if err != nil {
		return nil, internalErr(s, "list delete candidates", err)
	}
	if season != nil {
		filtered := candidates[:0]
		for _, ep := range candidates {
			seasonNumber := int64(1)
			if ep.SeasonNumber.Valid {
				seasonNumber = ep.SeasonNumber.Int64
			}
			if seasonNumber == *season {
				filtered = append(filtered, ep)
			}
		}
		candidates = filtered
	}
	if len(candidates) == 0 {
		return &DeleteFilesOut{EpisodeIDs: []int64{}}, nil
	}
	candidateIDs := make([]int64, len(candidates))
	candidateSet := map[int64]bool{}
	for i, ep := range candidates {
		candidateIDs[i] = ep.ID
		candidateSet[ep.ID] = true
	}
	completeJobs, err := s.deps.Queries.ListCompleteJobsByEpisodeIDs(ctx, nullInt64Slice(candidateIDs))
	if err != nil {
		return nil, internalErr(s, "complete jobs for candidates", err)
	}
	jobsByEpisode := map[int64][]sqlc.DownloadJob{}
	for _, job := range completeJobs {
		if job.EpisodeID.Valid {
			jobsByEpisode[job.EpisodeID.Int64] = append(jobsByEpisode[job.EpisodeID.Int64], job)
		}
	}

	type destEntry struct {
		path       string
		bytes      int64
		episodeIDs map[int64]bool
	}
	dests := map[string]*destEntry{}
	skipped := int64(0)
	for _, ep := range candidates {
		hasUsable := false
		jobs := jobsByEpisode[ep.ID]
		for _, job := range jobs {
			if job.DestPath == "" {
				continue
			}
			resolved := resolvePath(job.DestPath)
			entry, ok := dests[resolved]
			if !ok {
				entry = &destEntry{path: resolved, episodeIDs: map[int64]bool{}}
				dests[resolved] = entry
			}
			entry.episodeIDs[ep.ID] = true
			if info, err := os.Stat(resolved); err == nil && !info.IsDir() && pathWithin(resolved, libraryRoot) {
				hasUsable = true
			}
		}
		if !hasUsable {
			derived := s.derivedLibraryDest(ctx, ep, libraryRoot)
			if derived != "" {
				entry, ok := dests[derived]
				if !ok {
					entry = &destEntry{path: derived, episodeIDs: map[int64]bool{}}
					dests[derived] = entry
				}
				entry.episodeIDs[ep.ID] = true
			} else if len(jobs) == 0 {
				skipped++
			}
		}
	}

	protected := map[string]bool{}
	if len(dests) > 0 {
		allComplete, err := s.deps.Queries.ListAllCompleteJobs(ctx)
		if err != nil {
			return nil, internalErr(s, "all complete jobs", err)
		}
		for _, job := range allComplete {
			if (job.EpisodeID.Valid && candidateSet[job.EpisodeID.Int64]) || job.DestPath == "" {
				continue
			}
			key := resolvePath(job.DestPath)
			if _, ok := dests[key]; ok {
				protected[key] = true
			}
		}
	}

	var deletable []*destEntry
	for key, entry := range dests {
		if entry.path == "" || protected[key] || !pathWithin(entry.path, libraryRoot) {
			skipped++
			continue
		}
		info, err := os.Stat(entry.path)
		if err != nil || info.IsDir() {
			skipped++
			continue
		}
		entry.bytes = info.Size()
		deletable = append(deletable, entry)
	}

	// DB first: candidates flip to available (watched_at kept) and their
	// complete job rows go, in one transaction.
	if err := s.withTxQueries(ctx, func(q *sqlc.Queries) error {
		for _, ep := range candidates {
			if err := q.SetEpisodeStatus(ctx, sqlc.SetEpisodeStatusParams{Status: "available", ID: ep.ID}); err != nil {
				return err
			}
		}
		return q.DeleteCompleteJobsByEpisodeIDs(ctx, nullInt64Slice(candidateIDs))
	}); err != nil {
		return nil, internalErr(s, "delete candidates rows", err)
	}

	out := &DeleteFilesOut{EpisodeIDs: candidateIDs, Skipped: skipped}
	purgeIDs := map[int64]bool{}
	for _, entry := range deletable {
		if err := os.Remove(entry.path); err != nil {
			s.deps.Logger.Warn("failed to delete library file", "path", entry.path, "error", err)
			out.Skipped++
			continue
		}
		out.DeletedFiles++
		out.FreedBytes += entry.bytes
		removeAria2Sidecar(entry.path)
		pruneEmptyDirs(libraryRoot, filepath.Dir(entry.path))
		for id := range entry.episodeIDs {
			purgeIDs[id] = true
		}
	}
	if s.deps.StreamCache != nil && len(purgeIDs) > 0 {
		ids := make([]int64, 0, len(purgeIDs))
		for id := range purgeIDs {
			ids = append(ids, id)
		}
		sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
		s.deps.StreamCache.PurgeAll(ids)
	}
	return out, nil
}

// removeAria2Sidecar deletes the aria2 control file next to a
// permanently deleted download file, when one is present.
func removeAria2Sidecar(dest string) {
	if info, err := os.Lstat(dest + ".aria2"); err == nil && !info.IsDir() {
		_ = os.Remove(dest + ".aria2")
	}
}

// derivedLibraryDest mirrors library._derived_library_dest (canonical
// layout path inside the library, else a unique episode-tag match in the
// canonical season folder).
func (s *Server) derivedLibraryDest(ctx context.Context, ep sqlc.Episode, libraryRoot string) string {
	return s.derivedLibraryDestWithTitle(ctx, ep, libraryRoot, nil)
}

// derivedLibraryDestWithTitle is derivedLibraryDest with an optional
// preloaded title row (batch callers pass one to avoid per-episode
// GetTitle queries); nil fetches as before.
func (s *Server) derivedLibraryDestWithTitle(ctx context.Context, ep sqlc.Episode, libraryRoot string, preloaded *sqlc.Title) string {
	title := preloaded
	if title == nil {
		fetched, err := s.deps.Queries.GetTitle(ctx, ep.TitleID)
		if err != nil {
			return ""
		}
		title = &fetched
	}
	resolved := resolvePath(downloads.DestPathFor(libraryRoot, title.Name, int64PtrNullable(title.Year), title.Kind,
		ep.ID, strPtrOrNil(ep.Filename), strPtrOrNil(ep.Name), strPtrOrNil(ep.FileUrl),
		int64PtrNullable(ep.SeasonNumber)))
	if pathWithin(resolved, libraryRoot) {
		if info, err := os.Stat(resolved); err == nil && !info.IsDir() {
			return resolved
		}
	}
	if !ep.SeasonNumber.Valid || !ep.Number.Valid {
		return ""
	}
	seasonDir := filepath.Dir(resolved)
	entries, err := os.ReadDir(seasonDir)
	if err != nil {
		return ""
	}
	tag := fmt.Sprintf("s%de%d", ep.SeasonNumber.Int64, ep.Number.Int64)
	tagAlt := fmt.Sprintf("%dx%d", ep.SeasonNumber.Int64, ep.Number.Int64)
	var matches []string
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		lowered := strings.ToLower(entry.Name())
		if !strings.Contains(lowered, tag) && !strings.Contains(lowered, tagAlt) {
			continue
		}
		candidate := resolvePath(filepath.Join(seasonDir, entry.Name()))
		if pathWithin(candidate, libraryRoot) {
			matches = append(matches, candidate)
		}
	}
	if len(matches) == 1 {
		return matches[0]
	}
	return ""
}
