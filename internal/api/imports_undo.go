package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/zaheen4/circleflix/internal/db/sqlc"
	"github.com/zaheen4/circleflix/internal/filemove"
)

// recordMoveJournal persists one completed move batch (import
// commit or library migration) so it can be undone later. Only
// the newest 20 journals are kept.
func (s *Server) recordMoveJournal(ctx context.Context, kind string, pairs []filemove.Pair, titleIDs []int64, prevLibraryPath string) (int64, error) {
	movesJSON, err := json.Marshal(pairs)
	if err != nil {
		return 0, err
	}
	if titleIDs == nil {
		titleIDs = []int64{}
	}
	titlesJSON, err := json.Marshal(titleIDs)
	if err != nil {
		return 0, err
	}
	var prev sql.NullString
	if prevLibraryPath != "" {
		prev = sql.NullString{String: prevLibraryPath, Valid: true}
	}
	id, err := s.deps.Queries.InsertMoveJournal(ctx, sqlc.InsertMoveJournalParams{
		Kind:            kind,
		Moves:           string(movesJSON),
		TitleIds:        string(titlesJSON),
		PrevLibraryPath: prev,
	})
	if err != nil {
		return 0, err
	}
	_ = s.deps.Queries.PruneMoveJournals(ctx)
	return id, nil
}

// MoveJournalOut mirrors one journal row for the undo UI.
type MoveJournalOut struct {
	ID        int64      `json:"id"`
	Kind      string     `json:"kind"`
	CreatedAt time.Time  `json:"created_at"`
	MoveCount int        `json:"move_count"`
	UndoneAt  *time.Time `json:"undone_at"`
}

type moveJournalListOutput struct {
	Body struct {
		Journals []MoveJournalOut `json:"journals"`
	}
}

type undoInput struct {
	Body struct {
		ID *int64 `json:"id"`
	}
}

// UndoOut mirrors schemas.UndoOut.
type UndoOut struct {
	JournalID     int64    `json:"journal_id"`
	Kind          string   `json:"kind"`
	MovedBack     int      `json:"moved_back"`
	TitlesRemoved int      `json:"titles_removed"`
	Errors        []string `json:"errors"`
}

type undoOutput struct{ Body UndoOut }

func registerMoveUndo(api huma.API, s *Server) {
	huma.Register(api, huma.Operation{
		OperationID: "list_move_journals_api_imports_journal_get",
		Method:      http.MethodGet,
		Path:        "/api/imports/journal",
		Summary:     "List Move Journals",
		Tags:        []string{"import"},
	}, func(ctx context.Context, in *struct{}) (*moveJournalListOutput, error) {
		rows, err := s.deps.Queries.ListMoveJournals(ctx, 20)
		if err != nil {
			return nil, internalErr(s, "list move journals", err)
		}
		out := &moveJournalListOutput{}
		out.Body.Journals = []MoveJournalOut{}
		for _, r := range rows {
			var pairs []filemove.Pair
			_ = json.Unmarshal([]byte(r.Moves), &pairs)
			var undoneAt *time.Time
			if r.UndoneAt.Valid {
				undoneAt = &r.UndoneAt.Time
			}
			out.Body.Journals = append(out.Body.Journals, MoveJournalOut{
				ID: r.ID, Kind: r.Kind, CreatedAt: r.CreatedAt,
				MoveCount: len(pairs), UndoneAt: undoneAt,
			})
		}
		return out, nil
	})

	huma.Register(api, huma.Operation{
		OperationID: "undo_move_api_imports_undo_post",
		Method:      http.MethodPost,
		Path:        "/api/imports/undo",
		Summary:     "Undo Move Journal",
		Tags:        []string{"import"},
	}, func(ctx context.Context, in *undoInput) (*undoOutput, error) {
		return s.undoMoveJournal(ctx, in.Body.ID)
	})
}

// undoMoveJournal reverses one journal batch. Preflight runs
// before anything moves: every destination must still exist,
// every source path must be free, and (for imports) no created
// title may have gained watch progress or in-flight jobs since.
// Any preflight failure aborts with a report and no changes.
func (s *Server) undoMoveJournal(ctx context.Context, id *int64) (*undoOutput, error) {
	var journal sqlc.MoveJournal
	var err error
	if id != nil {
		journal, err = s.deps.Queries.GetMoveJournal(ctx, *id)
		if err != nil {
			return nil, errUnprocessable("Move journal not found.")
		}
	} else {
		rows, err := s.deps.Queries.ListMoveJournals(ctx, 20)
		if err != nil {
			return nil, internalErr(s, "undo move journal", err)
		}
		found := false
		for _, r := range rows {
			if !r.UndoneAt.Valid {
				journal, found = r, true
				break
			}
		}
		if !found {
			return nil, errUnprocessable("Nothing to undo.")
		}
	}
	out := UndoOut{JournalID: journal.ID, Kind: journal.Kind, Errors: []string{}}
	if journal.UndoneAt.Valid {
		out.Errors = append(out.Errors, "This move was already undone.")
		return &undoOutput{Body: out}, nil
	}
	var pairs []filemove.Pair
	if err := json.Unmarshal([]byte(journal.Moves), &pairs); err != nil {
		return nil, internalErr(s, "undo move journal parse", err)
	}
	var titleIDs []int64
	_ = json.Unmarshal([]byte(journal.TitleIds), &titleIDs)

	// --- preflight: files ---
	for _, p := range pairs {
		if _, err := os.Stat(p.To); err != nil {
			out.Errors = append(out.Errors, fmt.Sprintf("Moved file is missing: %s", p.To))
		}
		if _, err := os.Stat(p.From); err == nil {
			out.Errors = append(out.Errors, fmt.Sprintf("Original path is occupied again: %s", p.From))
		}
	}
	// --- preflight: import title guards ---
	if journal.Kind == "import" {
		jobs, err := s.deps.Queries.ListDownloadJobs(ctx)
		if err != nil {
			return nil, internalErr(s, "undo move journal jobs", err)
		}
		activeByEpisode := map[int64]bool{}
		for _, j := range jobs {
			if j.EpisodeID.Valid && (j.Status == "queued" || j.Status == "active" || j.Status == "paused") {
				activeByEpisode[j.EpisodeID.Int64] = true
			}
		}
		for _, tid := range titleIDs {
			eps, err := s.deps.Queries.ListEpisodesByTitle(ctx, tid)
			if err != nil {
				return nil, internalErr(s, "undo move journal episodes", err)
			}
			for _, ep := range eps {
				if ep.WatchedAt.Valid || ep.ProgressSeconds > 0 {
					out.Errors = append(out.Errors, fmt.Sprintf("Title %d has watch progress since the import; undo refused.", tid))
					break
				}
				if activeByEpisode[ep.ID] {
					out.Errors = append(out.Errors, fmt.Sprintf("Title %d has downloads in flight; undo refused.", tid))
					break
				}
			}
		}
	}
	if journal.Kind == "migration" && !journal.PrevLibraryPath.Valid {
		out.Errors = append(out.Errors, "Migration journal has no previous library path.")
	}
	if len(out.Errors) > 0 {
		return &undoOutput{Body: out}, nil
	}

	// --- execute ---
	wasPaused := true
	if journal.Kind == "migration" && s.deps.Worker != nil {
		wasPaused = s.deps.Worker.GetLimits().QueuePaused
		if _, err := s.deps.Worker.PauseAll(ctx); err != nil {
			s.deps.Logger.Warn("undo migration: pause-all failed", "error", err)
		}
		defer func() {
			if !wasPaused {
				if _, err := s.deps.Worker.ResumeAll(ctx); err != nil {
					s.deps.Logger.Warn("undo migration: resume-all failed", "error", err)
				}
			}
		}()
	}
	for i := len(pairs) - 1; i >= 0; i-- {
		p := pairs[i]
		if err := filemove.MoveOne(p.To, p.From); err != nil {
			out.Errors = append(out.Errors, fmt.Sprintf("Could not move %s back: %v", p.To, err))
			continue
		}
		out.MovedBack++
		if journal.Kind == "migration" {
			// Best-effort path retarget; the file move already
			// happened, so a failure here is reported, not fatal.
			if err := s.deps.Queries.UpdateDownloadJobDestByPath(ctx, sqlc.UpdateDownloadJobDestByPathParams{
				DestPath: p.From, DestPath_2: p.To,
			}); err != nil {
				out.Errors = append(out.Errors, fmt.Sprintf("Moved %s back but could not retarget its job: %v", p.To, err))
			}
		}
	}
	if journal.Kind == "import" && len(out.Errors) == 0 {
		for _, tid := range titleIDs {
			if err := s.deps.Queries.DeleteTitleRow(ctx, tid); err != nil {
				out.Errors = append(out.Errors, fmt.Sprintf("Could not remove imported title %d: %v", tid, err))
			} else {
				out.TitlesRemoved++
			}
		}
	}
	if journal.Kind == "migration" && len(out.Errors) == 0 {
		clone := s.configForSave()
		clone.LibraryPath = journal.PrevLibraryPath.String
		if err := clone.Save(); err != nil {
			out.Errors = append(out.Errors, fmt.Sprintf("Moved files back but could not restore the library path setting: %v", err))
		} else {
			s.markRestartRequired()
		}
	}
	if len(out.Errors) == 0 {
		if err := s.deps.Queries.MarkMoveJournalUndone(ctx, journal.ID); err != nil {
			return nil, internalErr(s, "undo move journal mark", err)
		}
	}
	if len(out.Errors) > 0 {
		out.Errors = append(out.Errors, "Undo stopped partway; journal kept for a retry.")
	}
	return &undoOutput{Body: out}, nil
}
