package api

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"testing"

	"github.com/zaheen4/circleflix/internal/db/sqlc"
	"github.com/zaheen4/circleflix/internal/playback"
	"github.com/zaheen4/circleflix/internal/streaming"
)

func TestRematchReplacesIdentity(t *testing.T) {
	t.Parallel()
	env := newPlaybackEnv(t, playback.Options{}, streaming.Options{MaxBytes: 1 << 30})
	ctx := context.Background()
	rating := 1.0
	_ = rating
	title, err := env.queries.InsertTitle(ctx, sqlc.InsertTitleParams{
		Kind: "tv", Name: "Wrong Show", Genres: `["Wrong"]`,
		Year: sql.NullInt64{Int64: 1999, Valid: true},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := env.db.ExecContext(ctx,
		`UPDATE titles SET synopsis='wrong synopsis', rating=1.0, tvmaze_id=111, poster_relpath='posters/tvmaze-111.jpg' WHERE id=?`,
		title.ID); err != nil {
		t.Fatal(err)
	}

	rec := doPlayback(env.handler, http.MethodPost, fmt.Sprintf("/api/titles/%d/match", title.ID),
		`{"candidate":{"external_source":"tmdb","external_id":222,"name":"Right Show","year":2020,"overview":"right synopsis","genres":["Drama"],"rating":8.5}}`,
		loopbackAddr)
	if rec.Code != http.StatusOK {
		t.Fatalf("rematch = %d (%s), want 200", rec.Code, rec.Body.String())
	}
	got, err := env.queries.GetTitle(ctx, title.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.TvmazeID.Valid {
		t.Errorf("tvmaze_id = %v, want cleared on replace", got.TvmazeID)
	}
	if !got.TmdbID.Valid || got.TmdbID.Int64 != 222 {
		t.Errorf("tmdb_id = %v, want 222", got.TmdbID)
	}
	if !got.Synopsis.Valid || got.Synopsis.String != "right synopsis" {
		t.Errorf("synopsis = %v, want 'right synopsis'", got.Synopsis)
	}
	if got.Genres != `["Drama"]` {
		t.Errorf("genres = %s, want [\"Drama\"]", got.Genres)
	}
	if !got.Rating.Valid || got.Rating.Float64 != 8.5 {
		t.Errorf("rating = %v, want 8.5", got.Rating)
	}
	if got.PosterRelpath.Valid {
		t.Errorf("poster_relpath = %v, want cleared (candidate has no poster)", got.PosterRelpath)
	}
	if got.Name != "Right Show" {
		t.Errorf("name = %s, want candidate name applied", got.Name)
	}
}

func TestInitialMatchPreservesBlanks(t *testing.T) {
	t.Parallel()
	env := newPlaybackEnv(t, playback.Options{}, streaming.Options{MaxBytes: 1 << 30})
	ctx := context.Background()
	title, err := env.queries.InsertTitle(ctx, sqlc.InsertTitleParams{
		Kind: "tv", Name: "Some Show", Genres: `["Drama"]`,
		Year: sql.NullInt64{Int64: 2020, Valid: true},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := env.db.ExecContext(ctx, `UPDATE titles SET synopsis='keep me' WHERE id=?`, title.ID); err != nil {
		t.Fatal(err)
	}

	rec := doPlayback(env.handler, http.MethodPost, fmt.Sprintf("/api/titles/%d/match", title.ID),
		`{"candidate":{"external_source":"tmdb","external_id":333,"name":"Some Show","year":2020}}`,
		loopbackAddr)
	if rec.Code != http.StatusOK {
		t.Fatalf("initial match = %d (%s), want 200", rec.Code, rec.Body.String())
	}
	got, err := env.queries.GetTitle(ctx, title.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !got.Synopsis.Valid || got.Synopsis.String != "keep me" {
		t.Errorf("synopsis = %v, want preserved 'keep me' on initial sparse match", got.Synopsis)
	}
	if got.Genres != `["Drama"]` {
		t.Errorf("genres = %s, want preserved [\"Drama\"]", got.Genres)
	}
	if !got.TmdbID.Valid || got.TmdbID.Int64 != 333 {
		t.Errorf("tmdb_id = %v, want 333", got.TmdbID)
	}
}
