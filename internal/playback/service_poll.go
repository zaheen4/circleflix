package playback

import (
	"context"
	"database/sql"
	"net/url"
	"path/filepath"
	"strconv"
	"time"

	"github.com/zaheen4/circleflix/internal/db/sqlc"
)

func (s *Service) fetchPosition(ctx context.Context, session *Session) (Position, error) {
	switch session.Player {
	case "vlc":
		if s.opts.VLCStatus != nil {
			return s.opts.VLCStatus(ctx, session)
		}
		client := &VLCClient{BaseURL: vlcBaseURL(session.Port), Password: session.Password}
		return client.Status(ctx)
	case "mpc":
		if s.opts.MPCStatus != nil {
			return s.opts.MPCStatus(ctx, session)
		}
		return (&MPCClient{}).Status(ctx)
	default:
		if s.opts.MPVPosition != nil {
			return s.opts.MPVPosition(ctx, session)
		}
		return (&MPVClient{SocketPath: session.SocketPath}).Position(ctx)
	}
}

func vlcBaseURL(port int) string {
	return "http://127.0.0.1:" + strconv.Itoa(port)
}

// pollLoop mirrors _poll_loop: each poll fetch races process exit in
// its own goroutine (abandoned on exit; transports honor ctx), a final
// attributed fetch runs on natural exit, then the session finalizes.
func (s *Service) pollLoop(ctx context.Context, session *Session) {
	// The session slot is cleared explicitly on both exit paths
	// (natural: after finalize below; stopped: stopSessionLocked
	// after its finalize) so the nil broadcast never precedes the
	// final progress write.
	defer close(session.pollDone)
	attributed := false
loop:
	for !session.procExited.Load() || !attributed {
		fetchCtx, cancelFetch := context.WithCancel(ctx)
		resultCh := make(chan bool, 1)
		go func() { resultCh <- s.pollOnce(fetchCtx, session) }()
		select {
		case ok := <-resultCh:
			cancelFetch()
			if ok {
				attributed = true
			}
		case <-session.waitDone:
			cancelFetch()
			// Brief grace for the in-flight poll to land its apply
			// (Python captures a poll completing in the same race).
			select {
			case ok := <-resultCh:
				if ok {
					attributed = true
				}
			case <-time.After(200 * time.Millisecond):
			}
			break loop
		case <-ctx.Done():
			cancelFetch()
			return
		}
		if session.procExited.Load() {
			break
		}
		select {
		case <-ctx.Done():
			cancelFetch()
			return
		case <-session.waitDone:
			break loop
		case <-time.After(s.opts.PollInterval):
		}
	}
	// Process exited: drain the wait, then one final attributed fetch.
	if session.waitDone != nil {
		<-session.waitDone
	}
	if attributed {
		func() {
			fetchCtx, cancel := context.WithTimeout(context.Background(), s.opts.PollInterval)
			defer cancel()
			resultCh := make(chan Position, 1)
			go func() {
				pos, err := s.fetchPosition(fetchCtx, session)
				if err == nil {
					resultCh <- pos
				}
				close(resultCh)
			}()
			select {
			case pos, ok := <-resultCh:
				if ok {
					s.applyPoll(session, pos, true)
				}
			case <-time.After(s.opts.PollInterval):
				s.logger().Debug("playback final fetch timed out", "episode_id", session.episodeID())
			}
		}()
	} else {
		s.logger().Warn("playback process exited before first successful poll", "episode_id", session.episodeID())
	}
	s.finalizeSession(context.Background(), session)
	if s.session.CompareAndSwap(session, nil) {
		s.broadcastActive()
	}
}

func (s *Service) pollOnce(ctx context.Context, session *Session) bool {
	pos, err := s.fetchPosition(ctx, session)
	if err != nil {
		if session.Player == "mpc" {
			session.mu.Lock()
			warned := session.mpcUnreachableWarned
			if !warned {
				session.mpcUnreachableWarned = true
			}
			session.mu.Unlock()
			if !warned {
				s.logger().Warn("MPC web interface unreachable; progress tracking unavailable until enabled (MPC Options → Player → Web Interface, port 13579)", "episode_id", session.episodeID())
			}
		}
		s.logger().Debug("playback position fetch failed", "episode_id", session.episodeID(), "error", err)
		return false
	}
	beforeEpisode := session.episodeID()
	if !s.applyPoll(session, pos, false) {
		return false
	}
	s.persistIfChanged(context.Background(), session, pos)
	if session.episodeID() != beforeEpisode {
		// Playlist advance: notify even if this poll's persist was a
		// no-op, so listeners move the playing indicator/progress.
		s.broadcastActive()
	}
	return true
}

func (sess *Session) episodeID() int64 {
	sess.mu.Lock()
	defer sess.mu.Unlock()
	return sess.EpisodeID
}

func absFloat(f float64) float64 {
	if f < 0 {
		return -f
	}
	return f
}

func (s *Service) mapPlaylistIndex(session *Session, pos Position) *int {
	paths := session.PlaylistPaths
	if len(paths) == 0 {
		return nil
	}
	if pos.KeyIndex != nil {
		idx := int(*pos.KeyIndex)
		if idx >= 0 && idx < len(paths) {
			return &idx
		}
		return nil
	}
	if pos.KeyString == nil || *pos.KeyString == "" {
		return nil
	}
	key := *pos.KeyString
	candidates := []string{key}
	if unq := unquotePath(key); unq != key {
		candidates = append(candidates, unq)
	}
	for _, cand := range candidates {
		normalized := filepath.Clean(cand)
		for i, p := range paths {
			if normalized == filepath.Clean(p) || cand == p {
				return &i
			}
		}
	}
	wanted := filepath.Base(unquotePath(key))
	var matches []int
	for i, p := range paths {
		if filepath.Base(p) == wanted {
			matches = append(matches, i)
		}
	}
	if len(matches) == 1 {
		return &matches[0]
	}
	return nil
}

func unquotePath(p string) string {
	if unq, err := url.PathUnescape(p); err == nil {
		return unq
	}
	return p
}

func (s *Service) advancePlausible(ctx context.Context, session *Session, mapped int, position *float64) bool {
	if position == nil || session.LastPosition == nil {
		return true
	}
	if session.RuntimeSeconds != nil && *session.RuntimeSeconds > 0 &&
		*session.LastPosition >= WatchedFraction*float64(*session.RuntimeSeconds) {
		return true
	}
	if mapped >= len(session.PlaylistEpisodeIDs) {
		return false
	}
	newProgress, _, err := s.readEpisodeProgress(ctx, session.PlaylistEpisodeIDs[mapped])
	if err != nil {
		newProgress = 0
	}
	return *position <= float64(newProgress)+advanceNewPositionSlackSeconds
}

func (s *Service) clearPendingAdvance(session *Session) {
	session.pendingAdvanceIndex = nil
	session.pendingAdvanceCount = 0
}

// applyPoll mirrors _apply_poll attribution rules.
// applyPoll must be called with no other applyPoll in flight for the
// session (the poll goroutine owns attribution; an abandoned fetch
// goroutine may briefly overlap the final fetch — session.mu serializes).
func (s *Service) applyPoll(session *Session, pos Position, final bool) bool {
	session.mu.Lock()
	defer session.mu.Unlock()
	return s.applyPollLocked(session, pos, final)
}

func (s *Service) applyPollLocked(session *Session, pos Position, final bool) bool {
	if pos.Position != nil && pos.Duration != nil && *pos.Duration > 0 &&
		*pos.Position > float64(*pos.Duration)+maxPositionOverrunSeconds {
		return false
	}
	episodeIDs := session.PlaylistEpisodeIDs
	if len(episodeIDs) == 0 {
		episodeIDs = []int64{session.EpisodeID}
	}
	hasKey := pos.KeyString != nil || pos.KeyIndex != nil
	if !hasKey {
		if len(episodeIDs) > 1 {
			if pos.Position == nil {
				return false
			}
			if session.RuntimeSeconds != nil && *pos.Position > float64(*session.RuntimeSeconds) {
				return false
			}
			if session.LastPosition != nil && *pos.Position < *session.LastPosition {
				return false
			}
		}
		s.clearPendingAdvance(session)
	} else if len(session.PlaylistPaths) > 0 {
		mappedPtr := s.mapPlaylistIndex(session, pos)
		if mappedPtr == nil {
			return false
		}
		mapped := *mappedPtr
		if mapped == session.PlaylistIndex {
			s.clearPendingAdvance(session)
		} else {
			if final {
				return false
			}
			if !s.advancePlausible(context.Background(), session, mapped, pos.Position) {
				if session.pendingAdvanceIndex != nil && *session.pendingAdvanceIndex == mapped {
					session.pendingAdvanceCount++
				} else {
					session.pendingAdvanceIndex = &mapped
					session.pendingAdvanceCount = 1
				}
				if session.pendingAdvanceCount < advanceSustainedPolls {
					return false
				}
			}
			s.advanceToIndexLocked(context.Background(), session, mapped)
		}
	}
	s.notePosition(session, pos)
	return true
}

func (s *Service) notePosition(session *Session, pos Position) {
	if pos.Position != nil {
		session.LastPosition = pos.Position
	}
	if pos.Duration != nil && *pos.Duration > 0 {
		session.RuntimeSeconds = pos.Duration
	}
}

// advanceToIndexLocked requires session.mu held.
func (s *Service) advanceToIndexLocked(ctx context.Context, session *Session, newIndex int) {
	newEpisodeID := session.PlaylistEpisodeIDs[newIndex]
	s.clearPendingAdvance(session)
	if newEpisodeID == session.EpisodeID {
		session.PlaylistIndex = newIndex
		return
	}
	s.finalizeCurrentEpisodeLocked(ctx, session)
	progress, runtimeSecs, err := s.readEpisodeProgress(ctx, newEpisodeID)
	if err != nil {
		s.logger().Warn("playback advance DB read failed", "error", err)
		progress, runtimeSecs = 0, nil
	}
	session.EpisodeID = newEpisodeID
	session.PlaylistIndex = newIndex
	session.LastPosition = nil
	session.RuntimeSeconds = runtimeSecs
	session.lastDBPosition = float64Ptr(float64(progress))
	session.lastDBRuntime = runtimeSecs
}

func (s *Service) persistIfChanged(ctx context.Context, session *Session, pos Position) {
	persisted := func() bool {
		session.mu.Lock()
		defer session.mu.Unlock()
		positionChanged := pos.Position != nil && (session.lastDBPosition == nil ||
			absFloat(*pos.Position-*session.lastDBPosition) >= persistMinDeltaSeconds)
		runtimeNew := pos.Duration != nil && *pos.Duration > 0 && (session.lastDBRuntime == nil || *pos.Duration != *session.lastDBRuntime)
		if !positionChanged && !runtimeNew {
			return false
		}
		ep, err := s.queries.GetEpisode(ctx, session.EpisodeID)
		if err != nil {
			s.logger().Warn("playback progress persist failed", "error", err)
			return false
		}
		var progressParam int64
		if session.LastPosition != nil {
			progressParam = int64(*session.LastPosition)
		} else {
			progressParam = ep.ProgressSeconds
		}
		var runtimeParam sql.NullInt64
		if session.RuntimeSeconds != nil && *session.RuntimeSeconds > 0 {
			runtimeParam = sql.NullInt64{Int64: *session.RuntimeSeconds, Valid: true}
		}
		if err := s.queries.UpdateEpisodeProgressAndRuntime(ctx, sqlc.UpdateEpisodeProgressAndRuntimeParams{
			ProgressSeconds: progressParam,
			RuntimeSeconds:  runtimeParam,
			ID:              ep.ID,
		}); err != nil {
			s.logger().Warn("playback progress persist failed", "error", err)
			return false
		}
		session.lastDBPosition = session.LastPosition
		session.lastDBRuntime = session.RuntimeSeconds
		return true
	}()
	if persisted {
		// Broadcast outside session.mu (Active re-locks it).
		s.broadcastActive()
	}
}

func (s *Service) finalizeSession(ctx context.Context, session *Session) {
	if !session.finalized.CompareAndSwap(false, true) {
		return
	}
	s.finalizeCurrentEpisode(ctx, session)
}

func (s *Service) finalizeCurrentEpisode(ctx context.Context, session *Session) {
	session.mu.Lock()
	defer session.mu.Unlock()
	s.finalizeCurrentEpisodeLocked(ctx, session)
}

// finalizeCurrentEpisodeLocked requires session.mu held.
func (s *Service) finalizeCurrentEpisodeLocked(ctx context.Context, session *Session) {
	ep, err := s.queries.GetEpisode(ctx, session.EpisodeID)
	if err != nil {
		s.logger().Warn("playback finalize failed", "error", err)
		return
	}
	var runtimeNew *int64
	if session.RuntimeSeconds != nil && *session.RuntimeSeconds > 0 {
		runtimeNew = session.RuntimeSeconds
	}
	effectiveRuntime := ep.RuntimeSeconds
	if runtimeNew != nil {
		effectiveRuntime = sql.NullInt64{Int64: *runtimeNew, Valid: true}
	}
	newlyWatched := false
	var watchedAt sql.NullTime
	setWatched := false
	progressToWrite := ep.ProgressSeconds
	hasProgressWrite := false
	if session.LastPosition != nil {
		position := int64(*session.LastPosition)
		if effectiveRuntime.Valid && effectiveRuntime.Int64 > 0 &&
			float64(position) >= WatchedFraction*float64(effectiveRuntime.Int64) {
			if !ep.WatchedAt.Valid {
				watchedAt = sql.NullTime{Time: time.Now().UTC(), Valid: true}
				setWatched = true
				newlyWatched = true
			}
			progressToWrite = position
		} else if position < ResumeMinSeconds {
			progressToWrite = 0
		} else {
			progressToWrite = position
		}
		hasProgressWrite = true
	}
	err = s.withTx(ctx, func(q *sqlc.Queries) error {
		if runtimeNew != nil {
			if err := q.SetEpisodeRuntime(ctx, sqlc.SetEpisodeRuntimeParams{
				RuntimeSeconds: sql.NullInt64{Int64: *runtimeNew, Valid: true}, ID: ep.ID,
			}); err != nil {
				return err
			}
		}
		if setWatched {
			if err := q.SetEpisodeWatchedAt(ctx, sqlc.SetEpisodeWatchedAtParams{
				WatchedAt: watchedAt, ID: ep.ID,
			}); err != nil {
				return err
			}
		}
		if hasProgressWrite {
			var rt sql.NullInt64
			if effectiveRuntime.Valid {
				rt = effectiveRuntime
			}
			return q.UpdateEpisodeProgressAndRuntime(ctx, sqlc.UpdateEpisodeProgressAndRuntimeParams{
				ProgressSeconds: progressToWrite,
				RuntimeSeconds:  rt,
				ID:              ep.ID,
			})
		}
		return nil
	})
	if err != nil {
		s.logger().Warn("playback finalize failed", "error", err)
		return
	}
	if newlyWatched && s.opts.OnEpisodeWatched != nil {
		func() {
			defer func() {
				if r := recover(); r != nil {
					s.logger().Warn("on_episode_watched callback failed", "episode_id", session.EpisodeID, "panic", r)
				}
			}()
			s.opts.OnEpisodeWatched(session.EpisodeID)
		}()
	}
}
