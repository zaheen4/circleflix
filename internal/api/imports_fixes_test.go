package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/zaheen4/circleflix/internal/db/sqlc"
	"github.com/zaheen4/circleflix/internal/filemove"
)

func writeImportFixture(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestUndoImportKeepsPreExistingTitleAndDeletesCreatedEpisode(t *testing.T) {
	env := newParityEnv(t)
	ctx := context.Background()
	title, ep1 := env.seedTV(t, "Fixture Pier")
	// Progress on a pre-existing episode must not block undoing a
	// later import into the same title.
	if err := env.queries.UpdateEpisodeProgress(ctx, sqlc.UpdateEpisodeProgressParams{
		ID: ep1.ID, ProgressSeconds: 60,
	}); err != nil {
		t.Fatal(err)
	}

	src := filepath.Join(t.TempDir(), "E02.mkv")
	writeImportFixture(t, src, "episode-bits")
	body := fmt.Sprintf(`{"items":[{"src_path":%q,"title_id":%d,"episode_number":2}]}`, src, title.ID)
	rec := requestJSON(env.handler, http.MethodPost, "/api/import/commit", body)
	if rec.Code != http.StatusOK {
		t.Fatalf("commit = %d (%s)", rec.Code, rec.Body.String())
	}
	out := decodeBody[ImportCommitOut](t, rec)
	if len(out.Results) != 1 || !out.Results[0].OK || out.JournalID == nil {
		t.Fatalf("commit out = %+v, want 1 ok result and a journal", out)
	}

	rec = requestJSON(env.handler, http.MethodPost, "/api/imports/undo", fmt.Sprintf(`{"id":%d}`, *out.JournalID))
	if rec.Code != http.StatusOK {
		t.Fatalf("undo = %d (%s)", rec.Code, rec.Body.String())
	}
	undo := decodeBody[UndoOut](t, rec)
	if len(undo.Errors) != 0 || undo.MovedBack != 1 || undo.TitlesRemoved != 0 {
		t.Fatalf("undo out = %+v, want 1 moved back, 0 titles removed", undo)
	}
	if _, err := os.Stat(src); err != nil {
		t.Errorf("source not restored: %v", err)
	}
	if got, err := env.queries.GetTitle(ctx, title.ID); err != nil || got.ID != title.ID {
		t.Errorf("pre-existing title was removed: %+v, %v", got, err)
	}
	if got, err := env.queries.GetEpisode(ctx, ep1.ID); err != nil || got.ID != ep1.ID {
		t.Errorf("pre-existing episode was removed: %+v, %v", got, err)
	}
	eps, err := env.queries.ListEpisodesByTitle(ctx, title.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(eps) != 1 || eps[0].ID != ep1.ID {
		t.Errorf("episodes after undo = %+v, want only the pre-existing episode", eps)
	}
	jobs, err := env.queries.ListJobsForEpisode(ctx, sql.NullInt64{Int64: ep1.ID, Valid: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(jobs) != 0 {
		t.Errorf("created episode's jobs survived undo: %+v", jobs)
	}
}

func TestUndoImportPartialRetryResumes(t *testing.T) {
	env := newParityEnv(t)
	ctx := context.Background()
	srcDirA := filepath.Join(t.TempDir(), "a")
	srcDirB := filepath.Join(t.TempDir(), "b")
	srcA := filepath.Join(srcDirA, "A.mkv")
	srcB := filepath.Join(srcDirB, "B.mkv")
	writeImportFixture(t, srcA, "a-bits")
	writeImportFixture(t, srcB, "b-bits")

	body := fmt.Sprintf(`{"items":[
		{"src_path":%q,"new_tv":{"name":"Fixture Cove","year":2024},"season_number":1,"episode_number":1},
		{"src_path":%q,"new_tv":{"name":"Fixture Cove","year":2024},"season_number":1,"episode_number":2}
	]}`, srcA, srcB)
	rec := requestJSON(env.handler, http.MethodPost, "/api/import/commit", body)
	if rec.Code != http.StatusOK {
		t.Fatalf("commit = %d (%s)", rec.Code, rec.Body.String())
	}
	out := decodeBody[ImportCommitOut](t, rec)
	if len(out.Results) != 2 || !out.Results[0].OK || !out.Results[1].OK || out.JournalID == nil {
		t.Fatalf("commit out = %+v, want 2 ok results", out)
	}
	journalID := *out.JournalID

	// Block restoration of srcA (first pair, attempted last) by
	// replacing its parent directory with a regular file.
	if err := os.Remove(srcDirA); err != nil {
		t.Fatal(err)
	}
	writeImportFixture(t, srcDirA, "blocker")

	rec = requestJSON(env.handler, http.MethodPost, "/api/imports/undo", fmt.Sprintf(`{"id":%d}`, journalID))
	first := decodeBody[UndoOut](t, rec)
	if len(first.Errors) == 0 || first.MovedBack != 1 {
		t.Fatalf("partial undo = %+v, want 1 moved back then failure", first)
	}
	if _, err := os.Stat(srcB); err != nil {
		t.Errorf("second pair was not restored: %v", err)
	}
	journal, err := env.queries.GetMoveJournal(ctx, journalID)
	if err != nil {
		t.Fatal(err)
	}
	if journal.UndoneAt.Valid {
		t.Fatal("partially failed undo marked journal undone")
	}
	var remaining []filemove.Pair
	if err := json.Unmarshal([]byte(journal.Moves), &remaining); err != nil {
		t.Fatal(err)
	}
	if len(remaining) != 1 || resolvePath(remaining[0].From) != resolvePath(srcA) {
		t.Fatalf("journal moves after partial undo = %+v, want only srcA pair", remaining)
	}

	if err := os.Remove(srcDirA); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(srcDirA, 0o755); err != nil {
		t.Fatal(err)
	}
	rec = requestJSON(env.handler, http.MethodPost, "/api/imports/undo", fmt.Sprintf(`{"id":%d}`, journalID))
	second := decodeBody[UndoOut](t, rec)
	if len(second.Errors) != 0 || second.MovedBack != 1 || second.TitlesRemoved != 1 {
		t.Fatalf("retry undo = %+v, want 1 moved back and 1 title removed", second)
	}
	if _, err := os.Stat(srcA); err != nil {
		t.Errorf("source A not restored on retry: %v", err)
	}
	titles, err := env.queries.ListTitlesForSearch(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, ti := range titles {
		if ti.Name == "Fixture Cove" {
			t.Error("created title survived undo retry")
		}
	}
	journal, err = env.queries.GetMoveJournal(ctx, journalID)
	if err != nil {
		t.Fatal(err)
	}
	if !journal.UndoneAt.Valid {
		t.Error("journal not marked undone after retry")
	}
}

func TestImportCommitDedupeAndValidation(t *testing.T) {
	origHome := importsHome
	home := t.TempDir()
	importsHome = func() string { return home }
	defer func() { importsHome = origHome }()

	env := newParityEnv(t)
	ctx := context.Background()
	srcDir := t.TempDir()

	// NewTV with the same name+year+season+number reuses the existing
	// episode instead of inserting a second row.
	tv1 := filepath.Join(srcDir, "alpha.mkv")
	tv2 := filepath.Join(srcDir, "beta.mkv")
	writeImportFixture(t, tv1, "tv-a")
	writeImportFixture(t, tv2, "tv-b")
	body := fmt.Sprintf(`{"items":[
		{"src_path":%q,"new_tv":{"name":"Fixture Ridge","year":2024},"season_number":2,"episode_number":3},
		{"src_path":%q,"new_tv":{"name":"Fixture Ridge","year":2024},"season_number":2,"episode_number":3}
	]}`, tv1, tv2)
	rec := requestJSON(env.handler, http.MethodPost, "/api/import/commit", body)
	if rec.Code != http.StatusOK {
		t.Fatalf("tv commit = %d (%s)", rec.Code, rec.Body.String())
	}
	out := decodeBody[ImportCommitOut](t, rec)
	if len(out.Results) != 2 || !out.Results[0].OK || out.Results[1].OK {
		t.Fatalf("tv results = %+v, want first ok and second deduped", out.Results)
	}
	if _, err := os.Stat(tv2); err != nil {
		t.Errorf("deduped source was moved: %v", err)
	}
	titles, err := env.queries.ListTitlesForSearch(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var tvTitle *sqlc.Title
	for i := range titles {
		if titles[i].Kind == "tv" && titles[i].Name == "Fixture Ridge" {
			tvTitle = &titles[i]
		}
	}
	if tvTitle == nil {
		t.Fatal("Fixture Ridge title missing")
	}
	eps, err := env.queries.ListEpisodesByTitle(ctx, tvTitle.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(eps) != 1 {
		t.Fatalf("tv episodes = %d, want 1 (duplicate season/number deduped)", len(eps))
	}

	// NewMovie reuses a pre-existing movie title with the same
	// name+year instead of creating a duplicate title.
	existing, err := env.queries.InsertTitle(ctx, sqlc.InsertTitleParams{
		Kind: "movie", Name: "Fixture Lantern", Year: sql.NullInt64{Int64: 2021, Valid: true}, Genres: "[]",
	})
	if err != nil {
		t.Fatal(err)
	}
	movie1 := filepath.Join(srcDir, "movie.mkv")
	writeImportFixture(t, movie1, "movie-bits")
	body = fmt.Sprintf(`{"items":[{"src_path":%q,"new_movie":{"name":"Fixture Lantern","year":2021}}]}`, movie1)
	rec = requestJSON(env.handler, http.MethodPost, "/api/import/commit", body)
	if rec.Code != http.StatusOK {
		t.Fatalf("movie commit = %d (%s)", rec.Code, rec.Body.String())
	}
	movieOut := decodeBody[ImportCommitOut](t, rec)
	if len(movieOut.Results) != 1 || !movieOut.Results[0].OK {
		t.Fatalf("movie results = %+v, want ok", movieOut.Results)
	}
	titles, err = env.queries.ListTitlesForSearch(ctx)
	if err != nil {
		t.Fatal(err)
	}
	count := 0
	for _, ti := range titles {
		if ti.Kind == "movie" && ti.Name == "Fixture Lantern" {
			count++
		}
	}
	if count != 1 {
		t.Errorf("movie titles = %d, want 1 reused", count)
	}
	eps, err = env.queries.ListEpisodesByTitle(ctx, existing.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(eps) != 1 {
		t.Errorf("movie episodes = %d, want 1", len(eps))
	}

	// Validation happens before any file move.
	cases := []struct {
		name string
		item string
	}{
		{"blank movie", `"new_movie":{"name":"  "}`},
		{"blank series", `"new_tv":{"name":" "}`},
		{"negative season", `"new_tv":{"name":"Fixture Invalid"},"season_number":-1,"episode_number":1`},
		{"zero episode", `"new_tv":{"name":"Fixture Invalid"},"season_number":1,"episode_number":0`},
	}
	for _, tc := range cases {
		src := filepath.Join(srcDir, tc.name+".mkv")
		writeImportFixture(t, src, "bits")
		body := fmt.Sprintf(`{"items":[{"src_path":%q,%s}]}`, src, tc.item)
		rec := requestJSON(env.handler, http.MethodPost, "/api/import/commit", body)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s commit = %d (%s)", tc.name, rec.Code, rec.Body.String())
		}
		vOut := decodeBody[ImportCommitOut](t, rec)
		if len(vOut.Results) != 1 || vOut.Results[0].OK || vOut.Results[0].Error == nil {
			t.Errorf("%s = %+v, want validation error", tc.name, vOut.Results)
		}
		if _, err := os.Stat(src); err != nil {
			t.Errorf("%s moved source despite validation error: %v", tc.name, err)
		}
	}
}

func TestImportScanSeasonFolderAtScanRootClampsRollup(t *testing.T) {
	origHome := importsHome
	home := t.TempDir()
	importsHome = func() string { return home }
	defer func() { importsHome = origHome }()

	env := newParityEnv(t)
	root := filepath.Join(home, "Downloads", "Videos", "Fixture Cove")
	seasonDir := filepath.Join(root, "Season 1")
	writeImportFixture(t, filepath.Join(seasonDir, "E01.mkv"), "bits")

	rec := requestJSON(env.handler, http.MethodPost, "/api/import/scan", fmt.Sprintf(`{"path":%q}`, root))
	if rec.Code != http.StatusOK {
		t.Fatalf("scan = %d (%s)", rec.Code, rec.Body.String())
	}
	scan := decodeBody[ImportScanOut](t, rec)
	if len(scan.Groups) != 1 {
		t.Fatalf("groups = %+v, want 1", scan.Groups)
	}
	g := scan.Groups[0]
	if g.Kind != "series" || resolvePath(g.FolderPath) != resolvePath(filepath.Clean(root)) || g.FolderName != "Fixture Cove" {
		t.Fatalf("group = %+v, want rollup clamped to %s", g, root)
	}
}
