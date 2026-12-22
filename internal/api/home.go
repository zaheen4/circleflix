package api

import (
	"context"
	"net/http"
	"sort"

	"github.com/danielgtaylor/huma/v2"

	"github.com/zaheen4/circleflix/internal/db/sqlc"
)

// ContinueWatchingOut mirrors schemas.ContinueWatchingOut.
type ContinueWatchingOut struct {
	Title            TitleOut   `json:"title"`
	Episode          EpisodeOut `json:"episode"`
	RuntimeSeconds   *int64     `json:"runtime_seconds"`
	ProgressFraction *float64   `json:"progress_fraction"`
}

// HomeOut mirrors schemas.HomeOut.
type HomeOut struct {
	ContinueWatching []ContinueWatchingOut `json:"continue_watching"`
	RecentlyAdded    []TitleOut            `json:"recently_added"`
}

type homeOutput struct {
	Body HomeOut
}

func registerHome(api huma.API, s *Server) {
	huma.Register(api, huma.Operation{
		OperationID: "get_home_api_home_get",
		Method:      http.MethodGet,
		Path:        "/api/home",
		Summary:     "Get Home",
		Tags:        []string{"library"},
	}, func(ctx context.Context, _ *struct{}) (*homeOutput, error) {
		out, err := s.homePayload(ctx)
		if err != nil {
			return nil, err
		}
		return &homeOutput{Body: *out}, nil
	})
}

// homePayload mirrors library.get_home: titles in recent order, one
// continue-watching entry per started-but-unfinished title.
func (s *Server) homePayload(ctx context.Context) (*HomeOut, error) {
	titles, err := s.deps.Queries.ListTitles(ctx)
	if err != nil {
		return nil, internalErr(s, "home titles", err)
	}
	ordered := append([]sqlc.Title{}, titles...)
	sort.SliceStable(ordered, func(i, j int) bool {
		if !ordered[i].CreatedAt.Equal(ordered[j].CreatedAt) {
			return ordered[i].CreatedAt.After(ordered[j].CreatedAt)
		}
		return ordered[i].ID > ordered[j].ID
	})
	aggRows, err := s.deps.Queries.TitleEpisodeAggregates(ctx)
	if err != nil {
		return nil, internalErr(s, "home aggregates", err)
	}
	aggByTitle := map[int64]aggregates{}
	runtimeTitleIDs := map[int64]bool{}
	for _, row := range aggRows {
		agg := aggregatesFromRow(row)
		aggByTitle[row.TitleID] = agg
		if agg.hasRuntime {
			runtimeTitleIDs[row.TitleID] = true
		}
	}
	out := HomeOut{ContinueWatching: []ContinueWatchingOut{}, RecentlyAdded: []TitleOut{}}
	// Aggregates prove "not started" (nothing watched, downloaded, or
	// progressed) without loading episodes; started titles' episodes
	// load in ONE batched query instead of one per title.
	startedIDs := []int64{}
	startedSet := map[int64]bool{}
	for _, title := range ordered {
		agg := aggByTitle[title.ID]
		if agg.watched == 0 && agg.downloaded == 0 && agg.fraction == 0 {
			continue
		}
		startedSet[title.ID] = true
		startedIDs = append(startedIDs, title.ID)
	}
	episodesByTitle := map[int64][]sqlc.Episode{}
	if len(startedIDs) > 0 {
		allEpisodes, err := s.deps.Queries.ListEpisodesByTitleIDs(ctx, startedIDs)
		if err != nil {
			return nil, internalErr(s, "home episodes", err)
		}
		for _, ep := range allEpisodes {
			episodesByTitle[ep.TitleID] = append(episodesByTitle[ep.TitleID], ep)
		}
	}
	for _, title := range ordered {
		if !startedSet[title.ID] {
			continue
		}
		episodes := episodesByTitle[title.ID]
		sort.SliceStable(episodes, func(i, j int) bool { return episodeLess(episodes[i], episodes[j]) })
		playable := []sqlc.Episode{}
		for _, ep := range episodes {
			// Superseded copies are hidden duplicates: they must not
			// count as unwatched next episodes or block suppression.
			if ep.Status != "unmatched" && ep.Status != "superseded" {
				playable = append(playable, ep)
			}
		}
		if len(playable) == 0 {
			continue
		}
		allWatched := true
		for _, ep := range playable {
			if !ep.WatchedAt.Valid {
				allWatched = false
				break
			}
		}
		if allWatched {
			continue
		}
		started := false
		for _, ep := range playable {
			if ep.WatchedAt.Valid || ep.Status == "downloaded" || ep.ProgressSeconds > 0 {
				started = true
				break
			}
		}
		if !started {
			continue
		}
		var next *sqlc.Episode
		for i := range playable {
			if !playable[i].WatchedAt.Valid {
				next = &playable[i]
				break
			}
		}
		if next == nil {
			continue
		}
		var runtimeSeconds *int64
		if next.RuntimeSeconds.Valid {
			v := next.RuntimeSeconds.Int64
			runtimeSeconds = &v
		}
		var progressFraction *float64
		if runtimeSeconds != nil && *runtimeSeconds != 0 {
			fraction := float64(next.ProgressSeconds) / float64(*runtimeSeconds)
			if fraction < 0 {
				fraction = 0
			}
			if fraction > 1 {
				fraction = 1
			}
			progressFraction = &fraction
		}
		out.ContinueWatching = append(out.ContinueWatching, ContinueWatchingOut{
			Title:            titleOutFrom(title, aggByTitle[title.ID]),
			Episode:          episodeOutFrom(*next),
			RuntimeSeconds:   runtimeSeconds,
			ProgressFraction: progressFraction,
		})
	}
	for i, title := range ordered {
		if i >= 10 {
			break
		}
		out.RecentlyAdded = append(out.RecentlyAdded, titleOutFrom(title, aggByTitle[title.ID]))
	}
	return &out, nil
}
