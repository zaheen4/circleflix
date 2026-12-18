package streaming

import (
	"context"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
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
	mgr         *Manager
	name        string // HLSName bucket-0 identity (state/active key)
	episodeID   int64
	audioIndex  *int64
	sourcePath  string
	dir         string // <CacheDir>/hls-vod/<name>/
	ffmpeg      string
	durationSec float64

	mu     sync.Mutex // grid/durationSec/kfList (set once at registration)
	grid   []float64
	kfList []float64 // full source keyframe PTS list (for sample-trim alignment)
	// kfIdxForGrid maps each grid boundary index to its index in
	// kfList (-1 when unmatched, e.g. the clamped first boundary).
	kfIdxForGrid []int

	// lastServedSeg is the highest segment index served to the
	// client (the prefetch lead anchor); prefetchActive guards the
	// single background prefetch goroutine, tracked by
	// prefetchWg so Shutdown can await it.
	lastServedSeg  atomic.Int64
	prefetchMu     sync.Mutex
	prefetchActive bool
	prefetchWg     sync.WaitGroup

	// spans memoizes measured presentation spans per segment
	// (files are immutable once installed; entries are dropped
	// when a segment is re-encoded).
	spansMu sync.Mutex
	spans   map[int]spanInfo
}

type spanInfo struct {
	span  float64
	valid bool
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

func (s *vodSession) kfListSlice() []float64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.kfList
}

func (s *vodSession) setKfList(kf []float64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.kfList = kf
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

// spanToleranceSec is how far a segment's measured presentation
// span may deviate from its grid window before it is treated as
// not-ready (re-encoded). Fragment presentation diffs trail grid
// diffs by ~0.06-0.3s in the muxer output; overshoots beyond this
// (media from the next GOP kept inside this segment) cause seam
// stalls in players.
const spanToleranceSec = 0.4

// measureSpanFile returns the video presentation span (seconds)
// and first-packet presentation start of an init+segment pair,
// measured with ffprobe (the authoritative demuxer view), plus
// whether the packet timeline is dense (no gaps >1s — a sparse
// result means the encode dropped most video packets, e.g. a
// -t bound below the output timestamp start). Parser-derived
// spans are unreliable for segment-muxer output (tfhd default
// durations are garbage in first fragments, and ffprobe packet
// durations inherit that garbage for the first sample), so span
// is computed from packet pts range + trailing frame delta and
// duration_time is ignored. Callers memoize via segmentSpan.
// err is non-nil only when measurement itself failed (tool/file
// problems); a broken-but-readable segment returns valid=false.
func (m *Manager) measureSpanFile(segPath, initPath string) (span, pres0 float64, valid bool, err error) {
	ffprobe := m.ffprobePath()
	if ffprobe == "" {
		return 0, 0, false, fmt.Errorf("ffprobe not available")
	}
	initData, err := os.ReadFile(initPath)
	if err != nil {
		return 0, 0, false, err
	}
	segData, err := os.ReadFile(segPath)
	if err != nil {
		return 0, 0, false, err
	}
	tmp, err := os.CreateTemp(filepath.Dir(segPath), ".span-*")
	if err != nil {
		return 0, 0, false, err
	}
	tmpName := tmp.Name()
	defer func() { _ = os.Remove(tmpName) }()
	if _, err := tmp.Write(initData); err != nil {
		_ = tmp.Close()
		return 0, 0, false, err
	}
	if _, err := tmp.Write(segData); err != nil {
		_ = tmp.Close()
		return 0, 0, false, err
	}
	if err := tmp.Close(); err != nil {
		return 0, 0, false, err
	}
	ctx, cancel := context.WithTimeout(m.ctxOrBackground(), 15*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, ffprobe, "-v", "error",
		"-select_streams", "v:0", "-show_packets",
		"-show_entries", "packet=pts_time", "-of", "csv=p=0",
		tmpName).Output()
	if err != nil {
		return 0, 0, false, err
	}
	var ptsList []float64
	for _, line := range strings.Split(string(out), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if v, perr := strconv.ParseFloat(line, 64); perr == nil {
			ptsList = append(ptsList, v)
		}
	}
	if len(ptsList) == 0 {
		return 0, 0, false, fmt.Errorf("no video packets in segment")
	}
	pres0 = ptsList[0]
	sorted := append([]float64(nil), ptsList...)
	sort.Float64s(sorted)
	maxGap := 0.0
	for i := 1; i < len(sorted); i++ {
		if g := sorted[i] - sorted[i-1]; g > maxGap {
			maxGap = g
		}
	}
	trailing := 0.04
	if len(sorted) >= 2 {
		trailing = sorted[len(sorted)-1] - sorted[len(sorted)-2]
		if trailing <= 0 {
			trailing = 0.04
		}
	}
	span = (sorted[len(sorted)-1] - sorted[0]) + trailing
	valid = len(sorted) >= 2 && maxGap <= 1.0
	return span, pres0, valid, nil
}

// measurePacketPres returns per-track presentation timestamps
// (in track timescale ticks, decode order) and the video
// keyframe presentation times (seconds) for an init+segment
// pair, via ffprobe on a concatenated temp file. Used to drive
// sample-accurate trimming without deriving durations from
// unreliable tfhd defaults.
func (m *Manager) measurePacketPres(segPath, initPath string) (map[uint32][]int64, []float64, error) {
	ffprobe := m.ffprobePath()
	if ffprobe == "" {
		return nil, nil, fmt.Errorf("ffprobe not available")
	}
	initData, err := os.ReadFile(initPath)
	if err != nil {
		return nil, nil, err
	}
	tracks, err := parseInitTracks(initData)
	if err != nil {
		return nil, nil, err
	}
	segData, err := os.ReadFile(segPath)
	if err != nil {
		return nil, nil, err
	}
	tmp, err := os.CreateTemp(filepath.Dir(segPath), ".pres-*")
	if err != nil {
		return nil, nil, err
	}
	tmpName := tmp.Name()
	defer func() { _ = os.Remove(tmpName) }()
	if _, err := tmp.Write(initData); err != nil {
		_ = tmp.Close()
		return nil, nil, err
	}
	if _, err := tmp.Write(segData); err != nil {
		_ = tmp.Close()
		return nil, nil, err
	}
	if err := tmp.Close(); err != nil {
		return nil, nil, err
	}
	out := map[uint32][]int64{}
	var videoKfSec []float64
	for _, tc := range tracks {
		spec := "v:0"
		isVideo := tc.handler == "vide"
		if !isVideo {
			spec = "a:0"
		}
		entries := "packet=pts_time"
		if isVideo {
			entries = "packet=pts_time,flags"
		}
		ctx, cancel := context.WithTimeout(m.ctxOrBackground(), 15*time.Second)
		res, perr := exec.CommandContext(ctx, ffprobe, "-v", "error",
			"-select_streams", spec, "-show_packets",
			"-show_entries", entries, "-of", "csv=p=0",
			tmpName).Output()
		cancel()
		if perr != nil {
			continue
		}
		tscale := float64(tc.timescale)
		if tscale == 0 {
			tscale = 16000
		}
		var ticks []int64
		for _, line := range strings.Split(string(res), "\n") {
			line = strings.TrimSpace(line)
			if line == "" {
				continue
			}
			parts := strings.Split(line, ",")
			v, ferr := strconv.ParseFloat(strings.TrimSpace(parts[0]), 64)
			if ferr != nil {
				continue
			}
			ticks = append(ticks, int64(math.Round(v*tscale)))
			if isVideo && len(parts) > 1 && strings.HasPrefix(strings.TrimSpace(parts[1]), "K") {
				videoKfSec = append(videoKfSec, v)
			}
		}
		if len(ticks) > 0 {
			out[tc.trackID] = ticks
		}
	}
	if len(out) == 0 {
		return nil, nil, fmt.Errorf("no packet timestamps measured")
	}
	return out, videoKfSec, nil
}

// alignKfOffset finds the constant offset (file timeline minus
// source timeline, seconds) aligning encoded-file keyframe
// presentation times to the source keyframe list, by diff
// sequence matching. Uniform-GOP sources leave the alignment
// ambiguous by whole GOP periods; among equally good candidates
// the one whose first source keyframe is closest to (but not
// after) seekIn wins — the demuxer lands at-or-before the seek
// target. It returns the winning source index m (file keyframe
// k corresponds to source keyframe m+k) so callers can refine
// the offset locally at the window's keyframe. ok=false when no
// alignment is convincing (diff spread > 2.5s; presentation
// diffs drift by ~60ms per fragment in muxer output, so the
// spread grows slowly along the file).
func alignKfOffset(fileKfSec, srcKf []float64, seekIn float64) (offset float64, m int, ok bool) {
	if len(fileKfSec) == 0 || len(srcKf) < len(fileKfSec) {
		return 0, -1, false
	}
	bestScore := math.Inf(1)
	type cand struct {
		m     int
		off   float64
		score float64
	}
	var cands []cand
	for m := 0; m+len(fileKfSec) <= len(srcKf); m++ {
		diffs := make([]float64, len(fileKfSec))
		for k := range fileKfSec {
			diffs[k] = fileKfSec[k] - srcKf[m+k]
		}
		sorted := append([]float64(nil), diffs...)
		sort.Float64s(sorted)
		score := sorted[len(sorted)-1] - sorted[0]
		cands = append(cands, cand{m: m, off: sorted[len(sorted)/2], score: score})
		if score < bestScore {
			bestScore = score
		}
	}
	if bestScore > 2.5 {
		return 0, -1, false
	}
	best := cand{m: -1, score: math.Inf(1)}
	bestDist := math.Inf(1)
	for _, c := range cands {
		if c.score > bestScore+0.05 {
			continue
		}
		dist := math.Abs(srcKf[c.m] - seekIn)
		if srcKf[c.m] > seekIn+0.01 {
			dist += 1e6 // prefer candidates starting at-or-before the seek
		}
		if dist < bestDist {
			bestDist = dist
			best = c
		}
	}
	if best.m < 0 {
		return 0, -1, false
	}
	return best.off, best.m, true
}

// segmentSpan returns the measured presentation span and
// packet-density validity for a cached segment (memoized; files
// are immutable once installed). known=false means measurement
// was impossible (tool/file failure), distinct from a measured
// invalid segment.
func (s *vodSession) segmentSpan(segIdx int) (span float64, valid bool, known bool) {
	s.spansMu.Lock()
	if s.spans != nil {
		if v, ok := s.spans[segIdx]; ok {
			s.spansMu.Unlock()
			return v.span, v.valid, true
		}
	}
	s.spansMu.Unlock()
	if s.mgr == nil {
		return 0, false, false
	}
	span, _, valid, err := s.mgr.measureSpanFile(s.segPath(segIdx),
		filepath.Join(s.dir, fmt.Sprintf("init-seg%05d.mp4", segIdx)))
	if err != nil {
		return 0, false, false
	}
	s.spansMu.Lock()
	if s.spans == nil {
		s.spans = map[int]spanInfo{}
	}
	s.spans[segIdx] = spanInfo{span: span, valid: valid}
	s.spansMu.Unlock()
	return span, valid, true
}

func (s *vodSession) forgetSpan(segIdx int) {
	s.spansMu.Lock()
	delete(s.spans, segIdx)
	s.spansMu.Unlock()
}

// segmentReady reports whether segIdx's media file exists complete
// (per-segment encodes write to a temp dir and rename into place,
// init first, so a visible seg file is always complete) AND its
// measured presentation span matches the grid window within
// tolerance. Overshooting cached segments (from encodes whose
// boundary keyframe did not fragment) are treated as missing and
// re-encoded, so bad cache self-heals.
func (s *vodSession) segmentReady(segIdx int) bool {
	if segIdx < 0 || segIdx >= len(s.gridSlice()) {
		return false
	}
	info, err := os.Stat(s.segPath(segIdx))
	if err != nil || info.Size() == 0 {
		return false
	}
	span, valid, known := s.segmentSpan(segIdx)
	if !known {
		// Span unverifiable (e.g. ffprobe missing): fall back to
		// existence so playback degrades rather than re-encoding
		// forever.
		return true
	}
	return valid && math.Abs(span-s.segDur(segIdx)) <= spanToleranceSec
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
	seekIn := grid[segIdx]
	dur := s.segDur(segIdx)
	nextDur := dur
	if segIdx+1 < len(grid) {
		nextDur = s.segDur(segIdx + 1)
	}
	// Input-seek only: the demuxer lands at-or-before the window
	// start (pre-roll kept; sample trimming cuts by presentation
	// time). Output-seek discard is NOT used: with stream copy it
	// silently drops most packets in long GOPs (ffmpeg sync
	// discards by DTS across B-frame reorder). The encode runs
	// generously past the window end (pre-roll + window + next
	// segment + margin) so every sample in/after the window is
	// present for trimming; the file is then sample-trimmed to
	// exactly [grid[segIdx], grid[segIdx]+dur) in presentation
	// time, aligned via source-keyframe diffs from ffprobe.
	bound := dur + nextDur + 45
	if err := os.MkdirAll(s.dir, 0o755); err != nil {
		return httpError(503, "Could not encode HLS segment")
	}
	m.MarkActive(s.name)
	defer m.UnmarkActive(s.name)
	m.evictStaleVODDirs(s.episodeID, s.name)

	initName := fmt.Sprintf("init-seg%05d.mp4", segIdx)
	token := fmt.Sprintf("vodseg:%s:%d", s.name, segIdx)
	tmpDir, err := os.MkdirTemp(s.dir, fmt.Sprintf(".tmp-seg%05d-*", segIdx))
	if err != nil {
		return httpError(503, "Could not encode HLS segment")
	}
	defer func() { _ = os.RemoveAll(tmpDir) }()
	ctx, cancel := context.WithTimeout(m.ctxOrBackground(), 120*time.Second)
	defer cancel()
	cmd := []string{s.ffmpeg, "-y"}
	if seekIn > 0 {
		cmd = append(cmd, "-ss", strconv.FormatFloat(seekIn, 'f', 3, 64))
	}
	cmd = append(cmd, "-i", s.sourcePath, "-t", strconv.FormatFloat(bound, 'f', 3, 64), "-map", "0:v:0")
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
	// segment file; sample trimming cuts it at the window end.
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
		return httpError(503, "Could not encode HLS segment")
	}
	tmpSeg := filepath.Join(tmpDir, fmt.Sprintf("seg-%05d.m4s", segIdx))
	tmpInit := filepath.Join(tmpDir, initName)
	if _, serr := os.Stat(tmpSeg); serr != nil {
		return httpError(503, "Could not encode HLS segment")
	}
	// Sample-trim to the window. Alignment: ffprobe keyframe
	// presentation times in the encoded file vs the source
	// keyframe list (diffs must match under a single offset).
	windowEnd := grid[segIdx] + dur
	presTicks, fileKfSec, perr := m.measurePacketPres(tmpSeg, tmpInit)
	if perr != nil {
		m.log().Warn("could not list packet timestamps for sample trim", "name", s.name, "seg", segIdx, "error", perr)
	} else if offsetSec, mIdx, ok := alignKfOffset(fileKfSec, s.kfListSlice(), seekIn); ok {
		// Refine the offset locally at this window's keyframe
		// (global median drifts with per-fragment jitter).
		s.mu.Lock()
		j := -1
		if segIdx < len(s.kfIdxForGrid) {
			j = s.kfIdxForGrid[segIdx]
		}
		s.mu.Unlock()
		if j >= mIdx && j-mIdx < len(fileKfSec) {
			offsetSec = fileKfSec[j-mIdx] - grid[segIdx]
		}
		if stErr := sampleTrimFile(tmpSeg, tmpInit, grid[segIdx], windowEnd, offsetSec, presTicks); stErr != nil {
			m.log().Warn("could not sample-trim vod segment", "name", s.name, "seg", segIdx, "error", stErr)
		}
	} else {
		m.log().Warn("could not align segment keyframes for sample trim", "name", s.name, "seg", segIdx)
		if _, terr := trimSegmentFile(tmpSeg, tmpInit, dur); terr != nil {
			m.log().Warn("could not trim vod segment", "name", s.name, "seg", segIdx, "error", terr)
		}
	}
	if span, _, valid, merr := m.measureSpanFile(tmpSeg, tmpInit); merr == nil {
		if !valid || math.Abs(span-dur) > spanToleranceSec {
			m.log().Warn("vod segment span off after trim", "name", s.name, "seg", segIdx, "span", span, "want", dur, "valid", valid)
		}
	}
	// Init first, then the segment: a visible segment file
	// implies its init is in place.
	if _, serr := os.Stat(tmpInit); serr == nil {
		if rerr := os.Rename(tmpInit, initDest); rerr != nil {
			m.log().Warn("could not install vod init segment", "name", s.name, "seg", segIdx, "error", rerr)
		}
	}
	if rerr := os.Rename(tmpSeg, dest); rerr != nil {
		return httpError(503, "Could not encode HLS segment")
	}
	s.forgetSpan(segIdx)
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
		lastAttemptSeg := -1
		lastAttemptAt := time.Time{}
		for {
			next, ok := s.nextPrefetchSegment()
			if !ok {
				return
			}
			if next == lastAttemptSeg && time.Since(lastAttemptAt) < 30*time.Second {
				// Encode produced a not-ready segment (span
				// verification failed): don't churn on it in
				// the background; demand requests will retry.
				return
			}
			lastAttemptSeg, lastAttemptAt = next, time.Now()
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
		mgr:  m,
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
	if kf, kerr := m.SourceKeyframes(sourcePath); kerr == nil {
		s.setKfList(kf)
		// Map grid boundaries to keyframe indices (boundaries are
		// keyframe values verbatim, except a clamped first value).
		idx := make([]int, len(grid))
		pos := make(map[float64]int, len(kf))
		for vi, v := range kf {
			pos[v] = vi
		}
		for gi, gv := range grid {
			if vi, ok := pos[gv]; ok {
				idx[gi] = vi
			} else {
				idx[gi] = -1
			}
		}
		s.mu.Lock()
		s.kfIdxForGrid = idx
		s.mu.Unlock()
	}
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
