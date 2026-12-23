package api

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/zaheen4/circleflix/internal/db/sqlc"
)

// TestImportCommitNewTVBatchCreatesAndReusesTitle pins Slice 3: a
// batch of new_tv items with the same name+year creates exactly one
// series title, lands files in the TV layout per season, and records
// complete jobs — no pre-existing library title required.
func TestImportCommitNewTVBatchCreatesAndReusesTitle(t *testing.T) {
	// Not parallel: overrides the package-level importsHome.
	origHome := importsHome
	home := t.TempDir()
	importsHome = func() string { return home }
	defer func() { importsHome = origHome }()

	env := newParityEnv(t)
	scanDir := filepath.Join(home, "Downloads", "Videos", "Season Pack")
	if err := os.MkdirAll(scanDir, 0o755); err != nil {
		t.Fatal(err)
	}
	f1 := filepath.Join(scanDir, "E01.mkv")
	f2 := filepath.Join(scanDir, "E02.mkv")
	for _, f := range []string{f1, f2} {
		if err := os.WriteFile(f, []byte("video-bits"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	body := fmt.Sprintf(`{"items":[
		{"src_path":%q,"new_tv":{"name":"Example Show","year":2024},"season_number":1,"episode_number":1},
		{"src_path":%q,"new_tv":{"name":"Example Show","year":2024},"season_number":1,"episode_number":2}
	]}`, f1, f2)
	rec := requestJSON(env.handler, http.MethodPost, "/api/import/commit", body)
	if rec.Code != http.StatusOK {
		t.Fatalf("commit = %d (%s)", rec.Code, rec.Body.String())
	}
	out := decodeBody[ImportCommitOut](t, rec)
	if len(out.Results) != 2 || !out.Results[0].OK || !out.Results[1].OK {
		t.Fatalf("results = %+v, want two ok", out.Results)
	}

	allTitles, err := env.queries.ListTitlesForSearch(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var got []sqlc.Title
	for _, t := range allTitles {
		if t.Name == "Example Show" {
			got = append(got, t)
		}
	}
	if len(got) != 1 {
		t.Fatalf("titles named Example Show = %d, want exactly 1 (batch reuse)", len(got))
	}
	title := got[0]
	if title.Kind != "tv" {
		t.Errorf("kind = %q, want tv", title.Kind)
	}
	eps, err := env.queries.ListEpisodesByTitle(context.Background(), title.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(eps) != 2 {
		t.Fatalf("episodes = %d, want 2", len(eps))
	}
	for _, ep := range eps {
		if ep.Status != "downloaded" {
			t.Errorf("episode %d status = %q, want downloaded", ep.ID, ep.Status)
		}
	}
	wantDest1 := filepath.Join(env.cfg.LibraryPath, "TV", "Example Show (2024)", "Season 01", "E01.mkv")
	if _, err := os.Stat(wantDest1); err != nil {
		t.Errorf("dest E01 missing at %s: %v", wantDest1, err)
	}
	if _, err := os.Stat(f1); !os.IsNotExist(err) {
		t.Errorf("source E01 should have moved, stat err = %v", err)
	}
	jobs, err := env.queries.ListJobsForEpisode(context.Background(), sql.NullInt64{Int64: eps[0].ID, Valid: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(jobs) != 1 || jobs[0].Status != "complete" {
		t.Errorf("jobs for first episode = %d, want 1 complete import job", len(jobs))
	}
}
