package downloads

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/zaheen4/circleflix/internal/db/sqlc"
	"github.com/zaheen4/circleflix/internal/filemove"
)

// LibraryMigration is a pending library move: files downloaded under
// FromPath must land under ToPath after the restart that applies the
// new library path. Persisted atomically in library-migration.json.
type LibraryMigration struct {
	FromPath  string          `json:"from_path"`
	ToPath    string          `json:"to_path"`
	Moves     []filemove.Pair `json:"moves,omitempty"`
	JournalID int64           `json:"journal_id,omitempty"`
}

// MigrationFailure is one file that could not be moved (its source
// copy is always left in place).
type MigrationFailure struct {
	Filename string `json:"filename"`
	Error    string `json:"error"`
}

// MigrationStatus is the progress snapshot served to the Downloads page.
type MigrationStatus struct {
	State    string             `json:"state"` // idle|pending|running|done|canceled
	FromPath string             `json:"from_path"`
	ToPath   string             `json:"to_path"`
	Total    int                `json:"total"`
	Done     int                `json:"done"`
	Current  string             `json:"current"`
	Failures []MigrationFailure `json:"failures"`
}

// WritePendingMigration persists the plan atomically (tmp + rename).
func WritePendingMigration(path string, m LibraryMigration) error {
	data, err := json.Marshal(m)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// ReadPendingMigration returns nil, nil when no plan is pending.
func ReadPendingMigration(path string) (*LibraryMigration, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var m LibraryMigration
	if err := json.Unmarshal(data, &m); err != nil {
		return nil, err
	}
	if m.FromPath == "" || m.ToPath == "" || m.FromPath == m.ToPath {
		return nil, nil
	}
	return &m, nil
}

// RemovePendingMigration deletes the plan file (missing is fine).
func RemovePendingMigration(path string) error {
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

func (w *Worker) pendingMigration() (*LibraryMigration, error) {
	return ReadPendingMigration(w.cfg.LibraryMigrationPath())
}

// MigrationStatus reports the current move state: in-memory progress
// while running/done this process, otherwise the pending plan file.
func (w *Worker) MigrationStatus() MigrationStatus {
	w.migrationMu.Lock()
	status := w.migration
	cancelSet := w.migrationCancel != nil
	w.migrationMu.Unlock()
	if status.State == "done" || status.State == "failed" {
		if pending, perr := w.pendingMigration(); perr == nil && pending != nil &&
			(pending.FromPath != status.FromPath || pending.ToPath != status.ToPath) {
			return MigrationStatus{
				State: "pending", FromPath: pending.FromPath, ToPath: pending.ToPath,
				Failures: []MigrationFailure{},
			}
		}
	}
	if status.State != "" {
		if status.Failures == nil {
			status.Failures = []MigrationFailure{}
		}
		return status
	}
	_ = cancelSet
	pending, err := w.pendingMigration()
	if err == nil && pending != nil {
		return MigrationStatus{
			State: "pending", FromPath: pending.FromPath, ToPath: pending.ToPath,
			Failures: []MigrationFailure{},
		}
	}
	return MigrationStatus{State: "idle", Failures: []MigrationFailure{}}
}

func (w *Worker) setMigration(status MigrationStatus) {
	w.migrationMu.Lock()
	w.migration = status
	w.migrationMu.Unlock()
}

// CancelLibraryMigration stops a running move between files (the file
// in flight finishes atomically; its source is only removed after the
// destination verifies) or drops a not-yet-started plan.
func (w *Worker) CancelLibraryMigration() MigrationStatus {
	w.migrationMu.Lock()
	cancel := w.migrationCancel
	w.migrationMu.Unlock()
	if cancel != nil {
		cancel()
		return w.MigrationStatus()
	}
	_ = RemovePendingMigration(w.cfg.LibraryMigrationPath())
	w.setMigration(MigrationStatus{State: "idle", Failures: []MigrationFailure{}})
	return w.MigrationStatus()
}

// RunLibraryMigration executes the pending move, if any. It is safe to
// call at startup when nothing is pending (immediate return) and is
// resumable: already-moved files verify by destination size and are
// skipped, so a cancelled/failed run can restart from the same plan.
func (w *Worker) RunLibraryMigration(ctx context.Context) {
	pending, err := w.pendingMigration()
	if err != nil || pending == nil {
		return
	}
	parent := ctx
	w.mu.Lock()
	if w.lifeCtx != nil {
		parent = w.lifeCtx
	}
	w.mu.Unlock()
	runCtx, cancel := context.WithCancel(parent)
	doneCh := make(chan struct{})
	w.migrationMu.Lock()
	w.migrationCancel = cancel
	w.migrationDone = doneCh
	w.migration = MigrationStatus{
		State: "running", FromPath: pending.FromPath, ToPath: pending.ToPath,
		Failures: []MigrationFailure{},
	}
	w.migrationMu.Unlock()
	defer close(doneCh)
	defer func() {
		w.migrationMu.Lock()
		w.migrationCancel = nil
		w.migrationDone = nil
		w.migrationMu.Unlock()
		cancel()
	}()

	wasPaused := w.QueuePaused()
	if _, err := w.PauseAll(runCtx); err != nil {
		w.logger().Warn("library migration: pause-all failed", "error", err)
	}
	defer func() {
		if !wasPaused {
			if _, err := w.ResumeAll(ctx); err != nil {
				w.logger().Warn("library migration: resume-all failed", "error", err)
			}
		}
	}()

	episodes, err := w.queries.ListDownloadedEpisodes(runCtx)
	if err != nil {
		w.logger().Error("library migration: list downloaded episodes failed", "error", err)
		w.setMigration(MigrationStatus{
			State: "error", FromPath: pending.FromPath, ToPath: pending.ToPath,
			Failures: []MigrationFailure{{Filename: "", Error: err.Error()}},
		})
		return
	}
	w.migrationMu.Lock()
	w.migration.Total = len(episodes)
	w.migrationMu.Unlock()

	failures := []MigrationFailure{}
	journalMoves := append([]filemove.Pair{}, pending.Moves...)
	journalID := pending.JournalID
	if journalID == 0 {
		id, jErr := w.queries.InsertMoveJournal(runCtx, sqlc.InsertMoveJournalParams{
			Kind: "migration", Moves: "[]", TitleIds: "[]",
			PrevLibraryPath: sql.NullString{String: pending.FromPath, Valid: true},
		})
		if jErr != nil {
			w.logger().Error("library migration: create move journal failed", "error", jErr)
		} else {
			journalID = id
			pending.JournalID = id
			if err := WritePendingMigration(w.cfg.LibraryMigrationPath(), *pending); err != nil {
				w.logger().Error("library migration: persist journal id failed", "error", err)
			}
		}
	}
	// Persist the undo journal and plan after each completed pair so a
	// cancellation, crash, or failure leaves an accurate incremental
	// record of the files that actually moved.
	recordMove := func(pair filemove.Pair) {
		for _, existing := range journalMoves {
			if existing == pair {
				return
			}
		}
		journalMoves = append(journalMoves, pair)
		pending.Moves = append(pending.Moves, pair)
		if journalID != 0 {
			if data, err := json.Marshal(journalMoves); err == nil {
				// Bookkeeping must survive cancellation of the run:
				// the pair already moved, so its journal record is
				// written on a detached context.
				bookCtx, bookCancel := context.WithTimeout(context.WithoutCancel(runCtx), 30*time.Second)
				defer bookCancel()
				if err := w.queries.UpdateMoveJournalMoves(bookCtx, sqlc.UpdateMoveJournalMovesParams{
					Moves: string(data), ID: journalID,
				}); err != nil {
					w.logger().Error("library migration: update move journal failed", "error", err)
				}
			}
		}
		if err := WritePendingMigration(w.cfg.LibraryMigrationPath(), *pending); err != nil {
			w.logger().Error("library migration: persist progress failed", "error", err)
		}
	}
	done := 0
	for _, ep := range episodes {
		if runCtx.Err() != nil {
			w.setMigration(MigrationStatus{
				State: "canceled", FromPath: pending.FromPath, ToPath: pending.ToPath,
				Total: len(episodes), Done: done, Failures: failures,
			})
			return
		}
		title, err := w.queries.GetTitle(runCtx, ep.TitleID)
		if err != nil {
			failures = append(failures, MigrationFailure{Filename: epFilename(ep), Error: err.Error()})
			continue
		}
		src := migrationDest(pending.FromPath, title, ep)
		dst := migrationDest(pending.ToPath, title, ep)
		w.migrationMu.Lock()
		w.migration.Current = filepath.Base(dst)
		w.migrationMu.Unlock()
		if err := moveLibraryFile(runCtx, src, dst); err != nil {
			failures = append(failures, MigrationFailure{Filename: epFilename(ep), Error: err.Error()})
			continue
		}
		_ = filemove.PruneEmptyDirs(pending.FromPath, filepath.Dir(src))
		recordMove(filemove.Pair{From: src, To: dst})
		for _, sc := range filemove.SidecarPathsFor(src) {
			scDst := migrationSidecarDest(src, dst, sc)
			if err := moveLibraryFile(runCtx, sc, scDst); err != nil {
				failures = append(failures, MigrationFailure{Filename: filepath.Base(sc), Error: err.Error()})
			} else {
				recordMove(filemove.Pair{From: sc, To: scDst})
			}
		}
		w.updateJobDests(runCtx, ep.ID, src, dst)
		done++
		w.migrationMu.Lock()
		w.migration.Done = done
		w.migrationMu.Unlock()
	}

	// Queued/paused jobs still point at the old library
	// (tryStart uses the stored dest verbatim), so carry their partial
	// files and aria2 control sidecars over and retarget them. Without
	// this they would finish downloading into the old folder while
	// playback derives paths from the new library.
	total := len(episodes)
	if allJobs, err := w.queries.ListDownloadJobs(runCtx); err == nil {
		candidates := 0
		for _, job := range allJobs {
			if job.Status != "queued" && job.Status != "paused" {
				continue
			}
			if _, ok := destRelUnder(job.DestPath, pending.FromPath); !ok {
				continue
			}
			candidates++
			if runCtx.Err() != nil {
				break
			}
			fresh, err := w.queries.GetDownloadJob(runCtx, job.ID)
			if err != nil {
				failures = append(failures, MigrationFailure{Filename: filepath.Base(job.DestPath), Error: err.Error()})
				continue
			}
			rel, ok := destRelUnder(fresh.DestPath, pending.FromPath)
			if !ok {
				// Already retargeted (phase 1) or created post-restart.
				done++
				continue
			}
			newDest := filepath.Join(pending.ToPath, rel)
			w.migrationMu.Lock()
			w.migration.Current = filepath.Base(newDest)
			w.migrationMu.Unlock()
			failed := false
			if _, err := os.Stat(fresh.DestPath); err == nil {
				if err := moveLibraryFile(runCtx, fresh.DestPath, newDest); err != nil {
					failures = append(failures, MigrationFailure{Filename: filepath.Base(fresh.DestPath), Error: err.Error()})
					failed = true
				} else {
					_ = filemove.PruneEmptyDirs(pending.FromPath, filepath.Dir(fresh.DestPath))
					recordMove(filemove.Pair{From: fresh.DestPath, To: newDest})
					if _, err := os.Stat(fresh.DestPath + ".aria2"); err == nil {
						if err := moveLibraryFile(runCtx, fresh.DestPath+".aria2", newDest+".aria2"); err != nil {
							// Partial moved but its resume state did not:
							// the job still retargets and restarts cleanly.
							failures = append(failures, MigrationFailure{Filename: filepath.Base(fresh.DestPath) + ".aria2", Error: err.Error()})
						} else {
							recordMove(filemove.Pair{From: fresh.DestPath + ".aria2", To: newDest + ".aria2"})
						}
					}
					for _, sc := range filemove.SidecarPathsFor(fresh.DestPath) {
						scDst := migrationSidecarDest(fresh.DestPath, newDest, sc)
						if err := moveLibraryFile(runCtx, sc, scDst); err != nil {
							failures = append(failures, MigrationFailure{Filename: filepath.Base(sc), Error: err.Error()})
						} else {
							recordMove(filemove.Pair{From: sc, To: scDst})
						}
					}
				}
			}
			if failed {
				continue
			}
			if err := w.queries.UpdateDownloadJobDest(runCtx, sqlc.UpdateDownloadJobDestParams{DestPath: newDest, ID: fresh.ID}); err != nil {
				failures = append(failures, MigrationFailure{Filename: filepath.Base(fresh.DestPath), Error: err.Error()})
				continue
			}
			done++
			w.migrationMu.Lock()
			w.migration.Done = done
			w.migrationMu.Unlock()
		}
		if runCtx.Err() != nil {
			w.setMigration(MigrationStatus{
				State: "canceled", FromPath: pending.FromPath, ToPath: pending.ToPath,
				Total: total + candidates, Done: done, Failures: failures,
			})
			return
		}
		total += candidates
		w.migrationMu.Lock()
		w.migration.Total = total
		w.migrationMu.Unlock()
	} else {
		w.logger().Warn("library migration: list jobs for partial carry failed", "error", err)
		failures = append(failures, MigrationFailure{Filename: "", Error: err.Error()})
	}

	if len(failures) > 0 {
		// Keep the plan file: a later run resumes from it and retries
		// only the files that did not move. Deleting it here would
		// silently abandon the failed files in the old library.
		w.setMigration(MigrationStatus{
			State: "failed", FromPath: pending.FromPath, ToPath: pending.ToPath,
			Total: total, Done: done, Failures: failures,
		})
		w.logger().Warn("library migration finished with failures; plan kept for retry",
			"from", pending.FromPath, "to", pending.ToPath,
			"moved", done, "failures", len(failures))
		return
	}
	if journalID == 0 && len(journalMoves) > 0 {
		movesJSON, mErr := json.Marshal(journalMoves)
		if mErr == nil {
			if _, jErr := w.queries.InsertMoveJournal(runCtx, sqlc.InsertMoveJournalParams{
				Kind:            "migration",
				Moves:           string(movesJSON),
				TitleIds:        "[]",
				PrevLibraryPath: sql.NullString{String: pending.FromPath, Valid: true},
			}); jErr != nil {
				w.logger().Error("library migration: record move journal failed", "error", jErr)
			} else {
				_ = w.queries.PruneMoveJournals(runCtx)
			}
		}
	} else if journalID != 0 {
		_ = w.queries.PruneMoveJournals(runCtx)
	}
	w.setMigration(MigrationStatus{
		State: "done", FromPath: pending.FromPath, ToPath: pending.ToPath,
		Total: total, Done: done, Failures: failures,
	})
	if err := RemovePendingMigration(w.cfg.LibraryMigrationPath()); err != nil {
		w.logger().Warn("library migration: remove plan failed", "error", err)
	}
	w.logger().Info("library migration finished",
		"from", pending.FromPath, "to", pending.ToPath,
		"moved", done, "failures", len(failures))
}

// migrationSidecarDest maps a sidecar next to src onto the
// destination stem at dst (mirrors filemove's naming rule).
func migrationSidecarDest(src, dst, sidecar string) string {
	srcStem := strings.TrimSuffix(filepath.Base(src), filepath.Ext(src))
	dstStem := strings.TrimSuffix(filepath.Base(dst), filepath.Ext(dst))
	return filepath.Join(filepath.Dir(dst), dstStem+filepath.Base(sidecar)[len(srcStem):])
}

func epFilename(ep sqlc.Episode) string {
	if ep.Filename.Valid && ep.Filename.String != "" {
		return ep.Filename.String
	}
	return "episode"
}

func migrationDest(libraryPath string, title sqlc.Title, ep sqlc.Episode) string {
	return DestPathFor(
		libraryPath, title.Name, nullInt64Ptr(title.Year), title.Kind,
		ep.ID, nullStringPtr(ep.Filename), nullStringPtr(ep.Name),
		nullStringPtr(ep.FileUrl), nullInt64Ptr(ep.SeasonNumber),
	)
}

// destRelUnder returns dest's path relative to library when dest is
// strictly inside it (the queued-job retarget check).
func destRelUnder(dest, library string) (string, bool) {
	rel, err := filepath.Rel(library, dest)
	if err != nil || rel == "." || rel == ".." {
		return "", false
	}
	if len(rel) > 3 && rel[:3] == ".."+string(filepath.Separator) {
		return "", false
	}
	return rel, true
}

// updateJobDests retargets every job of the episode still pointing at
// the old absolute path to the moved destination.
func (w *Worker) updateJobDests(ctx context.Context, episodeID int64, oldDest, newDest string) {
	jobs, err := w.queries.ListJobsForEpisode(ctx, sql.NullInt64{Int64: episodeID, Valid: true})
	if err != nil {
		w.logger().Warn("library migration: list episode jobs failed", "episode_id", episodeID, "error", err)
		return
	}
	for _, job := range jobs {
		if job.DestPath == oldDest {
			if err := w.queries.UpdateDownloadJobDest(ctx, sqlc.UpdateDownloadJobDestParams{DestPath: newDest, ID: job.ID}); err != nil {
				w.logger().Warn("library migration: update job dest failed", "job_id", job.ID, "error", err)
			}
		}
	}
}

// moveLibraryFile moves one downloaded file: rename on the same
// volume, otherwise copy to a temp sibling, verify size, rename into
// place, then remove the source. An existing destination of the same
// size counts as already moved (resume idempotence); a different-size
// destination is a collision error and nothing is touched.
func moveLibraryFile(ctx context.Context, src, dst string) error {
	info, err := os.Stat(src)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			// A previous run moved the file but was interrupted before
			// retargeting the DB: an existing non-empty destination
			// counts as already moved so the retry can finish the DB
			// update instead of failing every subsequent run.
			if dstInfo, statErr := os.Stat(dst); statErr == nil && !dstInfo.IsDir() && dstInfo.Size() > 0 {
				return nil
			}
			return fmt.Errorf("source file missing: %s", filepath.Base(src))
		}
		return err
	}
	if dstInfo, err := os.Stat(dst); err == nil {
		if dstInfo.Size() == info.Size() {
			// Same size is not same content: verify before dropping
			// the source, or a colliding file would lose its copy.
			same, err := sameFileContent(ctx, src, dst)
			if err != nil {
				return err
			}
			if same {
				return os.Remove(src)
			}
			return fmt.Errorf("destination already exists with different content: %s", filepath.Base(dst))
		}
		return fmt.Errorf("destination already exists with a different size: %s", filepath.Base(dst))
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	if err := os.Rename(src, dst); err == nil {
		return nil
	}
	tmp := dst + ".migrating"
	if err := copyFile(ctx, src, tmp); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	tmpInfo, err := os.Stat(tmp)
	if err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if tmpInfo.Size() != info.Size() {
		_ = os.Remove(tmp)
		return fmt.Errorf("copy size mismatch for %s", filepath.Base(src))
	}
	if err := os.Rename(tmp, dst); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return os.Remove(src)
}

type ctxReader struct {
	ctx context.Context
	r   io.Reader
}

func (c ctxReader) Read(p []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	return c.r.Read(p)
}

func copyFile(ctx context.Context, src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()
	out, err := os.Create(dst)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, ctxReader{ctx: ctx, r: in}); err != nil {
		_ = out.Close()
		return err
	}
	return out.Close()
}

func sameFileContent(ctx context.Context, a, b string) (bool, error) {
	hashOf := func(p string) ([sha256.Size]byte, error) {
		f, err := os.Open(p)
		if err != nil {
			return [sha256.Size]byte{}, err
		}
		defer func() { _ = f.Close() }()
		h := sha256.New()
		if _, err := io.Copy(h, ctxReader{ctx: ctx, r: f}); err != nil {
			return [sha256.Size]byte{}, err
		}
		var sum [sha256.Size]byte
		copy(sum[:], h.Sum(nil))
		return sum, nil
	}
	ha, err := hashOf(a)
	if err != nil {
		return false, err
	}
	hb, err := hashOf(b)
	if err != nil {
		return false, err
	}
	return ha == hb, nil
}
