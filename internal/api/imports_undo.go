package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/zaheen4/circleflix/internal/db/sqlc"
	"github.com/zaheen4/circleflix/internal/filemove"
)

// moveJournalCreation records exactly which database rows an import
// created, so undo never removes pre-existing or reused rows. Stored as
// structured JSON inside move_journal.title_ids for backward
// compatibility with older journals holding a plain []int64 array.
type moveJournalCreation struct {
	CreatedTitleIDs   []int64 `json:"created_title_ids,omitempty"`
	CreatedEpisodeIDs []int64 `json:"created_episode_ids,omitempty"`
	CreatedSeasonIDs  []int64 `json:"created_season_ids,omitempty"`
}

func marshalMoveJournalCreation(c moveJournalCreation) (string, error) {
	data, err := json.Marshal(c)
	if err != nil {
		return "", err
	}
	return string(data), nil
}

// parseMoveJournalCreation reads both the structured format and the
// legacy []int64 array (whose entries were treated as created titles).
func parseMoveJournalCreation(raw string) (moveJournalCreation, error) {
	var out moveJournalCreation
	if raw == "" || raw == "null" {
		return out, nil
	}
	if err := json.Unmarshal([]byte(raw), &out); err == nil {
		return out, nil
	}
	var legacy []int64
	if err := json.Unmarshal([]byte(raw), &legacy); err != nil {
		return out, err
	}
	return moveJournalCreation{CreatedTitleIDs: legacy}, nil
}

// recordMoveJournal persists one completed move batch (import
// commit or library migration) so it can be undone later. Only
// the newest 20 journals are kept.
func (s *Server) recordMoveJournal(ctx context.Context, kind string, pairs []filemove.Pair, created moveJournalCreation, prevLibraryPath string) (int64, error) {
	movesJSON, err := json.Marshal(pairs)
	if err != nil {
		return 0, err
	}
	titlesJSON, err := marshalMoveJournalCreation(created)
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
		TitleIds:        titlesJSON,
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

// undoMoveJournal reverses the remaining pairs of one journal batch.
// Preflight runs before anything moves: every destination must still
// exist, every source path must be free, and (for imports) no created
// row may have gained watch progress or in-flight jobs since. After
// each successful move-back, the journal's Moves column is rewritten
// to the remaining pairs so a retry skips already-restored pairs.
func (s *Server) undoMoveJournal(ctx context.Context, id *int64) (*undoOutput, error) {
	// Serialize with import commits and other undos: pairs are
	// rewritten from this request's snapshot, so two concurrent
	// undos could resurrect already-restored pairs.
	importCommitMu.Lock()
	defer importCommitMu.Unlock()
	var journal sqlc.MoveJournal
	var err error
	if id != nil {
		journal, err = s.deps.Queries.GetMoveJournal(ctx, *id)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, errUnprocessable("Move journal not found.")
		}
		if err != nil {
			return nil, internalErr(s, "undo move journal", err)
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
	if s.deps.Worker != nil && s.deps.Worker.MigrationStatus().State == "running" {
		out.Errors = append(out.Errors, "A library migration is running; undo refused until it finishes.")
		return &undoOutput{Body: out}, nil
	}
	if journal.UndoneAt.Valid {
		out.Errors = append(out.Errors, "This move was already undone.")
		return &undoOutput{Body: out}, nil
	}
	var pairs []filemove.Pair
	if err := json.Unmarshal([]byte(journal.Moves), &pairs); err != nil {
		return nil, internalErr(s, "undo move journal parse", err)
	}
	created, err := parseMoveJournalCreation(journal.TitleIds)
	if err != nil {
		return nil, internalErr(s, "undo move journal creation parse", err)
	}

	// --- preflight: files ---
	for _, p := range pairs {
		if _, err := os.Stat(p.To); err != nil {
			out.Errors = append(out.Errors, fmt.Sprintf("Moved file is missing: %s", p.To))
		}
		if _, err := os.Stat(p.From); err == nil {
			out.Errors = append(out.Errors, fmt.Sprintf("Original path is occupied again: %s", p.From))
		}
	}
	// --- preflight: import row guards (scoped to created rows only) ---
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
		guardedEpisodes := map[int64]bool{}
		for _, eid := range created.CreatedEpisodeIDs {
			guardedEpisodes[eid] = true
		}
		for _, tid := range created.CreatedTitleIDs {
			eps, err := s.deps.Queries.ListEpisodesByTitle(ctx, tid)
			if err != nil {
				return nil, internalErr(s, "undo move journal episodes", err)
			}
			for _, ep := range eps {
				guardedEpisodes[ep.ID] = true
			}
		}
		for eid := range guardedEpisodes {
			ep, err := s.deps.Queries.GetEpisode(ctx, eid)
			if errors.Is(err, sql.ErrNoRows) {
				continue
			}
			if err != nil {
				return nil, internalErr(s, "undo move journal episode", err)
			}
			if ep.WatchedAt.Valid || ep.ProgressSeconds > 0 {
				out.Errors = append(out.Errors, fmt.Sprintf("Episode %d has watch progress since the import; undo refused.", eid))
				continue
			}
			if activeByEpisode[eid] {
				out.Errors = append(out.Errors, fmt.Sprintf("Episode %d has downloads in flight; undo refused.", eid))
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
		if s.deps.Config != nil {
			pruneEmptyDirs(resolvePath(s.deps.Config.LibraryPath), filepath.Dir(p.To))
		}
		out.MovedBack++
		journal.Moves, err = marshalPairs(pairs[:i])
		if err != nil {
			out.Errors = append(out.Errors, fmt.Sprintf("Moved %s back but could not persist undo progress: %v", p.To, err))
			continue
		}
		if err := s.deps.Queries.UpdateMoveJournalMoves(ctx, sqlc.UpdateMoveJournalMovesParams{
			Moves: journal.Moves, ID: journal.ID,
		}); err != nil {
			out.Errors = append(out.Errors, fmt.Sprintf("Moved %s back but could not persist undo progress: %v", p.To, err))
			continue
		}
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
		for _, eid := range created.CreatedEpisodeIDs {
			if err := s.deps.Queries.DeleteEpisodeRow(ctx, eid); err != nil {
				out.Errors = append(out.Errors, fmt.Sprintf("Could not remove imported episode %d: %v", eid, err))
			}
		}
		for _, tid := range created.CreatedTitleIDs {
			if err := s.deps.Queries.DeleteTitleRow(ctx, tid); err != nil {
				out.Errors = append(out.Errors, fmt.Sprintf("Could not remove imported title %d: %v", tid, err))
			} else {
				out.TitlesRemoved++
			}
		}
		for _, sid := range created.CreatedSeasonIDs {
			if err := s.deps.Queries.DeleteSeasonRowIfEmpty(ctx, sid); err != nil {
				out.Errors = append(out.Errors, fmt.Sprintf("Could not remove imported season %d: %v", sid, err))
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

func marshalPairs(pairs []filemove.Pair) (string, error) {
	if pairs == nil {
		pairs = []filemove.Pair{}
	}
	data, err := json.Marshal(pairs)
	if err != nil {
		return "", err
	}
	return string(data), nil
}
