package streaming

import (
	"context"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// ---- Full-timeline VOD HLS sessions -------------------------------------------
//
// One session per (episode, audio stream): a server-generated VOD
// playlist over the segment grid (absolute numbering seg-%05d) with
// segments encoded ON DEMAND, one ffmpeg invocation per segment
// (the Netflix/Jellyfin-cache shape). Per-segment invocation is a
// correctness requirement, not a preference: within a continuous
// encode, neither the hls muxer nor the segment muxer cuts exactly
// on chosen keyframes (cuts anchor on packet interleave/demuxer
// landing, deviating by seconds — measured on real files), which
// silently shifts the playlist timeline. Encoding each segment as
// input-seek(grid[i]-30) + accurate relative output-seek, then
// truncating in Go at the first fragment at/after the window end
// (mp4frag.go), makes every segment span exactly its grid window
// by construction, with a clean per-segment init segment and
// DISCONTINUITY+MAP per segment in the playlist. Segments are
// cached on disk and reused across sessions. Beyond demand
// encodes, a background prefetch worker encodes upcoming segments
// sequentially ahead of the served position (capped lead), so
// linear playback rarely stalls on an encode — the Jellyfin
// ahead-of-playhead shape, with per-segment invocations instead
// of one continuous pass.
//
// This is the only HLS delivery model; the earlier per-bucket
// windowed segmenting was removed at cutover.

// vodSession tracks one episode+audio VOD session.
type vodSession struct {
	name        string // HLSName bucket-0 identity (state/active key)
	episodeID   int64
	audioIndex  *int64
	sourcePath  string
	dir         string // <CacheDir>/hls-vod/<name>/
	ffmpeg      string
	durationSec float64

	mu   sync.Mutex // grid/durationSec (set once at registration)
	grid []float64

	// lastServedSeg is the highest segment index served to the
	// client (the prefetch lead anchor); prefetchActive guards the
	// single background prefetch goroutine, tracked by
	// prefetchWg so Shutdown can await it.
	lastServedSeg  atomic.Int64
	prefetchMu     sync.Mutex
	prefetchActive bool
	prefetchWg     sync.WaitGroup
}

func (s *vodSession) gridSlice() []float64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.grid
}

func (s *vodSession) setGrid(grid []float64, durationSec float64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.grid = grid
	if durationSec > 0 {
		s.durationSec = durationSec
	}
}

func (s *vodSession) duration() float64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.durationSec
}

func (s *vodSession) segPath(idx int) string {
	return filepath.Join(s.dir, fmt.Sprintf("seg-%05d.m4s", idx))
}

func (s *vodSession) segDur(idx int) float64 {
	grid := s.gridSlice()
	if idx < 0 || idx >= len(grid) {
		return 0
	}
	end := s.duration()
	if idx+1 < len(grid) {
		end = grid[idx+1]
	}
	if end <= grid[idx] {
		return segmentGridIntervalSec
	}
	return end - grid[idx]
}

// vodLayout resolves the VOD session name + dir for (episode, audio,
// source): <CacheDir>/hls-vod/<HLSName bucket-0>/.
func (m *Manager) vodLayout(episodeID int64, audioIndex *int64, sourcePath string) (string, string, error) {
	info, err := os.Stat(sourcePath)
	if err != nil {
		return "", "", httpError(404, "Downloaded file not found on disk")
	}
	name := HLSName(episodeID, audioIndex, info.ModTime().UnixNano(), info.Size())
	return name, filepath.Join(m.CacheDir, "hls-vod", name), nil
}

// VODLayout resolves the VOD session name + dir for an
// episode/audio/source (404 when the source is missing).
func (m *Manager) VODLayout(episodeID int64, audioIndex *int64, sourcePath string) (string, string, error) {
	return m.vodLayout(episodeID, audioIndex, sourcePath)
}

// segmentIndexForTime returns the segment whose [start, nextStart)
// window contains t (grid boundaries ascending; last segment runs
// to duration).
func segmentIndexForTime(grid []float64, t float64) int {
	if len(grid) == 0 || t <= grid[0] {
		return 0
	}
	lo, hi := 0, len(grid)-1
	for lo < hi {
		mid := (lo + hi + 1) / 2
		if grid[mid] <= t {
			lo = mid
		} else {
			hi = mid - 1
		}
	}
	return lo
}

// buildVODPlaylist renders the full-length VOD media playlist:
// every grid segment listed with its grid-window EXTINF and its own
// init MAP (DISCONTINUITY before each MAP after the first, since
// each segment is an independent encode with tfdt starting at 0).
// ENDLIST is always present: the full timeline is known upfront.
func buildVODPlaylist(grid []float64, durationSec float64) []byte {
	if len(grid) == 0 {
		grid = []float64{0}
	}
	maxDur := 0.0
	durAt := func(i int) float64 {
		end := durationSec
		if i+1 < len(grid) {
			end = grid[i+1]
		}
		if end <= grid[i] {
			end = grid[i] + segmentGridIntervalSec
		}
		return end - grid[i]
	}
	for i := range grid {
		if d := durAt(i); d > maxDur {
			maxDur = d
		}
	}
	var b strings.Builder
	b.WriteString("#EXTM3U\n#EXT-X-VERSION:7\n")
	fmt.Fprintf(&b, "#EXT-X-TARGETDURATION:%d\n", int(math.Ceil(maxDur)))
	b.WriteString("#EXT-X-PLAYLIST-TYPE:VOD\n")
	for i := range grid {
		if i == 0 {
			fmt.Fprintf(&b, "#EXT-X-MAP:URI=\"init-seg%05d.mp4\"\n", i)
		} else {
			fmt.Fprintf(&b, "#EXT-X-DISCONTINUITY\n#EXT-X-MAP:URI=\"init-seg%05d.mp4\"\n", i)
		}
		fmt.Fprintf(&b, "#EXTINF:%.6f,\nseg-%05d.m4s\n", durAt(i), i)
	}
	b.WriteString("#EXT-X-ENDLIST\n")
	return []byte(b.String())
}

// segmentReady reports whether segIdx's media file exists complete
// (per-segment encodes write to a temp dir and rename into place,
// init first, so a visible seg file is always complete).
func (s *vodSession) segmentReady(segIdx int) bool {
	if segIdx < 0 || segIdx >= len(s.gridSlice()) {
		return false
	}
	info, err := os.Stat(s.segPath(segIdx))
	return err == nil && info.Size() > 0
}

// encodeSegment encodes exactly grid[segIdx]'s window into the
// session dir (init-segNNNNN.mp4 + seg-NNNNN.m4s). Single-flight per
// destination via the shared frame inflight map; followers wait for
// the leader and re-check.
func (m *Manager) encodeVODSegment(s *vodSession, segIdx int) error {
	dest := s.segPath(segIdx)
	initDest := filepath.Join(s.dir, fmt.Sprintf("init-seg%05d.mp4", segIdx))
	if s.segmentReady(segIdx) {
		return nil
	}
	for {
		m.frameMu.Lock()
		if m.frameInflight == nil {
			m.frameInflight = map[string]chan struct{}{}
		}
		if done, running := m.frameInflight[dest]; running {
			m.frameMu.Unlock()
			<-done
			if s.segmentReady(segIdx) {
				return nil
			}
			continue // leader failed; re-claim
		}
		done := make(chan struct{})
		m.frameInflight[dest] = done
		m.frameMu.Unlock()

		err := m.encodeVODSegmentLocked(s, segIdx, dest, initDest)
		m.frameMu.Lock()
		delete(m.frameInflight, dest)
		m.frameMu.Unlock()
		close(done)
		return err
	}
}

func (m *Manager) encodeVODSegmentLocked(s *vodSession, segIdx int, dest, initDest string) error {
	grid := s.gridSlice()
	seekIn := grid[segIdx] - 30
	if seekIn < 0 {
		seekIn = 0
	}
	// Accurate discard via output seek, relative to the input-seek
	// point. The encode runs past the window end (enough for the
	// boundary fragment to be flushed) and the segment file is
	// then truncated in Go at the first fragment starting at/after
	// the window end (trimSegmentFile). The -t bound starts tight
	// (dur+nextDur+2 in output-timestamp terms, covering both
	// anchoring regimes) and retries wider only when no boundary
	// fragment was present — the common case encodes barely more
	// than the segment itself instead of ~10x its length.
	seekRel := grid[segIdx] - seekIn
	dur := s.segDur(segIdx)
	nextDur := dur
	if segIdx+1 < len(grid) {
		nextDur = s.segDur(segIdx + 1)
	}
	lastSeg := segIdx+1 >= len(grid)
	if err := os.MkdirAll(s.dir, 0o755); err != nil {
		return httpError(503, "Could not encode HLS segment")
	}
	m.MarkActive(s.name)
	defer m.UnmarkActive(s.name)
	m.evictStaleVODDirs(s.episodeID, s.name)

	initName := fmt.Sprintf("init-seg%05d.mp4", segIdx)
	token := fmt.Sprintf("vodseg:%s:%d", s.name, segIdx)
	bounds := []float64{
		seekRel + dur + nextDur + 2,
		seekRel + dur + nextDur + 32,
		seekRel + dur + nextDur + 92,
	}
	for attempt, bound := range bounds {
		tmpDir, err := os.MkdirTemp(s.dir, fmt.Sprintf(".tmp-seg%05d-*", segIdx))
		if err != nil {
			return httpError(503, "Could not encode HLS segment")
		}
		found, err := func() (bool, error) {
			defer func() { _ = os.RemoveAll(tmpDir) }()
			ctx, cancel := context.WithTimeout(m.ctxOrBackground(), 120*time.Second)
			defer cancel()
			cmd := []string{s.ffmpeg, "-y"}
			if seekIn > 0 {
				cmd = append(cmd, "-ss", strconv.FormatFloat(seekIn, 'f', 3, 64))
			}
			cmd = append(cmd, "-i", s.sourcePath)
			if seekRel > 0 {
				// An output -ss of exactly 0 makes ffmpeg drop every
				// copied video packet; only emit the discard seek
				// when needed.
				cmd = append(cmd, "-ss", strconv.FormatFloat(seekRel, 'f', 3, 64))
			}
			cmd = append(cmd, "-t", strconv.FormatFloat(bound, 'f', 3, 64), "-map", "0:v:0")
			if s.audioIndex != nil {
				// -ac 2: Chromium MSE rejects 6-channel 5.1(side) AAC in fMP4.
				cmd = append(cmd, "-map", fmt.Sprintf("0:%d", *s.audioIndex), "-c:a", "aac", "-b:a", "160k", "-ac", "2", "-threads", "1")
			} else {
				cmd = append(cmd, "-an")
			}
			// Segment muxer with frag_keyframe: one moof fragment per
			// keyframe (the hls muxer writes one fragment per segment,
			// which cannot be trimmed), externalized header as the init
			// segment. A single huge segment_time keeps everything in one
			// segment file; trimSegmentFile cuts it at the window end.
			cmd = append(cmd,
				"-c:v", "copy",
				"-f", "segment",
				"-segment_format", "mp4",
				"-segment_format_options", "movflags=frag_keyframe+empty_moov+default_base_moof",
				"-segment_header_filename", filepath.Join(tmpDir, initName),
				"-individual_header_trailer", "0",
				"-reset_timestamps", "0",
				"-segment_time", "86400",
				"-segment_start_number", strconv.Itoa(segIdx),
				filepath.Join(tmpDir, "seg-%05d.m4s"))
			rc, err := m.execFFmpeg(ctx, cmd, token, nil)
			if err != nil || rc != 0 {
				m.log().Warn("vod segment encode failed", "name", s.name, "seg", segIdx, "error", err)
				return false, httpError(503, "Could not encode HLS segment")
			}
			tmpSeg := filepath.Join(tmpDir, fmt.Sprintf("seg-%05d.m4s", segIdx))
			tmpInit := filepath.Join(tmpDir, initName)
			if _, serr := os.Stat(tmpSeg); serr != nil {
				return false, httpError(503, "Could not encode HLS segment")
			}
			found, terr := trimSegmentFile(tmpSeg, tmpInit, dur)
			if terr != nil {
				m.log().Warn("could not trim vod segment", "name", s.name, "seg", segIdx, "error", terr)
				return false, httpError(503, "Could not encode HLS segment")
			}
			if !found && !lastSeg && attempt < len(bounds)-1 {
				// Bound too tight for this file's timestamp
				// anchoring: discard and retry wider (nothing
				// was installed, so no over-long segment is
				// ever servable).
				return false, nil
			}
			// Init first, then the segment: a visible segment file
			// implies its init is in place.
			if _, serr := os.Stat(tmpInit); serr == nil {
				if rerr := os.Rename(tmpInit, initDest); rerr != nil {
					m.log().Warn("could not install vod init segment", "name", s.name, "seg", segIdx, "error", rerr)
				}
			}
			if rerr := os.Rename(tmpSeg, dest); rerr != nil {
				return false, httpError(503, "Could not encode HLS segment")
			}
			return found, nil
		}()
		if err != nil {
			return err
		}
		if found || lastSeg || attempt == len(bounds)-1 {
			return nil
		}
	}
	return nil
}

// prefetchLeadSec caps how far ahead of the served position the
// background worker encodes; prefetchMaxAhead additionally caps
// the segment count (long-GOP files).
const (
	prefetchLeadSec   = 120.0
	prefetchMaxAhead  = 32
	prefetchLoopSleep = 100 * time.Millisecond
)

// VODNoteServed records that segIdx was served to the client and
// kicks the prefetch worker. Called by the segment handler.
func (m *Manager) VODNoteServed(name string, segIdx int) {
	s := m.vodSessionForName(name)
	if s == nil || segIdx < 0 {
		return
	}
	for {
		cur := s.lastServedSeg.Load()
		if int64(segIdx) <= cur {
			break
		}
		if s.lastServedSeg.CompareAndSwap(cur, int64(segIdx)) {
			break
		}
	}
	m.kickPrefetch(s)
}

// kickPrefetch starts the session's prefetch goroutine when none
// is running: it encodes upcoming segments sequentially (single
// flight shared with demand encodes) until the encoded lead over
// the served position reaches the cap, then stops. Served-index
// advances re-kick it.
func (m *Manager) kickPrefetch(s *vodSession) {
	if m.ctxOrBackground().Err() != nil {
		return
	}
	s.prefetchMu.Lock()
	if s.prefetchActive {
		s.prefetchMu.Unlock()
		return
	}
	s.prefetchActive = true
	s.prefetchMu.Unlock()
	s.prefetchWg.Add(1)
	go func() {
		defer s.prefetchWg.Done()
		defer func() {
			s.prefetchMu.Lock()
			s.prefetchActive = false
			s.prefetchMu.Unlock()
			// A serve may have landed while we were stopping
			// short of the cap: re-evaluate once (never after
			// shutdown began — encodes would only fail).
			if m.ctxOrBackground().Err() == nil && s.prefetchWanted() {
				m.kickPrefetch(s)
			}
		}()
		for {
			next, ok := s.nextPrefetchSegment()
			if !ok {
				return
			}
			if err := m.encodeVODSegment(s, next); err != nil {
				return
			}
			select {
			case <-m.ctxOrBackground().Done():
				return
			case <-time.After(prefetchLoopSleep):
			}
		}
	}()
}

// prefetchWanted reports whether the encoded lead is below the cap
// (used to re-kick after the worker stops).
func (s *vodSession) prefetchWanted() bool {
	_, ok := s.nextPrefetchSegment()
	return ok
}

// nextPrefetchSegment returns the lowest missing segment at/after
// the served position that is within the lead cap, or false when
// the cap is reached / everything ahead is encoded.
func (s *vodSession) nextPrefetchSegment() (int, bool) {
	grid := s.gridSlice()
	if len(grid) == 0 {
		return 0, false
	}
	served := int(s.lastServedSeg.Load())
	if served < 0 {
		served = 0
	}
	if served >= len(grid) {
		return 0, false
	}
	next := served
	for next < len(grid) && s.segmentReady(next) {
		next++
	}
	if next >= len(grid) {
		return 0, false
	}
	if next-served > prefetchMaxAhead {
		return 0, false
	}
	if grid[next]-grid[served] > prefetchLeadSec {
		return 0, false
	}
	return next, true
}

func (m *Manager) ctxOrBackground() context.Context {
	if m.ctx == nil {
		return context.Background()
	}
	return m.ctx
}

// ---- Manager registry -----------------------------------------------------------

// vodSessionForName returns the registered session for a VOD name.
func (m *Manager) vodSessionForName(name string) *vodSession {
	m.vodMu.Lock()
	defer m.vodMu.Unlock()
	if m.vodSessions == nil {
		return nil
	}
	return m.vodSessions[name]
}

func (m *Manager) getOrCreateVODSession(episodeID int64, audioIndex *int64, sourcePath, ffmpeg string, durationSec float64) (*vodSession, error) {
	name, dir, err := m.vodLayout(episodeID, audioIndex, sourcePath)
	if err != nil {
		return nil, err
	}
	m.vodMu.Lock()
	if m.vodSessions == nil {
		m.vodSessions = map[string]*vodSession{}
	}
	if s, ok := m.vodSessions[name]; ok {
		m.vodMu.Unlock()
		return s, nil
	}
	s := &vodSession{
		name: name, episodeID: episodeID, audioIndex: audioIndex,
		sourcePath: sourcePath, dir: dir, ffmpeg: ffmpeg,
		durationSec: durationSec,
	}
	m.vodSessions[name] = s
	m.vodMu.Unlock()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, httpError(503, "Could not prepare this file for browser playback")
	}
	return s, nil
}

// ensureVODGrid computes (once) the session grid.
func (m *Manager) ensureVODGrid(s *vodSession, sourcePath string, durationSec float64) error {
	if len(s.gridSlice()) > 0 {
		return nil
	}
	grid, err := m.SegmentGrid(sourcePath)
	if err != nil {
		return httpError(503, "Could not prepare this file for browser playback")
	}
	s.setGrid(grid, durationSec)
	return nil
}

// StartVODPrepare registers the VOD session and its grid. Segments
// encode lazily on request, so preparation is done as soon as the
// grid is known. Returns the session name (bucket-0 HLSName).
func (m *Manager) StartVODPrepare(episodeID int64, audioIndex *int64, sourcePath, ffmpeg string, durationSeconds float64) (string, error) {
	s, err := m.getOrCreateVODSession(episodeID, audioIndex, sourcePath, ffmpeg, durationSeconds)
	if err != nil {
		return "", err
	}
	if err := m.ensureVODGrid(s, sourcePath, durationSeconds); err != nil {
		return "", err
	}
	m.mu.Lock()
	m.byEpisode[episodeID] = s.name
	m.mu.Unlock()
	m.setState(s.name, &PrepareState{State: "done", Percent: float64Ptr(100), ETASeconds: int64Ptr(0), StartPTS: float64Ptr(0)})
	m.kickPrefetch(s)
	return s.name, nil
}

// EnsureVODSegment makes segIdx encoded (encoding it on demand when
// missing) and reports readiness. budget bounds follower waits; the
// encoding leader runs to completion under its own timeout.
func (m *Manager) EnsureVODSegment(episodeID int64, audioIndex *int64, sourcePath, ffmpeg string, durationSeconds float64, segIdx int, budget time.Duration) (bool, error) {
	s, err := m.getOrCreateVODSession(episodeID, audioIndex, sourcePath, ffmpeg, durationSeconds)
	if err != nil {
		return false, err
	}
	if err := m.ensureVODGrid(s, sourcePath, durationSeconds); err != nil {
		return false, err
	}
	if segIdx < 0 || segIdx >= len(s.gridSlice()) {
		return false, nil
	}
	if s.segmentReady(segIdx) {
		return true, nil
	}
	errCh := make(chan error, 1)
	go func() { errCh <- m.encodeVODSegment(s, segIdx) }()
	var timer <-chan time.Time
	if budget > 0 {
		timer = time.After(budget)
	}
	select {
	case err := <-errCh:
		if err != nil {
			return false, err
		}
		return s.segmentReady(segIdx), nil
	case <-timer:
		return s.segmentReady(segIdx), nil
	}
}

// VODPlaylist returns the session's VOD playlist bytes and name,
// registering the session when needed.
func (m *Manager) VODPlaylist(episodeID int64, audioIndex *int64, sourcePath, ffmpeg string, durationSeconds float64) (string, []byte, error) {
	name, err := m.StartVODPrepare(episodeID, audioIndex, sourcePath, ffmpeg, durationSeconds)
	if err != nil {
		return "", nil, err
	}
	s := m.vodSessionForName(name)
	if s == nil {
		return "", nil, httpError(503, "Could not prepare this file for browser playback")
	}
	return name, buildVODPlaylist(s.gridSlice(), s.duration()), nil
}

// VODGridLen returns the session's segment count (0 when the
// session/grid is unknown).
func (m *Manager) VODGridLen(name string) int {
	s := m.vodSessionForName(name)
	if s == nil {
		return 0
	}
	return len(s.gridSlice())
}

// VODSegTime returns the grid start time of segIdx for a session
// (0 when unknown), for serve-throttle positioning.
func (m *Manager) VODSegTime(name string, segIdx int) float64 {
	s := m.vodSessionForName(name)
	if s == nil {
		return 0
	}
	grid := s.gridSlice()
	if segIdx < 0 || segIdx >= len(grid) {
		return 0
	}
	return grid[segIdx]
}

// VODSessionStatus derives the prepare status for a VOD session
// name: done once the grid is registered (segments are lazy).
func (m *Manager) VODSessionStatus(name string) PrepareState {
	zero := 0.0
	s := m.vodSessionForName(name)
	if s == nil {
		return PrepareState{State: "idle", StartPTS: &zero}
	}
	if len(s.gridSlice()) == 0 {
		return PrepareState{State: "running", Percent: float64Ptr(0), StartPTS: &zero}
	}
	return PrepareState{State: "done", Percent: float64Ptr(100), ETASeconds: int64Ptr(0), StartPTS: &zero}
}

// CancelVODPrepare is a no-op for lazy segment encoding (no
// background process to cancel); in-flight segment encodes finish
// into the cache. Returns the session status.
func (m *Manager) CancelVODPrepare(ctx context.Context, name string) PrepareState {
	return m.VODSessionStatus(name)
}

// evictStaleVODDirs removes VOD dirs for the same episode whose
// source identity differs from keepName (replaced source file).
func (m *Manager) evictStaleVODDirs(episodeID int64, keepName string) {
	found, _ := filepath.Glob(filepath.Join(m.CacheDir, "hls-vod", fmt.Sprintf("ep%d-*.hls", episodeID)))
	keepStem := sourceStem(keepName)
	for _, p := range found {
		base := filepath.Base(p)
		if base == keepName || sourceStem(base) == keepStem || m.isActive(base) {
			continue
		}
		if err := os.RemoveAll(p); err != nil {
			m.log().Warn("could not evict stale VOD dir", "name", base, "error", err)
		} else {
			m.forgetPrepare(base)
			m.vodMu.Lock()
			delete(m.vodSessions, base)
			m.vodMu.Unlock()
		}
	}
}

// vodEntries lists VOD session dirs under <CacheDir>/hls-vod/ for
// cap accounting (size = summed files, recency = latest mtime).
func (m *Manager) vodEntries() []cacheEntry {
	entries := []cacheEntry{}
	found, _ := filepath.Glob(filepath.Join(m.CacheDir, "hls-vod", "*.hls"))
	for _, p := range found {
		dirInfo, err := os.Stat(p)
		if err != nil || !dirInfo.IsDir() {
			continue
		}
		var totalSize, latestNs int64
		_ = filepath.WalkDir(p, func(_ string, d os.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return nil
			}
			info, err := d.Info()
			if err != nil {
				return nil
			}
			totalSize += info.Size()
			if ns := info.ModTime().UnixNano(); ns > latestNs {
				latestNs = ns
			}
			return nil
		})
		if latestNs == 0 {
			latestNs = dirInfo.ModTime().UnixNano()
		}
		entries = append(entries, cacheEntry{mtimeNs: latestNs, name: filepath.Base(p), path: p, size: totalSize, isDir: true})
	}
	return entries
}
