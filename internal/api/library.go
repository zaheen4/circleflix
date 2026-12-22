package api

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/danielgtaylor/huma/v2"

	"github.com/zaheen4/circleflix/internal/db/sqlc"
	"github.com/zaheen4/circleflix/internal/metadata"
)

var (
	titleFilters = []string{"all", "unwatched", "downloaded"}
	titleSorts   = []string{"recent", "az", "year_desc", "year_asc", "rating_desc"}
)

func tupleRepr(items []string) string {
	quoted := make([]string, len(items))
	for i, s := range items {
		quoted[i] = "'" + s + "'"
	}
	return "(" + strings.Join(quoted, ", ") + ")"
}

// ---- titles list --------------------------------------------------------

// Huma v2 rejects pointer query params, so absent and present-but-
// empty arrive identically here; emptyTitlesQueryGuard (server.go)
// rejects the present-but-empty cases before routing, matching
// Python's absent-vs-empty distinction for filter/sort/kind.
type listTitlesInput struct {
	Kind   string `query:"kind" doc:"Filter by kind: tv or movie"`
	Q      string `query:"q" doc:"Case-insensitive name substring"`
	Filter string `query:"filter" doc:"all|unwatched|downloaded (default all)"`
	Sort   string `query:"sort" doc:"recent|az|year_desc|year_asc|rating_desc (default recent)"`
}

type listTitlesOutput struct {
	Body []TitleOut
}

func registerLibrary(api huma.API, s *Server) {
	huma.Register(api, huma.Operation{
		OperationID: "list_titles_api_titles_get",
		Method:      http.MethodGet,
		Path:        "/api/titles",
		Summary:     "List Titles",
		Tags:        []string{"library"},
	}, func(ctx context.Context, in *listTitlesInput) (*listTitlesOutput, error) {
		filter := "all"
		if in.Filter != "" {
			filter = in.Filter
		}
		if !containsStr(titleFilters, filter) {
			return nil, errBadRequest(fmt.Sprintf("Invalid filter '%s'; expected one of %s", filter, tupleRepr(titleFilters)))
		}
		sortMode := "recent"
		if in.Sort != "" {
			sortMode = in.Sort
		}
		if !containsStr(titleSorts, sortMode) {
			return nil, errBadRequest(fmt.Sprintf("Invalid sort '%s'; expected one of %s", sortMode, tupleRepr(titleSorts)))
		}
		kind := ""
		if in.Kind != "" {
			kind = strings.ToLower(strings.TrimSpace(in.Kind))
			if kind != "tv" && kind != "movie" {
				return nil, errUnprocessable(fmt.Sprintf("Invalid kind '%s'; expected one of ('tv', 'movie')", in.Kind))
			}
		}
		titles, err := s.deps.Queries.ListTitles(ctx)
		if err != nil {
			return nil, internalErr(s, "list titles", err)
		}
		aggRows, err := s.deps.Queries.TitleEpisodeAggregates(ctx)
		if err != nil {
			return nil, internalErr(s, "title aggregates", err)
		}
		aggByTitle := map[int64]aggregates{}
		for _, row := range aggRows {
			aggByTitle[row.TitleID] = aggregatesFromRow(row)
		}

		q := strings.ToLower(in.Q)
		type entry struct {
			out TitleOut
			agg aggregates
		}
		entries := []entry{}
		for _, t := range titles {
			if kind != "" && t.Kind != kind {
				continue
			}
			if q != "" && !strings.Contains(strings.ToLower(t.Name), q) {
				continue
			}
			agg := aggByTitle[t.ID]
			if filter == "unwatched" && agg.watched > 0 {
				continue
			}
			if filter == "downloaded" && agg.downloaded == 0 {
				continue
			}
			entries = append(entries, entry{out: titleOutFrom(t, agg), agg: agg})
		}
		sort.SliceStable(entries, func(i, j int) bool {
			return titleLess(entries[i].out, entries[j].out, sortMode)
		})
		out := make([]TitleOut, 0, len(entries))
		for _, e := range entries {
			out = append(out, e.out)
		}
		return &listTitlesOutput{Body: out}, nil
	})

	huma.Register(api, huma.Operation{
		OperationID: "get_title_api_titles__title_id__get",
		Method:      http.MethodGet,
		Path:        "/api/titles/{title_id}",
		Summary:     "Get Title",
		Tags:        []string{"library"},
	}, func(ctx context.Context, in *titleIDInput) (*titleDetailOutput, error) {
		return s.getTitleDetail(ctx, in.TitleID)
	})

	huma.Register(api, huma.Operation{
		OperationID: "get_episode_api_episodes__episode_id__get",
		Method:      http.MethodGet,
		Path:        "/api/episodes/{episode_id}",
		Summary:     "Get Episode",
		Tags:        []string{"library"},
	}, func(ctx context.Context, in *episodeIDInput) (*episodeOutput, error) {
		ep, err := s.deps.Queries.GetEpisode(ctx, in.EpisodeID)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, errNotFound("Episode not found")
		}
		if err != nil {
			return nil, internalErr(s, "get episode", err)
		}
		return &episodeOutput{Body: episodeOutFrom(ep)}, nil
	})

	huma.Register(api, huma.Operation{
		OperationID: "get_library_stats_api_library_stats_get",
		Method:      http.MethodGet,
		Path:        "/api/library/stats",
		Summary:     "Get Library Stats",
		Tags:        []string{"library"},
	}, func(ctx context.Context, _ *struct{}) (*libraryStatsOutput, error) {
		return s.libraryStats(ctx)
	})
}

func containsStr(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

// titleLess mirrors library.list_titles orderings (stable; entries start
// in recent order from sqlc ListTitles as the tiebreak base).
func titleLess(a, b TitleOut, mode string) bool {
	switch mode {
	case "az":
		la, lb := strings.ToLower(a.Name), strings.ToLower(b.Name)
		if la != lb {
			return la < lb
		}
		return a.ID < b.ID
	case "year_desc", "year_asc":
		an, bn := a.Year == nil, b.Year == nil
		if an != bn {
			return bn // non-null years first
		}
		if a.Year != nil && b.Year != nil && *a.Year != *b.Year {
			if mode == "year_desc" {
				return *a.Year > *b.Year
			}
			return *a.Year < *b.Year
		}
		return a.ID > b.ID
	case "rating_desc":
		an, bn := a.Rating == nil, b.Rating == nil
		if an != bn {
			return bn
		}
		if a.Rating != nil && b.Rating != nil && *a.Rating != *b.Rating {
			return *a.Rating > *b.Rating
		}
		la, lb := strings.ToLower(a.Name), strings.ToLower(b.Name)
		if la != lb {
			return la < lb
		}
		return a.ID < b.ID
	default: // recent
		if !a.CreatedAt.Equal(b.CreatedAt.Time) {
			return a.CreatedAt.After(b.CreatedAt.Time)
		}
		return a.ID > b.ID
	}
}

type titleIDInput struct {
	TitleID int64 `path:"title_id"`
}

type episodeIDInput struct {
	EpisodeID int64 `path:"episode_id"`
}

type titleDetailOutput struct {
	Body TitleDetailOut
}

type episodeOutput struct {
	Body EpisodeOut
}

type libraryStatsOutput struct {
	Body LibraryStatsOut
}

func (s *Server) getTitleDetail(ctx context.Context, titleID int64) (*titleDetailOutput, error) {
	title, err := s.deps.Queries.GetTitle(ctx, titleID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, errNotFound("Title not found")
	}
	if err != nil {
		return nil, internalErr(s, "get title", err)
	}
	seasons, err := s.deps.Queries.ListSeasonsByTitle(ctx, titleID)
	if err != nil {
		return nil, internalErr(s, "list seasons", err)
	}
	episodes, err := s.deps.Queries.ListEpisodesByTitle(ctx, titleID)
	if err != nil {
		return nil, internalErr(s, "list episodes", err)
	}
	// Superseded copies (hidden by make-primary) never surface in
	// title detail or its aggregates; direct episode links still work.
	visible := make([]sqlc.Episode, 0, len(episodes))
	for _, ep := range episodes {
		if ep.Status != "superseded" {
			visible = append(visible, ep)
		}
	}
	episodes = visible
	// Python sort key: null season/number last, then season, number, id.
	sort.SliceStable(episodes, func(i, j int) bool {
		return episodeLess(episodes[i], episodes[j])
	})
	sources, err := s.deps.Queries.ListSourcesByTitle(ctx, titleID)
	if err != nil {
		return nil, internalErr(s, "list sources", err)
	}
	agg := aggregatesFromEpisodes(episodes)
	detail := TitleDetailOut{
		TitleOut: titleOutFrom(title, agg),
		Seasons:  make([]SeasonOut, 0, len(seasons)),
		Episodes: make([]EpisodeOut, 0, len(episodes)),
		Sources:  make([]SourceOut, 0, len(sources)),
	}
	for _, sn := range seasons {
		detail.Seasons = append(detail.Seasons, seasonOutFrom(sn))
	}
	for _, ep := range episodes {
		detail.Episodes = append(detail.Episodes, episodeOutFrom(ep))
	}
	for _, src := range sources {
		detail.Sources = append(detail.Sources, sourceOutFrom(src))
	}
	return &titleDetailOutput{Body: detail}, nil
}

func episodeLess(a, b sqlc.Episode) bool {
	an, bn := !a.SeasonNumber.Valid, !b.SeasonNumber.Valid
	if an != bn {
		return bn
	}
	if a.SeasonNumber.Int64 != b.SeasonNumber.Int64 {
		return a.SeasonNumber.Int64 < b.SeasonNumber.Int64
	}
	ann, bnn := !a.Number.Valid, !b.Number.Valid
	if ann != bnn {
		return bnn
	}
	if a.Number.Int64 != b.Number.Int64 {
		return a.Number.Int64 < b.Number.Int64
	}
	return a.ID < b.ID
}

func (s *Server) libraryStats(ctx context.Context) (*libraryStatsOutput, error) {
	cfg := s.deps.Config
	libraryPath := cfg.LibraryPath
	ancestor := existingAncestor(libraryPath)
	freeBytes, totalBytes := int64(0), int64(0)
	if free, total, err := diskUsage(ancestor); err == nil {
		freeBytes, totalBytes = free, total
	}
	libraryRoot := resolvePath(libraryPath)
	libraryBytes := libraryBytesOnDisk(libraryRoot)

	counts, err := s.deps.Queries.LibraryCounts(ctx)
	if err != nil {
		return nil, internalErr(s, "library counts", err)
	}
	watchedCount, watchedBytes, err := s.downloadedScopeTotals(ctx, libraryRoot, true)
	if err != nil {
		return nil, internalErr(s, "watched downloaded totals", err)
	}
	unwatchedCount, unwatchedBytes, err := s.downloadedScopeTotals(ctx, libraryRoot, false)
	if err != nil {
		return nil, internalErr(s, "unwatched downloaded totals", err)
	}
	cacheBytes := streamCacheBytes(filepath.Join(cfg.StateDir, "stream-cache"))
	cacheMax := cfg.StreamCacheMaxBytes
	if s.deps.StreamCache != nil {
		// Opportunistic expiry sweep on this read (no background loop).
		s.deps.StreamCache.SweepExpired("")
		cacheBytes, cacheMax = s.deps.StreamCache.Usage()
	}
	return &libraryStatsOutput{Body: LibraryStatsOut{
		LibraryBytes:             libraryBytes,
		FreeBytes:                freeBytes,
		TotalBytes:               totalBytes,
		TitleCount:               counts.TitleCount,
		DownloadedEpisodes:       counts.DownloadedEpisodes,
		WatchedEpisodes:          counts.WatchedEpisodes,
		WatchedDownloadedBytes:   watchedBytes,
		WatchedDownloadedCount:   watchedCount,
		UnwatchedDownloadedBytes: unwatchedBytes,
		UnwatchedDownloadedCount: unwatchedCount,
		StreamCacheBytes:         cacheBytes,
		StreamCacheMaxBytes:      cacheMax,
	}}, nil
}

// downloadedScopeTotals mirrors _downloaded_scope_totals job-dest logic.
// The derived-canonical-dest fallback (dest_path_for) is downloads-phase
// work; candidates whose complete-job dests do not resolve inside the
// library contribute count but no bytes.
func (s *Server) downloadedScopeTotals(ctx context.Context, libraryRoot string, watched bool) (int64, int64, error) {
	var episodes []sqlc.Episode
	var err error
	if watched {
		episodes, err = s.deps.Queries.ListWatchedDownloadedEpisodes(ctx)
	} else {
		episodes, err = s.deps.Queries.ListUnwatchedDownloadedEpisodes(ctx)
	}
	if err != nil {
		return 0, 0, err
	}
	// Mirrors library._downloaded_scope_totals: bytes come from EXISTING
	// dest files inside the library, deduped by resolved path. Complete-job
	// dests first; only when none resolves to an existing in-library file
	// does the derived canonical dest (same resolution as delete-files)
	// contribute. Count is the candidate episode count regardless.
	//
	// Batched: one complete-jobs query for all candidates and one
	// titles preload (only if a derived dest is actually needed),
	// instead of per-episode queries.
	jobsByEpisode := map[int64][]sqlc.DownloadJob{}
	if len(episodes) > 0 {
		ids := make([]sql.NullInt64, len(episodes))
		for i, ep := range episodes {
			ids[i] = sql.NullInt64{Int64: ep.ID, Valid: true}
		}
		allJobs, err := s.deps.Queries.ListCompleteJobsByEpisodeIDs(ctx, ids)
		if err != nil {
			return 0, 0, err
		}
		for _, job := range allJobs {
			if job.EpisodeID.Valid {
				jobsByEpisode[job.EpisodeID.Int64] = append(jobsByEpisode[job.EpisodeID.Int64], job)
			}
		}
	}
	var titlesByID map[int64]sqlc.Title
	loadTitles := func() {
		if titlesByID != nil {
			return
		}
		titlesByID = map[int64]sqlc.Title{}
		if all, err := s.deps.Queries.ListTitles(ctx); err == nil {
			for _, t := range all {
				titlesByID[t.ID] = t
			}
		}
	}

	sizes := map[string]int64{}
	for _, ep := range episodes {
		hasUsableJobDest := false
		for _, job := range jobsByEpisode[ep.ID] {
			if job.DestPath == "" {
				continue
			}
			resolved := resolvePath(job.DestPath)
			if !pathWithin(resolved, libraryRoot) {
				continue
			}
			info, err := os.Stat(resolved)
			if err != nil || info.IsDir() {
				continue
			}
			hasUsableJobDest = true
			sizes[resolved] = info.Size()
		}
		if !hasUsableJobDest {
			loadTitles()
			var preloaded *sqlc.Title
			if t, ok := titlesByID[ep.TitleID]; ok {
				preloaded = &t
			}
			derived := s.derivedLibraryDestWithTitle(ctx, ep, libraryRoot, preloaded)
			if derived == "" {
				continue
			}
			info, err := os.Stat(derived)
			if err != nil || info.IsDir() {
				continue
			}
			sizes[derived] = info.Size()
		}
	}
	var total int64
	for _, size := range sizes {
		total += size
	}
	return int64(len(episodes)), total, nil
}
func libraryBytesOnDisk(libraryRoot string) int64 {
	var total int64
	_ = filepath.WalkDir(libraryRoot, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			return nil
		}
		resolved := resolvePath(p)
		if !pathWithin(resolved, libraryRoot) {
			return nil
		}
		info, err := os.Stat(resolved)
		if err != nil || info.IsDir() {
			return nil
		}
		total += info.Size()
		return nil
	})
	return total
}

func streamCacheBytes(cacheDir string) int64 {
	entries, err := os.ReadDir(cacheDir)
	if err != nil {
		return 0
	}
	var total int64
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		if strings.HasSuffix(name, ".mp4") || strings.HasSuffix(name, ".mp4.partial") {
			if info, err := e.Info(); err == nil {
				total += info.Size()
			}
		}
	}
	return total
}

// ---- metadata candidates ------------------------------------------------

type candidatesOutput struct {
	Body []metadata.Candidate
}

func registerCandidates(api huma.API, s *Server) {
	huma.Register(api, huma.Operation{
		OperationID: "get_candidates_api_titles__title_id__candidates_get",
		Method:      http.MethodGet,
		Path:        "/api/titles/{title_id}/candidates",
		Summary:     "Get Title Metadata Candidates",
		Tags:        []string{"library"},
	}, func(ctx context.Context, in *titleIDInput) (*candidatesOutput, error) {
		title, err := s.deps.Queries.GetTitle(ctx, in.TitleID)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, errNotFound("Title not found")
		}
		if err != nil {
			return nil, internalErr(s, "get title for candidates", err)
		}
		candidates, err := metadata.FindCandidates(ctx, title.Name, int64Ptr(title.Year), title.Kind, s.deps.TVmaze, s.deps.TMDB)
		if err != nil {
			var unavail *metadata.MetadataUnavailable
			if errors.As(err, &unavail) {
				detail := err.Error()
				if detail == "" {
					detail = "Metadata service unavailable"
				}
				return nil, httpErr(http.StatusServiceUnavailable, detail)
			}
			return nil, internalErr(s, "find candidates", err)
		}
		if candidates == nil {
			candidates = []metadata.Candidate{}
		}
		for i := range candidates {
			if candidates[i].Genres == nil {
				candidates[i].Genres = []string{}
			}
		}
		return &candidatesOutput{Body: candidates}, nil
	})
}

func internalErr(s *Server, what string, err error) error {
	s.deps.Logger.Error("request failed", "operation", what, "error", err)
	return httpErr(http.StatusInternalServerError, "Internal Server Error")
}
