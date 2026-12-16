package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"github.com/zaheen4/circleflix/internal/db/sqlc"
)

type episodePatchInput struct {
	EpisodeID int64 `path:"episode_id"`
	Body      struct {
		SeasonNumber *int64 `json:"season_number,omitempty" nullable:"true" minimum:"0"`
		Number       *int64 `json:"number,omitempty" nullable:"true" minimum:"0"`
	}
	RawBody []byte `raw:"true"`
}

// registerEpisodePatch implements PATCH /api/episodes/{episode_id}
// (library.patch_episode): field-set-aware season/number remap, unmatched
// -> available when fully remapped, and season-tab creation for TV.
func registerEpisodePatch(api huma.API, s *Server) {
	huma.Register(api, huma.Operation{
		OperationID: "patch_episode_api_episodes__episode_id__patch",
		Method:      http.MethodPatch,
		Path:        "/api/episodes/{episode_id}",
		Summary:     "Patch Episode",
		Tags:        []string{"library"},
	}, func(ctx context.Context, in *episodePatchInput) (*episodeOutput, error) {
		ep, err := s.getEpisodeOr404(ctx, in.EpisodeID)
		if err != nil {
			return nil, err
		}
		provided := map[string]bool{}
		if len(in.RawBody) > 0 {
			var raw map[string]json.RawMessage
			if err := json.Unmarshal(in.RawBody, &raw); err == nil {
				for k := range raw {
					provided[k] = true
				}
			}
		}
		seasonNumber := ep.SeasonNumber
		number := ep.Number
		if provided["season_number"] {
			if in.Body.SeasonNumber == nil {
				seasonNumber = sql.NullInt64{}
			} else {
				seasonNumber = sql.NullInt64{Int64: *in.Body.SeasonNumber, Valid: true}
			}
			if err := s.deps.Queries.SetEpisodeSeasonNumber(ctx, sqlc.SetEpisodeSeasonNumberParams{
				SeasonNumber: seasonNumber, ID: ep.ID,
			}); err != nil {
				return nil, internalErr(s, "patch episode season", err)
			}
		}
		if provided["number"] {
			if in.Body.Number == nil {
				number = sql.NullInt64{}
			} else {
				number = sql.NullInt64{Int64: *in.Body.Number, Valid: true}
			}
			if err := s.deps.Queries.SetEpisodeNumber(ctx, sqlc.SetEpisodeNumberParams{
				Number: number, ID: ep.ID,
			}); err != nil {
				return nil, internalErr(s, "patch episode number", err)
			}
		}
		if ep.Status == "unmatched" && seasonNumber.Valid && number.Valid {
			if err := s.deps.Queries.SetEpisodeStatus(ctx, sqlc.SetEpisodeStatusParams{
				Status: "available", ID: ep.ID,
			}); err != nil {
				return nil, internalErr(s, "patch episode status", err)
			}
		}
		if seasonNumber.Valid {
			title, err := s.deps.Queries.GetTitle(ctx, ep.TitleID)
			if err == nil && title.Kind == "tv" {
				_, seasonErr := s.deps.Queries.GetSeasonByTitleNumber(ctx, sqlc.GetSeasonByTitleNumberParams{
					TitleID: title.ID, Number: seasonNumber.Int64,
				})
				if errors.Is(seasonErr, sql.ErrNoRows) {
					if _, err := s.deps.Queries.InsertSeason(ctx, sqlc.InsertSeasonParams{
						TitleID: title.ID, Number: seasonNumber.Int64,
					}); err != nil {
						return nil, internalErr(s, "create season tab", err)
					}
				}
			}
		}
		got, err := s.deps.Queries.GetEpisode(ctx, ep.ID)
		if err != nil {
			return nil, internalErr(s, "reload episode", err)
		}
		return &episodeOutput{Body: episodeOutFrom(got)}, nil
	})
}
