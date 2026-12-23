package api

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/zaheen4/circleflix/internal/config"
	"github.com/zaheen4/circleflix/internal/db"
	"github.com/zaheen4/circleflix/internal/db/sqlc"
	"github.com/zaheen4/circleflix/internal/scraper"
)

func TestParseEpisodeCode(t *testing.T) {
	t.Parallel()
	cases := []struct {
		in         string
		season, ep int64
	}{
		{"S01E02", 1, 2},
		{"s1e2", 1, 2},
		{"1x02", 1, 2},
		{"  S12E105 ", 12, 105},
		{"Example", -1, -1},
		{"S01E02 Pilot", -1, -1},
		{"", -1, -1},
	}
	for _, tc := range cases {
		s, e := parseEpisodeCode(tc.in)
		if s != tc.season || e != tc.ep {
			t.Errorf("parseEpisodeCode(%q) = (%d,%d), want (%d,%d)", tc.in, s, e, tc.season, tc.ep)
		}
	}
}

func TestUnifiedSearchEpisodes(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	cfg := &config.Config{
		ConfigDir:   filepath.Join(root, "config"),
		StateDir:    filepath.Join(root, "state"),
		LibraryPath: filepath.Join(root, "library"),
		Port:        18765,
		PlayerMode:  "auto",
	}
	if err := os.MkdirAll(cfg.LibraryPath, 0o755); err != nil {
		t.Fatal(err)
	}
	dbPath := filepath.Join(root, "state", "test.db")
	if err := os.MkdirAll(filepath.Dir(dbPath), 0o755); err != nil {
		t.Fatal(err)
	}
	sqldb, err := db.Open(context.Background(), dbPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sqldb.Close() })

	if _, err := sqldb.ExecContext(context.Background(),
		`INSERT INTO titles (id, kind, name, year, poster_relpath) VALUES (42, 'tv', 'Example Series', 2024, 'data/posters/example-series.jpg')`); err != nil {
		t.Fatal(err)
	}
	for _, ep := range []struct {
		num      int64
		name     string
		filename string
		status   string
	}{
		{1, "Pilot", "Example.Series.S01E01.1080p.WEB-DL.mp4", "downloaded"},
		{2, "Second Episode", "Example.Series.S01E02.1080p.WEB-DL.mp4", "downloaded"},
	} {
		if _, err := sqldb.ExecContext(context.Background(),
			`INSERT INTO episodes (title_id, season_number, number, name, filename, size_bytes, quality, status, runtime_seconds, progress_seconds)
			 VALUES (42, 1, ?, ?, ?, 1000000, '1080p', ?, 2700, 0)`,
			ep.num, ep.name, ep.filename, ep.status); err != nil {
			t.Fatal(err)
		}
	}

	scraperClient := &scraper.Client{
		HTTP: &http.Client{
			Transport: roundTripperFunc(func(r *http.Request) (*http.Response, error) {
				return &http.Response{
					StatusCode: 200,
					Header:     http.Header{"Content-Type": {"application/json"}},
					Body:       io.NopCloser(strings.NewReader(`{"posts":[]}`)),
				}, nil
			}),
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
		RetryDelay: time.Millisecond,
	}
	srv := NewServer(Deps{
		Port: 18765, Config: cfg, Queries: sqlc.New(sqldb), Scraper: scraperClient,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})

	search := func(q string) UnifiedSearchOut {
		rec := doPlayback(srv.Handler(fstest.MapFS{"index.html": {Data: []byte("x")}}), http.MethodGet, "/api/search?q="+q, "", loopbackAddr)
		if rec.Code != http.StatusOK {
			t.Fatalf("search %q = %d (%s)", q, rec.Code, rec.Body.String())
		}
		return decodeBody[UnifiedSearchOut](t, rec)
	}

	// Bare episode code finds the exact episode.
	byCode := search("S01E02")
	if len(byCode.Episodes) != 1 || byCode.Episodes[0].Number == nil || *byCode.Episodes[0].Number != 2 {
		t.Fatalf("code search episodes = %+v, want the S01E02 hit", byCode.Episodes)
	}
	hit := byCode.Episodes[0]
	if hit.TitleName != "Example Series" || hit.TitleID != 42 || hit.PosterRelpath == nil || *hit.PosterRelpath != "data/posters/example-series.jpg" {
		t.Errorf("episode hit = %+v, want title fields joined", hit)
	}

	// Episode name substring finds it too.
	byName := search("Pilot")
	if len(byName.Episodes) != 1 || byName.Episodes[0].Name == nil || *byName.Episodes[0].Name != "Pilot" {
		t.Fatalf("name search episodes = %+v, want the Pilot hit", byName.Episodes)
	}

	// No match still encodes an empty (non-null) episodes array.
	none := search("zzzznothing")
	if none.Episodes == nil {
		t.Error("episodes is nil, want empty slice")
	}
	if len(none.Episodes) != 0 {
		t.Errorf("episodes = %+v, want none", none.Episodes)
	}
}
