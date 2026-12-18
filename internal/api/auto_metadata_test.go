package api

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/zaheen4/circleflix/internal/db/sqlc"
	"github.com/zaheen4/circleflix/internal/metadata"
)

func fakeTVmazeBody(status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body))}
}

func setFakeTVmaze(env *playbackTestEnv, fn func(r *http.Request) (*http.Response, error)) {
	env.server.deps.TVmaze = &metadata.TVmazeClient{
		BaseURL:    "http://tvmaze.invalid",
		HTTP:       &http.Client{Transport: mergeRoundTripFunc(fn)},
		RetryDelay: time.Millisecond,
	}
	// TMDB without a key returns no candidates without network I/O.
	env.server.deps.TMDB = &metadata.TMDBClient{}
}

const mrRobotTVmazeJSON = `[{"score":0.9,"show":{"id":1871,"name":"Mr. Robot","premiered":"2015-06-24","summary":"<p>Elliot summary</p>","genres":["Drama","Thriller"],"rating":{"average":8.7},"image":null}}]`

func addDubAndGetTitle(t *testing.T, env *playbackTestEnv) sqlc.Title {
	t.Helper()
	rec := doPlayback(env.handler, http.MethodPost, "/api/titles",
		fmt.Sprintf(`{"source_url":%q}`, dubFolderURL), loopbackAddr)
	if rec.Code != http.StatusCreated {
		t.Fatalf("add = %d (%s), want 201", rec.Code, rec.Body.String())
	}
	var id int64
	if _, err := fmt.Sscanf(rec.Body.String(), `{"id":%d`, &id); err != nil || id == 0 {
		t.Fatalf("could not parse created id from %s", rec.Body.String())
	}
	title, err := env.queries.GetTitle(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return title
}

func TestAddTitleAutoMetadataConfident(t *testing.T) {
	t.Parallel()
	env := newMergeEnv(t)
	setFakeTVmaze(env, func(r *http.Request) (*http.Response, error) {
		return fakeTVmazeBody(200, mrRobotTVmazeJSON), nil
	})
	title := addDubAndGetTitle(t, env)
	if !title.TvmazeID.Valid || title.TvmazeID.Int64 != 1871 {
		t.Errorf("tvmaze_id = %v, want 1871 (auto-applied)", title.TvmazeID)
	}
	if title.Name != "Mr. Robot" {
		t.Errorf("name = %q, want candidate name 'Mr. Robot'", title.Name)
	}
	if !title.Synopsis.Valid || !strings.Contains(title.Synopsis.String, "Elliot summary") {
		t.Errorf("synopsis = %v, want applied candidate overview", title.Synopsis)
	}
	if !title.Rating.Valid || title.Rating.Float64 != 8.7 {
		t.Errorf("rating = %v, want 8.7", title.Rating)
	}
}

func TestAddTitleAutoMetadataAmbiguousSkips(t *testing.T) {
	t.Parallel()
	env := newMergeEnv(t)
	body := `[{"score":0.9,"show":{"id":1871,"name":"Mr. Robot","premiered":"2015-06-24","summary":"<p>a</p>","genres":["Drama"],"image":null}},{"score":0.8,"show":{"id":9999,"name":"Mr. Robot","premiered":"2015-01-01","summary":"<p>b</p>","genres":["Drama"],"image":null}}]`
	setFakeTVmaze(env, func(r *http.Request) (*http.Response, error) {
		return fakeTVmazeBody(200, body), nil
	})
	title := addDubAndGetTitle(t, env)
	if title.TvmazeID.Valid {
		t.Errorf("tvmaze_id = %v, want null (ambiguous)", title.TvmazeID)
	}
}

func TestAddTitleAutoMetadataProviderErrorStillAdds(t *testing.T) {
	t.Parallel()
	env := newMergeEnv(t)
	setFakeTVmaze(env, func(r *http.Request) (*http.Response, error) {
		return nil, errors.New("dial failed")
	})
	title := addDubAndGetTitle(t, env)
	if title.TvmazeID.Valid {
		t.Errorf("tvmaze_id = %v, want null on provider error", title.TvmazeID)
	}
}

func TestAddTitleAutoMetadataCollisionSkips(t *testing.T) {
	t.Parallel()
	env := newMergeEnv(t)
	ctx := context.Background()
	if _, err := env.queries.InsertTitle(ctx, sqlc.InsertTitleParams{
		Kind: "tv", Name: "Existing Holder", Genres: `[]`,
		TvmazeID: sql.NullInt64{Int64: 1871, Valid: true},
	}); err != nil {
		t.Fatal(err)
	}
	setFakeTVmaze(env, func(r *http.Request) (*http.Response, error) {
		return fakeTVmazeBody(200, mrRobotTVmazeJSON), nil
	})
	title := addDubAndGetTitle(t, env)
	if title.TvmazeID.Valid {
		t.Errorf("tvmaze_id = %v, want null (collision with existing title)", title.TvmazeID)
	}
}
