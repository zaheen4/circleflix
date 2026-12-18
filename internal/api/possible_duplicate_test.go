package api

import (
	"context"
	"database/sql"
	"testing"

	"github.com/zaheen4/circleflix/internal/db/sqlc"
	"github.com/zaheen4/circleflix/internal/playback"
	"github.com/zaheen4/circleflix/internal/scraper"
	"github.com/zaheen4/circleflix/internal/streaming"
)

func seedDuplicateTitle(t *testing.T, env *playbackTestEnv, name string, year *int64, kind string) int64 {
	t.Helper()
	var y sql.NullInt64
	if year != nil {
		y = sql.NullInt64{Int64: *year, Valid: true}
	}
	title, err := env.queries.InsertTitle(context.Background(), sqlc.InsertTitleParams{Kind: kind, Name: name, Year: y, Genres: `[]`})
	if err != nil {
		t.Fatal(err)
	}
	return title.ID
}

func TestFindPossibleDuplicateFTP16Shape(t *testing.T) {
	t.Parallel()
	env := newPlaybackEnv(t, playback.Options{}, streaming.Options{MaxBytes: 1 << 30})
	ctx := context.Background()
	y2015 := int64(2015)
	titleID := seedDuplicateTitle(t, env, "Mr. Robot", &y2015, "tv")
	if _, err := env.queries.InsertSource(ctx, sqlc.InsertSourceParams{
		TitleID: titleID,
		BaseUrl: "http://ftp6.circleftp.net/FILE/English%20%26%20Foreign%20TV%20Series/Mr.%20Robot%20(TV%20Series%202015-2019)/",
		Host:    sql.NullString{String: "ftp6.circleftp.net", Valid: true},
	}); err != nil {
		t.Fatal(err)
	}
	for _, n := range []int64{1, 2} {
		_ = env.seedCopyEpisode(t, titleID, 1, n, 0, "available")
	}

	folders := []scraper.SourceFolder{{
		BaseURL:   "http://ftp16.circleftp.net/FILE/Dubbed%20TV%20Series%20%26%20Shows/Mr.%20Robot%20(TV%20Series%202015-2019)%20%5BDual%20Audio%5D%20%5BHin%2BEng%5D/Season%201%201080p/",
		Host:      "ftp16.circleftp.net",
		KindGuess: "tv",
	}}
	preview := ResolveOut{
		KindGuess: "tv",
		Folders: []PreviewFolderOut{{
			BaseURL: folders[0].BaseURL,
			Episodes: []PreviewEpisodeOut{{
				Filename: "Mr.Robot.S01E01.eps1.0_hellofriend.mov.1080p.AMZN.WEB-DL.DD+5.1.H.264-Telly.mkv",
			}},
		}},
	}
	dup, err := env.server.findPossibleDuplicate(ctx, folders, preview)
	if err != nil {
		t.Fatal(err)
	}
	if dup == nil {
		t.Fatal("expected possible duplicate for ftp16 Mr. Robot folder, got nil")
	}
	if dup.TitleID != titleID {
		t.Errorf("TitleID = %d, want %d", dup.TitleID, titleID)
	}
	if dup.Year == nil || *dup.Year != 2015 {
		t.Errorf("Year = %v, want 2015", dup.Year)
	}
	if len(dup.Hosts) != 1 || dup.Hosts[0] != "ftp6.circleftp.net" {
		t.Errorf("Hosts = %v, want [ftp6.circleftp.net]", dup.Hosts)
	}
	if dup.EpisodeCount != 2 {
		t.Errorf("EpisodeCount = %d, want 2", dup.EpisodeCount)
	}
}

func TestFindDuplicateTitle(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		year    *int64
		kind    string
		wantHit bool
	}{
		{name: "nil year wildcard", year: nil, kind: "tv", wantHit: true},
		{name: "exact year", year: ptrInt64(2015), kind: "tv", wantHit: true},
		{name: "year minus one tolerance", year: ptrInt64(2014), kind: "tv", wantHit: true},
		{name: "year plus one tolerance", year: ptrInt64(2016), kind: "tv", wantHit: true},
		{name: "year mismatch", year: ptrInt64(2020), kind: "tv", wantHit: false},
		{name: "year two off mismatch", year: ptrInt64(2017), kind: "tv", wantHit: false},
		{name: "kind mismatch", year: ptrInt64(2015), kind: "movie", wantHit: false},
		{name: "unknown kind", year: ptrInt64(2015), kind: "", wantHit: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			env := newPlaybackEnv(t, playback.Options{}, streaming.Options{MaxBytes: 1 << 30})
			seedDuplicateTitle(t, env, "Mr. Robot", ptrInt64(2015), "tv")
			got, err := env.server.findDuplicateTitle(context.Background(), "mr robot", tc.year, tc.kind)
			if err != nil {
				t.Fatal(err)
			}
			if tc.wantHit && got == nil {
				t.Errorf("expected match, got nil")
			}
			if !tc.wantHit && got != nil {
				t.Errorf("expected no match, got title %d", got.ID)
			}
		})
	}
}

func TestFindDuplicateTitleLowestIDWins(t *testing.T) {
	t.Parallel()
	env := newPlaybackEnv(t, playback.Options{}, streaming.Options{MaxBytes: 1 << 30})
	first := seedDuplicateTitle(t, env, "Show", ptrInt64(2020), "tv")
	seedDuplicateTitle(t, env, "Show", ptrInt64(2020), "tv")
	got, err := env.server.findDuplicateTitle(context.Background(), "show", ptrInt64(2020), "tv")
	if err != nil {
		t.Fatal(err)
	}
	if got == nil || got.ID != first {
		t.Fatalf("got %v, want lowest id %d", got, first)
	}
}

func ptrInt64(v int64) *int64 { return &v }
