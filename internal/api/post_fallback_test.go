package api

import (
	"context"
	"database/sql"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zaheen4/circleflix/internal/db/sqlc"
	"github.com/zaheen4/circleflix/internal/metadata"
	"github.com/zaheen4/circleflix/internal/scraper"
)

type fallbackRoundTripFunc func(r *http.Request) (*http.Response, error)

func (f fallbackRoundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func fallbackResponse(status int, contentType, body string) *http.Response {
	h := http.Header{}
	if contentType != "" {
		h.Set("Content-Type", contentType)
	}
	return &http.Response{StatusCode: status, Header: h, Body: io.NopCloser(strings.NewReader(body))}
}

// newFallbackEnv wires the merge fake FTP transport plus fake
// CircleFTP posts/upload endpoints, with empty metadata providers so
// only the post fallback can fill anything.
func newFallbackEnv(t *testing.T, postsJSON, detailJSON string) *playbackTestEnv {
	t.Helper()
	env := newMergeEnv(t)
	ftp := mergeTransport()
	env.server.deps.Scraper = &scraper.Client{
		HTTP: &http.Client{Transport: fallbackRoundTripFunc(func(r *http.Request) (*http.Response, error) {
			switch {
			case strings.Contains(r.URL.Host, ":5000") && strings.Contains(r.URL.Path, "/api/posts/"):
				return fallbackResponse(200, "application/json", detailJSON), nil
			case strings.Contains(r.URL.Host, ":5000") && strings.Contains(r.URL.Path, "/api/posts"):
				return fallbackResponse(200, "application/json", postsJSON), nil
			case strings.Contains(r.URL.Host, ":5000") && strings.Contains(r.URL.Path, "/uploads/"):
				return fallbackResponse(200, "image/jpeg", "fakeimagebytes"), nil
			}
			return ftp.RoundTrip(r)
		})},
		RetryDelay: time.Millisecond,
	}
	env.server.deps.TVmaze = &metadata.TVmazeClient{
		BaseURL:    "http://tvmaze.invalid",
		HTTP:       &http.Client{Transport: mergeRoundTripFunc(func(r *http.Request) (*http.Response, error) { return fakeTVmazeBody(200, `[]`), nil })},
		RetryDelay: time.Millisecond,
	}
	env.server.deps.TMDB = &metadata.TMDBClient{}
	return env
}

func TestAddTitlePostFallbackFillsPosterCoverSynopsis(t *testing.T) {
	t.Parallel()
	postsJSON := `{"posts":[{"id":4242,"name":"Mr Robot","title":"Mr. Robot (TV Series 2015-2019) [Dual Audio] [Hin+Eng]","type":"series","year":2015,"quality":"1080p TV Series Dub","image":"poster123.jpg","metaData":"<p>Elliot synopsis from post</p>","watchTime":"","categories":[{"name":"Dubbed TV Series & Shows"}]}]}`
	detailJSON := `{"id":4242,"cover":"cover456.jpg","metaData":"<p>Elliot synopsis from post</p>","watchTime":""}`
	env := newFallbackEnv(t, postsJSON, detailJSON)

	title := addDubAndGetTitle(t, env)
	if !title.PosterRelpath.Valid || title.PosterRelpath.String != "data/posters/circleftp-4242.jpg" {
		t.Errorf("poster = %v, want data/posters/circleftp-4242.jpg", title.PosterRelpath)
	}
	if !title.BackdropRelpath.Valid || title.BackdropRelpath.String != "data/posters/circleftp-4242-backdrop.jpg" {
		t.Errorf("backdrop = %v, want data/posters/circleftp-4242-backdrop.jpg", title.BackdropRelpath)
	}
	if !title.Synopsis.Valid || !strings.Contains(title.Synopsis.String, "Elliot synopsis from post") || strings.Contains(title.Synopsis.String, "<p>") {
		t.Errorf("synopsis = %v, want stripped post synopsis", title.Synopsis)
	}
	if _, err := os.Stat(filepath.Join(env.cfg.PostersDir(), "circleftp-4242.jpg")); err != nil {
		t.Errorf("poster file missing: %v", err)
	}
	if _, err := os.Stat(filepath.Join(env.cfg.PostersDir(), "circleftp-4242-backdrop.jpg")); err != nil {
		t.Errorf("backdrop file missing: %v", err)
	}
}

// Year tolerance: CircleFTP sometimes lists a different year than
// the folder-derived title year (festival vs release), so an exact
// normalized-name + kind match within one year still counts.
func TestFindExactPostMatchYearTolerance(t *testing.T) {
	t.Parallel()
	title := sqlc.Title{Kind: "movie", Name: "Ex Machina", Year: sql.NullInt64{Int64: 2015, Valid: true}}
	yr := func(s string) *string { return &s }
	cases := []struct {
		postYear string
		want     bool
	}{
		{"2015", true},
		{"2014", true},
		{"2016", true},
		{"2014-10-26", true},
		{"2013", false},
		{"2017", false},
		{"", false},
	}
	for _, tc := range cases {
		results := []scraper.PostSummary{{PostID: 1, Name: "Ex Machina", Type: "singleVideo", Year: yr(tc.postYear)}}
		got := findExactPostMatch(title, results)
		if tc.want && got == nil {
			t.Errorf("year %q: got nil, want match", tc.postYear)
		}
		if !tc.want && got != nil {
			t.Errorf("year %q: got match, want nil", tc.postYear)
		}
	}
}

// Backdrop fill must run even when a poster already exists (e.g.
// from a TVmaze auto-match, which carries no backdrop).
func TestAutoPostFallbackFillsBackdropWhenPosterExists(t *testing.T) {
	t.Parallel()
	postsJSON := `{"posts":[{"id":4242,"name":"Mr Robot","title":"Mr. Robot (TV Series 2015-2019) [Dual Audio] [Hin+Eng]","type":"series","year":2015,"quality":"1080p TV Series Dub","image":"poster123.jpg","metaData":"<p>Elliot synopsis from post</p>","watchTime":"","categories":[{"name":"Dubbed TV Series & Shows"}]}]}`
	detailJSON := `{"id":4242,"cover":"cover456.jpg","metaData":"<p>Elliot synopsis from post</p>","watchTime":""}`
	env := newFallbackEnv(t, postsJSON, detailJSON)
	ctx := context.Background()
	title, err := env.queries.InsertTitle(ctx, sqlc.InsertTitleParams{
		Kind: "tv", Name: "Mr Robot", Genres: `["Drama"]`,
		Year:          sql.NullInt64{Int64: 2015, Valid: true},
		PosterRelpath: sql.NullString{String: "posters/tvmaze-1871.jpg", Valid: true},
	})
	if err != nil {
		t.Fatal(err)
	}
	env.server.autoPostFallback(ctx, title.ID)
	got, err := env.queries.GetTitle(ctx, title.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !got.BackdropRelpath.Valid || got.BackdropRelpath.String != "data/posters/circleftp-4242-backdrop.jpg" {
		t.Errorf("backdrop = %v, want circleftp-4242-backdrop.jpg", got.BackdropRelpath)
	}
	if !got.PosterRelpath.Valid || got.PosterRelpath.String != "posters/tvmaze-1871.jpg" {
		t.Errorf("poster = %v, want unchanged posters/tvmaze-1871.jpg", got.PosterRelpath)
	}
}

func TestAddTitlePostFallbackMovieRuntime(t *testing.T) {
	t.Parallel()
	postsJSON := `{"posts":[{"id":4243,"name":"John Wick Chapter 4","title":"John Wick Chapter 4 (2023)","type":"singleVideo","year":2023,"quality":"1080p BluRay Hindi Dub","image":"poster789.jpg","metaData":"<p>Wick synopsis from post</p>","watchTime":"2h 49m","categories":[{"name":"English & Foreign Hindi Dubbed Movies"}]}]}`
	detailJSON := `{"id":4243,"cover":"cover789.jpg","metaData":"<p>Wick synopsis from post</p>","watchTime":"2h 49m"}`
	env := newFallbackEnv(t, postsJSON, detailJSON)

	rec := doPlayback(env.handler, http.MethodPost, "/api/titles",
		fmt.Sprintf(`{"source_url":%q}`, jw4FolderURL), loopbackAddr)
	if rec.Code != http.StatusCreated {
		t.Fatalf("movie add = %d (%s), want 201", rec.Code, rec.Body.String())
	}
	var id int64
	if _, err := fmt.Sscanf(rec.Body.String(), `{"id":%d`, &id); err != nil {
		t.Fatalf("parse id: %v", err)
	}
	title, err := env.queries.GetTitle(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	if !title.PosterRelpath.Valid || title.PosterRelpath.String != "data/posters/circleftp-4243.jpg" {
		t.Errorf("poster = %v, want circleftp-4243 poster", title.PosterRelpath)
	}
	eps, err := env.queries.ListEpisodesByTitle(context.Background(), id)
	if err != nil || len(eps) == 0 {
		t.Fatalf("episodes err=%v len=%d", err, len(eps))
	}
	if !eps[0].RuntimeSeconds.Valid || eps[0].RuntimeSeconds.Int64 != 10140 {
		t.Errorf("runtime = %v, want 10140 (2h 49m)", eps[0].RuntimeSeconds)
	}
}
