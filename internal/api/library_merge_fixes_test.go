package api

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/zaheen4/circleflix/internal/db/sqlc"
)

const jw4FolderURL = "http://index2.circleftp.net/FILE/English%20%26%20Foreign%20Dubbed%20Movies/2023/John%20Wick%20Chapter%204%20%282023%29%201080p%20BluRay%20%5BMulti%20Audio%5D%20%5BHin%2BEng%2BTam%2BTel%5D%20DDP5.1%20ESub%20x264/"

// Judge I1: the separate-title escape must work even when the posted
// URL is exactly the existing title's current source_url.
func TestAddTitleSeparateTitleSameURL(t *testing.T) {
	t.Parallel()
	env := newMergeEnv(t)
	seedMrRobotEnglish(t, env)
	rec := doPlayback(env.handler, http.MethodPost, "/api/titles",
		fmt.Sprintf(`{"source_url":%q,"as_separate_title":true}`, engFolderURL), loopbackAddr)
	if rec.Code != http.StatusCreated {
		t.Fatalf("same-url separate add = %d (%s), want 201", rec.Code, rec.Body.String())
	}
	if got := robotTitles(t, env); len(got) != 2 {
		t.Fatalf("robot titles = %d, want 2", len(got))
	}
}

// Judge I2: a sparse candidate applied on merge must fill blanks only,
// never wipe existing synopsis/genres/rating or the other external ID.
func TestAddTitleMergeSparseCandidatePreservesMetadata(t *testing.T) {
	t.Parallel()
	env := newMergeEnv(t)
	ctx := context.Background()
	title, e1, _, _ := seedMrRobotEnglish(t, env)
	_ = e1
	if _, err := env.db.ExecContext(ctx,
		`UPDATE titles SET synopsis='orig synopsis', genres='["Drama"]', rating=9.1, tvmaze_id=1871, tmdb_id=NULL WHERE id=?`,
		title.ID); err != nil {
		t.Fatal(err)
	}
	rec := doPlayback(env.handler, http.MethodPost, "/api/titles",
		fmt.Sprintf(`{"source_url":%q,"metadata_candidate":{"external_source":"tmdb","external_id":62560,"name":"Mr Robot","year":2015}}`, dubFolderURL),
		loopbackAddr)
	if rec.Code != http.StatusOK {
		t.Fatalf("merge with candidate = %d (%s), want 200", rec.Code, rec.Body.String())
	}
	got, err := env.queries.GetTitle(ctx, title.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !got.Synopsis.Valid || got.Synopsis.String != "orig synopsis" {
		t.Errorf("synopsis = %v, want preserved 'orig synopsis'", got.Synopsis)
	}
	if got.Genres != `["Drama"]` {
		t.Errorf("genres = %s, want preserved [\"Drama\"]", got.Genres)
	}
	if !got.Rating.Valid || got.Rating.Float64 != 9.1 {
		t.Errorf("rating = %v, want preserved 9.1", got.Rating)
	}
	if !got.TvmazeID.Valid || got.TvmazeID.Int64 != 1871 {
		t.Errorf("tvmaze_id = %v, want preserved 1871", got.TvmazeID)
	}
	if !got.TmdbID.Valid || got.TmdbID.Int64 != 62560 {
		t.Errorf("tmdb_id = %v, want candidate 62560 applied", got.TmdbID)
	}
}

// Judge I3: a TV candidate whose TMDB id collides with an existing
// movie must not merge TV episodes into the movie.
func TestAddTitleExternalKindCollisionVetoes(t *testing.T) {
	t.Parallel()
	env := newMergeEnv(t)
	ctx := context.Background()
	movie, err := env.queries.InsertTitle(ctx, sqlc.InsertTitleParams{
		Kind: "movie", Name: "Some Movie", Genres: `[]`,
		Year: sql.NullInt64{Int64: 2020, Valid: true}, TmdbID: sql.NullInt64{Int64: 62560, Valid: true},
	})
	if err != nil {
		t.Fatal(err)
	}
	rec := doPlayback(env.handler, http.MethodPost, "/api/titles",
		fmt.Sprintf(`{"source_url":%q,"metadata_candidate":{"external_source":"tmdb","external_id":62560,"name":"Mr Robot","year":2015}}`, dubFolderURL),
		loopbackAddr)
	if rec.Code != http.StatusCreated {
		t.Fatalf("kind-collision add = %d (%s), want 201 separate insert", rec.Code, rec.Body.String())
	}
	eps, err := env.queries.ListEpisodesByTitle(ctx, movie.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(eps) != 0 {
		t.Errorf("movie gained %d episodes from TV batch, want 0 (vetoed)", len(eps))
	}
	if got := robotTitles(t, env); len(got) != 1 {
		t.Errorf("robot titles = %d, want 1 separate TV title", len(got))
	}
}

// M5: sameFileURL must compare per segment after unescaping, so an
// encoded %2F inside one segment does not collide with a literal
// path separator, while encoding-form differences still match.
func TestSameFileURLSegments(t *testing.T) {
	t.Parallel()
	cases := []struct {
		a, b string
		want bool
	}{
		{"http://h/a%2Fb/c.mkv", "http://h/a/b/c.mkv", false},
		{"http://h/a%26b.mkv", "http://h/a&b.mkv", true},
		{"http://H/a.mkv", "http://h/a.mkv", true},
		{"http://h/a.mkv", "http://h/a.mkv", true},
		{"http://h/a.mkv", "http://h/b.mkv", false},
	}
	for _, tc := range cases {
		if got := sameFileURL(tc.a, tc.b); got != tc.want {
			t.Errorf("sameFileURL(%q,%q) = %v, want %v", tc.a, tc.b, got, tc.want)
		}
	}
}

// M1: repeated merges/switch-backs must not accumulate duplicate
// sources rows for the same base_url.
func TestMergeSourcesDoNotAccumulate(t *testing.T) {
	t.Parallel()
	env := newMergeEnv(t)
	ctx := context.Background()
	title, _, _, _ := seedMrRobotEnglish(t, env)
	post := func(url string) {
		t.Helper()
		rec := doPlayback(env.handler, http.MethodPost, "/api/titles",
			fmt.Sprintf(`{"source_url":%q}`, url), loopbackAddr)
		if rec.Code >= 300 {
			t.Fatalf("add %s = %d (%s)", url, rec.Code, rec.Body.String())
		}
	}
	post(dubFolderURL)
	post(engFolderURL)
	post(dubFolderURL)
	sources, err := env.queries.ListSourcesByTitle(ctx, title.ID)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]int{}
	for _, src := range sources {
		seen[src.BaseUrl]++
	}
	for base, n := range seen {
		if n != 1 {
			t.Errorf("source %q appears %d times, want 1 (sources=%v)", base, n, seen)
		}
	}
}

// M2: gap-fill must take the old primary's display name and the first
// non-null runtime/airdate/thumb across copies (a superseded copy may
// hold values the current primary lacks).
func TestMergeGapfillFromSupersededCopy(t *testing.T) {
	t.Parallel()
	env := newMergeEnv(t)
	ctx := context.Background()
	title, err := env.queries.InsertTitle(ctx, sqlc.InsertTitleParams{
		Kind: "tv", Name: "Mr. Robot", Genres: `["Drama"]`,
		Year: sql.NullInt64{Int64: 2015, Valid: true}, TmdbID: sql.NullInt64{Int64: 62560, Valid: true},
		SourceUrl: sql.NullString{String: engFolderURL, Valid: true},
	})
	if err != nil {
		t.Fatal(err)
	}
	mk := func(fileURL, status string) sqlc.Episode {
		ep, err := env.queries.InsertEpisode(ctx, sqlc.InsertEpisodeParams{
			TitleID:      title.ID,
			SeasonNumber: sql.NullInt64{Int64: 1, Valid: true},
			Number:       sql.NullInt64{Int64: 1, Valid: true},
			Filename:     sql.NullString{String: fileURL[stringsLastSlash(fileURL)+1:], Valid: true},
			FileUrl:      sql.NullString{String: fileURL, Valid: true},
			Host:         sql.NullString{String: "ftp6.circleftp.net", Valid: true},
			Status:       status,
		})
		if err != nil {
			t.Fatal(err)
		}
		return ep
	}
	primary := mk(engS1E1URL, "available")
	superseded := mk("http://ftp6.circleftp.net/old/s01e01-alt.mkv", "superseded")
	if _, err := env.db.ExecContext(ctx,
		`UPDATE episodes SET name='Pilot', runtime_seconds=3600, airdate='2020-01-01', thumb_relpath='posters/ep1.jpg' WHERE id=?`,
		superseded.ID); err != nil {
		t.Fatal(err)
	}
	_ = primary

	rec := doPlayback(env.handler, http.MethodPost, "/api/titles",
		fmt.Sprintf(`{"source_url":%q}`, dubFolderURL), loopbackAddr)
	if rec.Code != http.StatusOK {
		t.Fatalf("merge = %d (%s), want 200", rec.Code, rec.Body.String())
	}
	var fresh *sqlc.Episode
	for _, ep := range episodesBySlot(t, env, title.ID, 1, 1) {
		if ep.Host.Valid && ep.Host.String == "ftp16.circleftp.net" {
			e := ep
			fresh = &e
		}
	}
	if fresh == nil {
		t.Fatal("no ftp16 primary row after merge")
	}
	if !fresh.Name.Valid || fresh.Name.String != "Pilot" {
		t.Errorf("new row name = %v, want 'Pilot' (old primary name gap-fill)", fresh.Name)
	}
	if !fresh.RuntimeSeconds.Valid || fresh.RuntimeSeconds.Int64 != 3600 {
		t.Errorf("runtime = %v, want 3600 from superseded copy", fresh.RuntimeSeconds)
	}
	if !fresh.Airdate.Valid || fresh.Airdate.String != "2020-01-01" {
		t.Errorf("airdate = %v, want 2020-01-01 from superseded copy", fresh.Airdate)
	}
	if !fresh.ThumbRelpath.Valid || fresh.ThumbRelpath.String != "posters/ep1.jpg" {
		t.Errorf("thumb = %v, want posters/ep1.jpg from superseded copy", fresh.ThumbRelpath)
	}
}

func stringsLastSlash(s string) int {
	for i := len(s) - 1; i >= 0; i-- {
		if s[i] == '/' {
			return i
		}
	}
	return -1
}

// Judge I4: merging a movie supersedes ALL pre-existing rows (like
// make-primary), aggregating history across them.
func TestAddTitleMergeMovieRows(t *testing.T) {
	t.Parallel()
	env := newMergeEnv(t)
	ctx := context.Background()
	title, err := env.queries.InsertTitle(ctx, sqlc.InsertTitleParams{
		Kind: "movie", Name: "John Wick Chapter 4", Genres: `[]`,
		Year: sql.NullInt64{Int64: 2023, Valid: true}, TmdbID: sql.NullInt64{Int64: 603692, Valid: true},
		SourceUrl: sql.NullString{String: "http://index2.circleftp.net/FILE/old/", Valid: true},
	})
	if err != nil {
		t.Fatal(err)
	}
	mk := func(number, progress int64) sqlc.Episode {
		ep, err := env.queries.InsertEpisode(ctx, sqlc.InsertEpisodeParams{
			TitleID:      title.ID,
			SeasonNumber: sql.NullInt64{Int64: 1, Valid: true},
			Number:       sql.NullInt64{Int64: number, Valid: true},
			Filename:     sql.NullString{String: fmt.Sprintf("old-%d.mkv", number), Valid: true},
			Host:         sql.NullString{String: "index.circleftp.net", Valid: true},
			Status:       "available", ProgressSeconds: progress,
		})
		if err != nil {
			t.Fatal(err)
		}
		return ep
	}
	r1 := mk(1, 100)
	r2 := mk(2, 700)
	watched := time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)
	if _, err := env.db.ExecContext(ctx, `UPDATE episodes SET watched_at=? WHERE id=?`, watched, r2.ID); err != nil {
		t.Fatal(err)
	}
	_ = r1

	rec := doPlayback(env.handler, http.MethodPost, "/api/titles",
		fmt.Sprintf(`{"source_url":%q}`, jw4FolderURL), loopbackAddr)
	if rec.Code != http.StatusOK {
		t.Fatalf("movie merge = %d (%s), want 200", rec.Code, rec.Body.String())
	}
	all, err := env.queries.ListEpisodesByTitle(ctx, title.ID)
	if err != nil {
		t.Fatal(err)
	}
	var primaries []sqlc.Episode
	for _, ep := range all {
		if ep.Status != "superseded" {
			primaries = append(primaries, ep)
		}
	}
	if len(primaries) != 1 {
		t.Fatalf("visible primaries = %d (%+v), want exactly 1 new row", len(primaries), all)
	}
	if primaries[0].ProgressSeconds != 700 || !primaries[0].WatchedAt.Valid {
		t.Errorf("new primary progress/watched = %d/%v, want 700/set (aggregated across rows)",
			primaries[0].ProgressSeconds, primaries[0].WatchedAt)
	}
}
