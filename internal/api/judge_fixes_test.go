package api

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/zaheen4/circleflix/internal/db/sqlc"
	"github.com/zaheen4/circleflix/internal/metadata"
	"github.com/zaheen4/circleflix/internal/playback"
	"github.com/zaheen4/circleflix/internal/streaming"
)

// Judge I1: a title holding BOTH provider IDs re-matched to one of
// them must clear the other (wrong) ID.
func TestRematchBothIDsClearsOther(t *testing.T) {
	t.Parallel()
	env := newPlaybackEnv(t, playback.Options{}, streaming.Options{MaxBytes: 1 << 30})
	ctx := context.Background()
	title, err := env.queries.InsertTitle(ctx, sqlc.InsertTitleParams{
		Kind: "tv", Name: "Wrong Show", Genres: `["Wrong"]`,
		Year:     sql.NullInt64{Int64: 1999, Valid: true},
		TvmazeID: sql.NullInt64{Int64: 111, Valid: true},
		TmdbID:   sql.NullInt64{Int64: 222, Valid: true},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := env.db.ExecContext(ctx, `UPDATE titles SET synopsis='wrong' WHERE id=?`, title.ID); err != nil {
		t.Fatal(err)
	}
	rec := doPlayback(env.handler, http.MethodPost, fmt.Sprintf("/api/titles/%d/match", title.ID),
		`{"candidate":{"external_source":"tmdb","external_id":222,"name":"Right Show","year":2020,"overview":"right","genres":["Drama"]}}`,
		loopbackAddr)
	if rec.Code != http.StatusOK {
		t.Fatalf("rematch = %d (%s), want 200", rec.Code, rec.Body.String())
	}
	got, err := env.queries.GetTitle(ctx, title.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.TvmazeID.Valid {
		t.Errorf("tvmaze_id = %v, want cleared when re-matching despite TMDB id already matching", got.TvmazeID)
	}
	if !got.TmdbID.Valid || got.TmdbID.Int64 != 222 {
		t.Errorf("tmdb_id = %v, want 222 kept", got.TmdbID)
	}
}

// Judge I3: replace-mode re-match clears per-episode enrichment
// written from the wrong show.
func TestRematchClearsEpisodeEnrichment(t *testing.T) {
	t.Parallel()
	env := newPlaybackEnv(t, playback.Options{}, streaming.Options{MaxBytes: 1 << 30})
	ctx := context.Background()
	title, err := env.queries.InsertTitle(ctx, sqlc.InsertTitleParams{
		Kind: "tv", Name: "Wrong Show", Genres: `[]`,
		TvmazeID: sql.NullInt64{Int64: 111, Valid: true},
	})
	if err != nil {
		t.Fatal(err)
	}
	ep, err := env.queries.InsertEpisode(ctx, sqlc.InsertEpisodeParams{
		TitleID:        title.ID,
		SeasonNumber:   sql.NullInt64{Int64: 1, Valid: true},
		Number:         sql.NullInt64{Int64: 1, Valid: true},
		Name:           sql.NullString{String: "Wrong Episode", Valid: true},
		Airdate:        sql.NullString{String: "1999-01-01", Valid: true},
		RuntimeSeconds: sql.NullInt64{Int64: 3600, Valid: true},
		ThumbRelpath:   sql.NullString{String: "posters/ep-1.jpg", Valid: true},
		Status:         "available",
	})
	if err != nil {
		t.Fatal(err)
	}
	rec := doPlayback(env.handler, http.MethodPost, fmt.Sprintf("/api/titles/%d/match", title.ID),
		`{"candidate":{"external_source":"tmdb","external_id":222,"name":"Right Show","year":2020,"overview":"right"}}`,
		loopbackAddr)
	if rec.Code != http.StatusOK {
		t.Fatalf("rematch = %d (%s), want 200", rec.Code, rec.Body.String())
	}
	got, err := env.queries.GetEpisode(ctx, ep.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Name.Valid || got.Airdate.Valid || got.RuntimeSeconds.Valid || got.ThumbRelpath.Valid {
		t.Errorf("episode enrichment after replace = name %v airdate %v runtime %v thumb %v, want all null",
			got.Name, got.Airdate, got.RuntimeSeconds, got.ThumbRelpath)
	}
}

// Judge I3: a re-match must not race an in-flight lazy enrichment.
func TestRematchBlockedWhileEnrichRunning(t *testing.T) {
	t.Parallel()
	env := newPlaybackEnv(t, playback.Options{}, streaming.Options{MaxBytes: 1 << 30})
	ctx := context.Background()
	title, err := env.queries.InsertTitle(ctx, sqlc.InsertTitleParams{
		Kind: "tv", Name: "Wrong Show", Genres: `[]`,
		TvmazeID: sql.NullInt64{Int64: 111, Valid: true},
	})
	if err != nil {
		t.Fatal(err)
	}
	env.server.enrichRunning.Store(title.ID, true)
	defer env.server.enrichRunning.Delete(title.ID)
	rec := doPlayback(env.handler, http.MethodPost, fmt.Sprintf("/api/titles/%d/match", title.ID),
		`{"candidate":{"external_source":"tmdb","external_id":222,"name":"Right Show","year":2020}}`,
		loopbackAddr)
	if rec.Code != http.StatusConflict {
		t.Fatalf("rematch during enrich = %d (%s), want 409", rec.Code, rec.Body.String())
	}
}

// Judge I5: same-candidate re-match (only ID held is the candidate's)
// is not a replace — blanks preserved.
func TestRematchSameCandidatePreserves(t *testing.T) {
	t.Parallel()
	env := newPlaybackEnv(t, playback.Options{}, streaming.Options{MaxBytes: 1 << 30})
	ctx := context.Background()
	title, err := env.queries.InsertTitle(ctx, sqlc.InsertTitleParams{
		Kind: "tv", Name: "Right Show", Genres: `["Drama"]`,
		TmdbID: sql.NullInt64{Int64: 222, Valid: true},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := env.db.ExecContext(ctx, `UPDATE titles SET synopsis='keep me' WHERE id=?`, title.ID); err != nil {
		t.Fatal(err)
	}
	rec := doPlayback(env.handler, http.MethodPost, fmt.Sprintf("/api/titles/%d/match", title.ID),
		`{"candidate":{"external_source":"tmdb","external_id":222,"name":"Right Show","year":2020}}`,
		loopbackAddr)
	if rec.Code != http.StatusOK {
		t.Fatalf("same-candidate match = %d (%s), want 200", rec.Code, rec.Body.String())
	}
	got, err := env.queries.GetTitle(ctx, title.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !got.Synopsis.Valid || got.Synopsis.String != "keep me" {
		t.Errorf("synopsis = %v, want preserved on same-candidate match", got.Synopsis)
	}
}

func setFakeTMDB(env *playbackTestEnv, genreStatus int) {
	env.server.deps.TMDB = &metadata.TMDBClient{
		BaseURL: "http://tmdb.invalid/3",
		APIKey:  "test-key",
		HTTP: &http.Client{Transport: mergeRoundTripFunc(func(r *http.Request) (*http.Response, error) {
			switch {
			case strings.Contains(r.URL.Path, "/genre/"):
				return fakeTVmazeBody(genreStatus, `{"genres":[{"id":18,"name":"Drama"}]}`), nil
			case strings.Contains(r.URL.Path, "/search/movie"):
				return fakeTVmazeBody(200, `{"results":[{"id":603692,"title":"John Wick: Chapter 4","release_date":"2023-03-22","overview":"John Wick movie overview","vote_average":7.7,"genre_ids":[18],"poster_path":null}]}`), nil
			case strings.Contains(r.URL.Path, "/search/tv"):
				return fakeTVmazeBody(200, `{"results":[{"id":62560,"name":"Mr. Robot","first_air_date":"2015-06-24","overview":"tmdb robot overview","vote_average":8.4,"genre_ids":[18],"poster_path":null}]}`), nil
			}
			return fakeTVmazeBody(404, `{}`), nil
		})},
	}
}

// Judge I5: movie auto-match via TMDB (success path).
func TestAddTitleAutoMetadataMovieTMDB(t *testing.T) {
	t.Parallel()
	env := newMergeEnv(t)
	setFakeTMDB(env, 200)
	rec := doPlayback(env.handler, http.MethodPost, "/api/titles",
		fmt.Sprintf(`{"source_url":%q}`, jw4FolderURL), loopbackAddr)
	if rec.Code != http.StatusCreated {
		t.Fatalf("movie add = %d (%s), want 201", rec.Code, rec.Body.String())
	}
	var found *sqlc.Title
	for _, title := range robotTitles(t, env) {
		if title.Name == "x" {
			continue
		}
		_ = title
	}
	titles, err := env.queries.ListTitles(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for i := range titles {
		if titles[i].TmdbID.Valid && titles[i].TmdbID.Int64 == 603692 {
			found = &titles[i]
		}
	}
	if found == nil {
		t.Fatal("no title with tmdb 603692 after movie add")
	}
	if !found.Synopsis.Valid || !strings.Contains(found.Synopsis.String, "John Wick movie") {
		t.Errorf("synopsis = %v, want TMDB overview applied", found.Synopsis)
	}
}

// Judge I2/I5: TVmaze error aborts auto-match entirely (uniqueness
// unprovable), even when TMDB has a confident candidate.
func TestAddTitleAutoMetadataTVmazeErrorSkipsTMDB(t *testing.T) {
	t.Parallel()
	env := newMergeEnv(t)
	setFakeTVmaze(env, func(r *http.Request) (*http.Response, error) {
		return nil, errors.New("dial failed")
	})
	setFakeTMDB(env, 200)
	title := addDubAndGetTitle(t, env)
	if title.TmdbID.Valid || title.TvmazeID.Valid {
		t.Errorf("ids = tmdb %v tvmaze %v, want both null when TVmaze errored", title.TmdbID, title.TvmazeID)
	}
}

// Judge I5/Focus 5: TMDB genre-map failure must not block auto-match.
func TestAddTitleAutoMetadataTMDBGenreFailure(t *testing.T) {
	t.Parallel()
	env := newMergeEnv(t)
	setFakeTVmaze(env, func(r *http.Request) (*http.Response, error) {
		return fakeTVmazeBody(200, `[]`), nil
	})
	setFakeTMDB(env, 500)
	title := addDubAndGetTitle(t, env)
	_ = title
	titles, err := env.queries.ListTitles(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	ok := false
	for _, t2 := range titles {
		if t2.TmdbID.Valid && t2.TmdbID.Int64 == 62560 {
			ok = true
		}
	}
	if !ok {
		t.Error("tmdb candidate not applied when genre endpoint failed (dub add is TV; TMDB tv search expected)")
	}
}

// Judge I5/Focus 3: re-adding the same folder after auto-rename
// resolves to the same title (no duplicate).
func TestReaddAfterAutoRenameResolves(t *testing.T) {
	t.Parallel()
	env := newMergeEnv(t)
	setFakeTVmaze(env, func(r *http.Request) (*http.Response, error) {
		return fakeTVmazeBody(200, mrRobotTVmazeJSON), nil
	})
	first := addDubAndGetTitle(t, env)
	if !first.TvmazeID.Valid {
		t.Fatal("precondition: auto-match did not apply")
	}
	rec := doPlayback(env.handler, http.MethodPost, "/api/titles",
		fmt.Sprintf(`{"source_url":%q}`, dubFolderURL), loopbackAddr)
	if rec.Code != http.StatusOK {
		t.Fatalf("re-add = %d (%s), want 200 no-op", rec.Code, rec.Body.String())
	}
	if got := robotTitles(t, env); len(got) != 1 {
		t.Errorf("robot titles after re-add = %d, want 1", len(got))
	}
}
