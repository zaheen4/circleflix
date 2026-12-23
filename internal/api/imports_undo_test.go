package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/zaheen4/circleflix/internal/db/sqlc"
	"github.com/zaheen4/circleflix/internal/filemove"
)

func TestUndoImportJournalMovesFilesBackAndRemovesTitle(t *testing.T) {
	env := newParityEnv(t)
	ctx := context.Background()

	destDir := filepath.Join(env.cfg.LibraryPath, "Movies", "Undo Fixture (2024)")
	srcDir := t.TempDir()
	destVideo := filepath.Join(destDir, "Undo.Fixture.2024.1080p.mkv")
	destSidecar := filepath.Join(destDir, "Undo.Fixture.2024.1080p.en.srt")
	srcVideo := filepath.Join(srcDir, "Undo.Fixture.2024.1080p.mkv")
	srcSidecar := filepath.Join(srcDir, "Undo.Fixture.2024.1080p.en.srt")
	for _, p := range []string{destVideo, destSidecar} {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("bits"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	title, err := env.queries.InsertTitle(ctx, sqlc.InsertTitleParams{Kind: "movie", Name: "Undo Fixture", Genres: "[]"})
	if err != nil {
		t.Fatal(err)
	}
	ep, err := env.queries.InsertEpisode(ctx, sqlc.InsertEpisodeParams{
		TitleID: title.ID, SeasonNumber: sql.NullInt64{Int64: 1, Valid: true},
		Number: sql.NullInt64{Int64: 1, Valid: true},
		Name:   sql.NullString{String: "Undo Fixture", Valid: true},
		Status: "downloaded",
	})
	if err != nil {
		t.Fatal(err)
	}
	_ = ep
	movesJSON, _ := json.Marshal([]filemove.Pair{
		{From: srcVideo, To: destVideo},
		{From: srcSidecar, To: destSidecar},
	})
	titlesJSON, _ := json.Marshal([]int64{title.ID})
	journalID, err := env.queries.InsertMoveJournal(ctx, sqlc.InsertMoveJournalParams{
		Kind: "import", Moves: string(movesJSON), TitleIds: string(titlesJSON),
		PrevLibraryPath: sql.NullString{},
	})
	if err != nil {
		t.Fatal(err)
	}

	rec := requestJSON(env.handler, http.MethodPost, "/api/imports/undo", `{"id":`+itoa(journalID)+`}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("undo = %d (%s)", rec.Code, rec.Body.String())
	}
	out := decodeBody[UndoOut](t, rec)
	if len(out.Errors) != 0 || out.MovedBack != 2 || out.TitlesRemoved != 1 {
		t.Fatalf("undo out = %+v, want 2 moved back, 1 title removed, no errors", out)
	}
	for _, p := range []string{srcVideo, srcSidecar} {
		if _, err := os.Stat(p); err != nil {
			t.Errorf("restored file missing at %s: %v", p, err)
		}
	}
	for _, p := range []string{destVideo, destSidecar} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Errorf("library file still present after undo: %s", p)
		}
	}
	if _, err := env.queries.GetTitle(ctx, title.ID); err == nil {
		t.Error("imported title still in DB after undo")
	}
	journal, err := env.queries.GetMoveJournal(ctx, journalID)
	if err != nil {
		t.Fatal(err)
	}
	if !journal.UndoneAt.Valid {
		t.Error("journal not marked undone")
	}
	// Second undo of the same journal is refused.
	rec2 := requestJSON(env.handler, http.MethodPost, "/api/imports/undo", `{"id":`+itoa(journalID)+`}`)
	out2 := decodeBody[UndoOut](t, rec2)
	if len(out2.Errors) == 0 {
		t.Error("second undo should report an error")
	}
}

func TestUndoImportRefusedAfterWatchProgress(t *testing.T) {
	env := newParityEnv(t)
	ctx := context.Background()

	destDir := filepath.Join(env.cfg.LibraryPath, "Movies", "Guarded Fixture (2024)")
	srcDir := t.TempDir()
	destVideo := filepath.Join(destDir, "Guarded.Fixture.2024.mkv")
	srcVideo := filepath.Join(srcDir, "Guarded.Fixture.2024.mkv")
	if err := os.MkdirAll(destDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(destVideo, []byte("bits"), 0o644); err != nil {
		t.Fatal(err)
	}
	title, err := env.queries.InsertTitle(ctx, sqlc.InsertTitleParams{Kind: "movie", Name: "Guarded Fixture", Genres: "[]"})
	if err != nil {
		t.Fatal(err)
	}
	// Episode gained watch progress after the import.
	if _, err := env.queries.InsertEpisode(ctx, sqlc.InsertEpisodeParams{
		TitleID: title.ID, SeasonNumber: sql.NullInt64{Int64: 1, Valid: true},
		Number: sql.NullInt64{Int64: 1, Valid: true},
		Name:   sql.NullString{String: "Guarded Fixture", Valid: true},
		Status: "downloaded", ProgressSeconds: 120,
	}); err != nil {
		t.Fatal(err)
	}
	movesJSON, _ := json.Marshal([]filemove.Pair{{From: srcVideo, To: destVideo}})
	titlesJSON, _ := json.Marshal([]int64{title.ID})
	journalID, err := env.queries.InsertMoveJournal(ctx, sqlc.InsertMoveJournalParams{
		Kind: "import", Moves: string(movesJSON), TitleIds: string(titlesJSON),
		PrevLibraryPath: sql.NullString{},
	})
	if err != nil {
		t.Fatal(err)
	}

	rec := requestJSON(env.handler, http.MethodPost, "/api/imports/undo", `{"id":`+itoa(journalID)+`}`)
	out := decodeBody[UndoOut](t, rec)
	if len(out.Errors) == 0 || out.MovedBack != 0 {
		t.Fatalf("guarded undo = %+v, want refusal with no moves", out)
	}
	if _, err := os.Stat(destVideo); err != nil {
		t.Errorf("library file was moved despite refusal: %v", err)
	}
	if _, err := env.queries.GetTitle(ctx, title.ID); err != nil {
		t.Errorf("title deleted despite refusal: %v", err)
	}
}

func itoa(v int64) string {
	return jsonNumber(v)
}

func jsonNumber(v int64) string {
	b, _ := json.Marshal(v)
	return string(b)
}
