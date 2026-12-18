package metadata

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func int64p(v int64) *int64 { return &v }

func TestPickConfidentMatch(t *testing.T) {
	t.Parallel()
	mk := func(src string, id int64, name string, year *int64) Candidate {
		return Candidate{ExternalSource: src, ExternalID: id, Name: name, Year: year}
	}
	cases := []struct {
		name       string
		candidates []Candidate
		title      string
		year       *int64
		wantID     int64 // 0 = nil
	}{
		{"unique exact", []Candidate{mk("tmdb", 1, "Mr. Robot", int64p(2015))}, "Mr Robot", int64p(2015), 1},
		{"two same-source same name+year ambiguous", []Candidate{mk("tmdb", 1, "Mr. Robot", int64p(2015)), mk("tmdb", 2, "Mr. Robot", int64p(2015))}, "Mr Robot", int64p(2015), 0},
		{"cross-provider two agreements ambiguous", []Candidate{mk("tmdb", 1, "Mr. Robot", int64p(2015)), mk("tvmaze", 2, "Mr. Robot", int64p(2015))}, "Mr Robot", int64p(2015), 0},
		{"nil derived year cross-provider different years", []Candidate{mk("tmdb", 1, "Mr. Robot", int64p(2015)), mk("tvmaze", 2, "Mr. Robot", int64p(2019))}, "Mr Robot", nil, 0},
		{"year mismatch", []Candidate{mk("tmdb", 1, "Mr. Robot", int64p(2020))}, "Mr Robot", int64p(2015), 0},
		{"nil derived year unique name", []Candidate{mk("tmdb", 1, "Mr. Robot", int64p(2015))}, "Mr Robot", nil, 1},
		{"nil derived year two names", []Candidate{mk("tmdb", 1, "Mr. Robot", int64p(2015)), mk("tmdb", 2, "Mr. Robot", int64p(2019))}, "Mr Robot", nil, 0},
		{"candidate year nil derived set", []Candidate{mk("tmdb", 1, "Mr. Robot", nil)}, "Mr Robot", int64p(2015), 0},
		{"name mismatch", []Candidate{mk("tmdb", 1, "Mr. Robot", int64p(2015))}, "Other Show", int64p(2015), 0},
		{"empty", nil, "Mr. Robot", int64p(2015), 0},
		{"one survivor among others", []Candidate{mk("tmdb", 1, "Mr. Robot", int64p(2015)), mk("tmdb", 2, "Mr. Robot", int64p(2019)), mk("tmdb", 3, "Unrelated", int64p(2015))}, "Mr. Robot", int64p(2015), 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := PickConfidentMatch(tc.candidates, tc.title, tc.year)
			if tc.wantID == 0 {
				if got != nil {
					t.Errorf("got %+v, want nil", got)
				}
				return
			}
			if got == nil {
				t.Fatalf("got nil, want candidate %d", tc.wantID)
			}
			if got.ExternalID != tc.wantID {
				t.Errorf("got id %d (%s), want %d", got.ExternalID, got.ExternalSource, tc.wantID)
			}
		})
	}
}

func TestStripHTMLAndParseYear(t *testing.T) {
	t.Parallel()
	s := "<p>Hello <b>World</b></p><br>again &amp; more"
	got := StripHTML(&s)
	if got == nil || *got != "Hello World again & more" {
		t.Errorf("StripHTML = %v", got)
	}
	if StripHTML(nil) != nil {
		t.Error("StripHTML(nil) != nil")
	}
	empty := ""
	if StripHTML(&empty) != nil {
		t.Error("StripHTML(empty) != nil")
	}
	yearTests := []struct {
		in   any
		want *int64
	}{
		{nil, nil},
		{2015, int64PtrForTest(2015)},
		{"2015-06-24", int64PtrForTest(2015)},
		{"nope", nil},
	}
	for _, tt := range yearTests {
		got := ParseYear(tt.in)
		if (got == nil) != (tt.want == nil) || (got != nil && *got != *tt.want) {
			t.Errorf("ParseYear(%v) = %v, want %v", tt.in, got, tt.want)
		}
	}
}

func int64PtrForTest(n int64) *int64 { return &n }

func TestNormalizeKind(t *testing.T) {
	t.Parallel()
	cases := map[string]string{"tv": "tv", "Series": "tv", "movie": "movie", "FILM": "movie", "TitleKind.tv": "tv"}
	for in, want := range cases {
		got, err := NormalizeKind(in)
		if err != nil || got != want {
			t.Errorf("NormalizeKind(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	if _, err := NormalizeKind("book"); err == nil {
		t.Error("NormalizeKind(book): want error")
	}
}

func tvmazeServer(t *testing.T, handler http.HandlerFunc) (*TVmazeClient, *httptest.Server) {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	return &TVmazeClient{BaseURL: srv.URL, RetryDelay: 0}, srv
}

func TestTVmazeSearchParsesCandidates(t *testing.T) {
	t.Parallel()
	client, _ := tvmazeServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/search/shows" {
			t.Errorf("path = %s", r.URL.Path)
		}
		_, _ = w.Write([]byte(`[{"show":{"id":1871,"name":"Mr. Robot","premiered":"2015-06-24","summary":"<p>Elliot &amp; co</p>","genres":["Drama","Drama"," Sci-Fi "],"rating":{"average":8.5},"image":{"medium":"http://img/m.jpg","original":"http://img/o.jpg"},"externals":{"imdb":"tt4158110"}}}]`))
	})
	got, err := client.Search(context.Background(), "mr robot")
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("candidates = %d, want 1", len(got))
	}
	c := got[0]
	if c.ExternalSource != "tvmaze" || c.ExternalID != 1871 || c.Name != "Mr. Robot" {
		t.Errorf("candidate identity = %+v", c)
	}
	if c.Year == nil || *c.Year != 2015 {
		t.Errorf("year = %v", c.Year)
	}
	if c.Overview == nil || *c.Overview != "Elliot & co" {
		t.Errorf("overview = %v", c.Overview)
	}
	if len(c.Genres) != 2 || c.Genres[0] != "Drama" || c.Genres[1] != "Sci-Fi" {
		t.Errorf("genres = %v, want deduped [Drama Sci-Fi]", c.Genres)
	}
	if c.Rating == nil || *c.Rating != 8.5 {
		t.Errorf("rating = %v", c.Rating)
	}
	if c.PosterURL == nil || *c.PosterURL != "http://img/m.jpg" {
		t.Errorf("poster = %v", c.PosterURL)
	}
	if c.IMDbID == nil || *c.IMDbID != "tt4158110" {
		t.Errorf("imdb = %v", c.IMDbID)
	}
}

func TestTVmaze429RetriesOnce(t *testing.T) {
	t.Parallel()
	var hits atomic.Int32
	client, _ := tvmazeServer(t, func(w http.ResponseWriter, r *http.Request) {
		if hits.Add(1) == 1 {
			w.Header().Set("Retry-After", "0")
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		_, _ = w.Write([]byte(`[]`))
	})
	got, err := client.Search(context.Background(), "x")
	if err != nil {
		t.Fatalf("Search after one 429: %v", err)
	}
	if len(got) != 0 || hits.Load() != 2 {
		t.Errorf("got %d candidates in %d hits, want 0 in 2", len(got), hits.Load())
	}

	hits.Store(0)
	always429, _ := tvmazeServer(t, func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("Retry-After", "0")
		w.WriteHeader(http.StatusTooManyRequests)
	})
	_, err = always429.Search(context.Background(), "x")
	var unavail *MetadataUnavailable
	if !errors.As(err, &unavail) {
		t.Fatalf("second 429 error = %v, want MetadataUnavailable", err)
	}
	if hits.Load() != 2 {
		t.Errorf("hits = %d, want exactly 2 attempts", hits.Load())
	}
}

func TestTVmazeShow404AndEpisodes(t *testing.T) {
	t.Parallel()
	client, _ := tvmazeServer(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/shows/999/episodes":
			_, _ = w.Write([]byte(`[{"id":11,"season":1,"number":1,"name":"Pilot","airdate":"2015-06-24","runtime":null,"averageRuntime":52,"image":{"medium":"http://img/ep.jpg"}}]`))
		case "/shows/404":
			w.WriteHeader(http.StatusNotFound)
		default:
			w.WriteHeader(http.StatusInternalServerError)
		}
	})
	show, err := client.Show(context.Background(), 404)
	if err != nil || show != nil {
		t.Errorf("Show(404) = %v, %v; want nil, nil", show, err)
	}
	eps, err := client.Episodes(context.Background(), 999)
	if err != nil || len(eps) != 1 {
		t.Fatalf("Episodes = %v, %v", eps, err)
	}
	if eps[0].RuntimeSeconds == nil || *eps[0].RuntimeSeconds != 52*60 {
		t.Errorf("runtime = %v, want averageRuntime fallback 3120", eps[0].RuntimeSeconds)
	}
	if eps[0].ExternalID == nil || *eps[0].ExternalID != 11 {
		t.Errorf("external id = %v", eps[0].ExternalID)
	}
}

func TestTMDBNoKeyNoNetwork(t *testing.T) {
	t.Parallel()
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
	}))
	defer srv.Close()
	client := &TMDBClient{BaseURL: srv.URL}
	got := client.Search(context.Background(), "anything", "tv")
	if len(got) != 0 || hits.Load() != 0 {
		t.Errorf("no-key search = %d results, %d hits; want 0/0", len(got), hits.Load())
	}
}

func TestTMDBSearchWithGenreMap(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer test-key" {
			t.Errorf("Authorization = %q", r.Header.Get("Authorization"))
		}
		switch r.URL.Path {
		case "/3/search/tv":
			_, _ = w.Write([]byte(`{"results":[{"id":42,"name":"Example Show","first_air_date":"2020-01-01","overview":" ov ","vote_average":7.5,"poster_path":"/p.jpg","backdrop_path":"/b.jpg","genre_ids":[18,999]}]}`))
		case "/3/genre/tv/list":
			_, _ = w.Write([]byte(`{"genres":[{"id":18,"name":"Drama"}]}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	client := &TMDBClient{BaseURL: srv.URL + "/3", APIKey: "test-key"}
	// base URL already includes /3 in this test (server root + /3 path).
	got := client.Search(context.Background(), "example", "tv")
	if len(got) != 1 {
		t.Fatalf("candidates = %d, want 1", len(got))
	}
	c := got[0]
	if c.ExternalSource != "tmdb" || c.ExternalID != 42 {
		t.Errorf("candidate = %+v", c)
	}
	if len(c.Genres) != 1 || c.Genres[0] != "Drama" {
		t.Errorf("genres = %v, want [Drama] (unknown id dropped)", c.Genres)
	}
	if c.PosterURL == nil || *c.PosterURL != "https://image.tmdb.org/t/p/w500/p.jpg" {
		t.Errorf("poster = %v", c.PosterURL)
	}
	if c.Rating == nil || *c.Rating != 7.5 {
		t.Errorf("rating = %v", c.Rating)
	}
	if c.Overview == nil || *c.Overview != "ov" {
		t.Errorf("overview = %v", c.Overview)
	}
}

func TestFindCandidatesMergesAndRanksYear(t *testing.T) {
	t.Parallel()
	tv, _ := tvmazeServer(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`[{"show":{"id":1,"name":"Example","premiered":"2019-01-01"}},{"show":{"id":2,"name":"Example","premiered":"2021-01-01"}}]`))
	})
	// TMDB entry duplicates TVmaze #2 by normalized name+year: dropped.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"results":[{"id":99,"name":"Example","first_air_date":"2021-06-01"}]}`))
	}))
	defer srv.Close()
	tm := &TMDBClient{BaseURL: srv.URL + "/3", APIKey: "k"}
	year := int64(2021)
	got, err := FindCandidates(context.Background(), "Example", &year, "tv", tv, tm)
	if err != nil {
		t.Fatalf("FindCandidates: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("merged = %d, want 2 after dedupe: %+v", len(got), got)
	}
	if got[0].ExternalID != 2 {
		t.Errorf("exact-year first: got[0] id = %d, want 2", got[0].ExternalID)
	}
}

func TestFindCandidatesMovieSkipsTVmaze(t *testing.T) {
	t.Parallel()
	var tvHits atomic.Int32
	tv, _ := tvmazeServer(t, func(w http.ResponseWriter, r *http.Request) {
		tvHits.Add(1)
		_, _ = w.Write([]byte(`[]`))
	})
	got, err := FindCandidates(context.Background(), "Film", nil, "movie", tv, nil)
	if err != nil {
		t.Fatalf("FindCandidates movie: %v", err)
	}
	if len(got) != 0 || tvHits.Load() != 0 {
		t.Errorf("movie flow: %d candidates, %d tvmaze hits; want 0/0", len(got), tvHits.Load())
	}
}

func TestFindCandidatesSearchesProvidersConcurrently(t *testing.T) {
	t.Parallel()
	const delay = 250 * time.Millisecond
	tv, _ := tvmazeServer(t, func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(delay)
		_, _ = w.Write([]byte(`[{"show":{"id":1,"name":"Concurrent Show","premiered":"2020-01-01"}}]`))
	})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(delay)
		_, _ = w.Write([]byte(`{"results":[{"id":2,"name":"Concurrent Show TMDB","first_air_date":"2020-01-01"}]}`))
	}))
	defer srv.Close()
	tm := &TMDBClient{BaseURL: srv.URL + "/3", APIKey: "k"}

	start := time.Now()
	got, err := FindCandidates(context.Background(), "Concurrent", nil, "tv", tv, tm)
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("FindCandidates: %v", err)
	}
	if elapsed >= 400*time.Millisecond {
		t.Errorf("FindCandidates took %v; sequential would need >= %v, want concurrent (< 400ms)", elapsed, 2*delay)
	}
	if len(got) != 2 {
		t.Fatalf("merged = %d, want 2 (TVmaze + TMDB): %+v", len(got), got)
	}
	if got[0].ExternalSource != "tvmaze" || got[1].ExternalSource != "tmdb" {
		t.Errorf("merge order = [%s %s], want [tvmaze tmdb]", got[0].ExternalSource, got[1].ExternalSource)
	}
}

func TestFindCandidatesConcurrentSemantics(t *testing.T) {
	t.Parallel()
	t.Run("tvmaze error falls back to tmdb results", func(t *testing.T) {
		t.Parallel()
		tv, _ := tvmazeServer(t, func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusInternalServerError)
		})
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte(`{"results":[{"id":7,"name":"Fallback Show","first_air_date":"2018-01-01"}]}`))
		}))
		defer srv.Close()
		tm := &TMDBClient{BaseURL: srv.URL + "/3", APIKey: "k"}
		got, err := FindCandidates(context.Background(), "Fallback", nil, "tv", tv, tm)
		if err != nil {
			t.Fatalf("FindCandidates: %v (TVmaze error must not surface when TMDB found results)", err)
		}
		if len(got) != 1 || got[0].ExternalSource != "tmdb" || got[0].ExternalID != 7 {
			t.Fatalf("merged = %+v, want the single TMDB candidate", got)
		}
	})
	t.Run("tvmaze error surfaces when nothing found", func(t *testing.T) {
		t.Parallel()
		tv, _ := tvmazeServer(t, func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusInternalServerError)
		})
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte(`{"results":[]}`))
		}))
		defer srv.Close()
		tm := &TMDBClient{BaseURL: srv.URL + "/3", APIKey: "k"}
		got, err := FindCandidates(context.Background(), "Missing", nil, "tv", tv, tm)
		var unavail *MetadataUnavailable
		if !errors.As(err, &unavail) {
			t.Fatalf("err = %v, want MetadataUnavailable", err)
		}
		if len(got) != 0 {
			t.Errorf("candidates = %+v, want none", got)
		}
	})
	t.Run("movie kind does not search tvmaze", func(t *testing.T) {
		t.Parallel()
		var tvHits atomic.Int32
		tv, _ := tvmazeServer(t, func(w http.ResponseWriter, r *http.Request) {
			tvHits.Add(1)
			_, _ = w.Write([]byte(`[]`))
		})
		got, err := FindCandidates(context.Background(), "Film", nil, "movie", tv, nil)
		if err != nil {
			t.Fatalf("FindCandidates movie: %v", err)
		}
		if len(got) != 0 || tvHits.Load() != 0 {
			t.Errorf("movie flow: %d candidates, %d tvmaze hits; want 0/0", len(got), tvHits.Load())
		}
	})
}
