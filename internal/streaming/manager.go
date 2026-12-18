package streaming

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"log/slog"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/zaheen4/circleflix/internal/downloads"
)

// SubtitleCapBytes mirrors the 2MiB subtitle extraction cap.
const SubtitleCapBytes = 2 * 1024 * 1024

// Process abstracts a spawned ffmpeg child.
type Process interface {
	Terminate() error
	Wait() error
	Kill() error
	// Pause freezes the process (SIGSTOP) and Resume continues it
	// (SIGCONT); on platforms without them they return an error and
	// the caller treats pausing as unavailable.
	Pause() error
	Resume() error
}

var errPauseUnsupported = fmt.Errorf("process pause unsupported on this platform")

type execChild struct {
	cmd      *exec.Cmd
	waitOnce sync.Once
	done     chan struct{}
	waitErr  error
}

func (p *execChild) Terminate() error {
	if p.cmd.Process == nil {
		return nil
	}
	return p.cmd.Process.Signal(terminateSignal())
}

func (p *execChild) Kill() error {
	if p.cmd.Process == nil {
		return nil
	}
	return p.cmd.Process.Kill()
}

func (p *execChild) Pause() error {
	if p.cmd.Process == nil {
		return nil
	}
	sig, ok := pauseSignal()
	if !ok {
		return errPauseUnsupported
	}
	return p.cmd.Process.Signal(sig)
}

func (p *execChild) Resume() error {
	if p.cmd.Process == nil {
		return nil
	}
	sig, ok := contSignal()
	if !ok {
		return errPauseUnsupported
	}
	return p.cmd.Process.Signal(sig)
}

func (p *execChild) Wait() error {
	p.waitOnce.Do(func() {
		p.waitErr = p.cmd.Wait()
		close(p.done)
	})
	<-p.done
	return p.waitErr
}

func terminateProc(proc Process) {
	if proc == nil {
		return
	}
	_ = proc.Terminate()
	done := make(chan error, 1)
	go func() { done <- proc.Wait() }()
	select {
	case waitErr := <-done:
		_ = waitErr
		return
	case <-time.After(5 * time.Second):
	}
	_ = proc.Kill()
	select {
	case waitErr := <-done:
		_ = waitErr
	case <-time.After(5 * time.Second):
	}
}

// PrepareState mirrors one prepare-status payload.
type PrepareState struct {
	State      string   `json:"state"`
	Percent    *float64 `json:"percent"`
	ETASeconds *int64   `json:"eta_seconds"`
	Error      *string  `json:"error"`
	Native     *bool    `json:"native,omitempty"`
	// StartPTS is the actual media start (seconds) of the first HLS
	// segment (keyframe undershoot makes this < the seek bucket);
	// the frontend maps element time from it. Nil until probed.
	StartPTS *float64 `json:"start_pts,omitempty"`
}

type prepareTask struct {
	cancel     context.CancelFunc
	done       chan struct{}
	cancelling atomic.Bool
}

// Options carries manager construction seams.
type Options struct {
	CacheDir      string
	MaxBytes      int64 // <=0: env or machine-derived
	MaxAgeSeconds int64 // <=0: env or default
	EnvLookup     func(string) (string, bool)
	WatchedIDs    func() []int64
	ToolOptions   ToolOptions
	Now           func() time.Time
	Logger        *slog.Logger
}

// Manager owns remux children + the on-disk cache (StreamCacheManager port).
type Manager struct {
	CacheDir      string
	MaxBytes      int64
	MaxAgeSeconds int64
	WatchedIDs    func() []int64

	toolOpts ToolOptions
	now      func() time.Time
	logger   *slog.Logger

	ctx    context.Context
	cancel context.CancelFunc

	mu        sync.Mutex
	procs     map[string]Process
	prepares  map[string]*prepareTask
	state     map[string]*PrepareState
	byEpisode map[int64]string

	activeMu    sync.Mutex
	activeKeys  map[string]int
	keyLocksMu  sync.Mutex
	keyLocks    map[string]*keyLock
	subtitleSeq uint64

	// prepareSem bounds concurrently running background remuxes.
	// Keep-next-ready can now spawn prepares in the background while
	// the user watches; each remux is stream-copy video plus an AAC
	// encode, so unbounded concurrency would oversubscribe CPU/IO.
	// Foreground EnsureRemux calls (stream.mp4 on cache miss) do not
	// take a slot — a watching user never queues behind background
	// work. Nil (literal-constructed managers in tests) means
	// unbounded.
	prepareSem chan struct{}

	// trickSem bounds trickplay decode passes to 1-wide, separate
	// from prepareSem: a decode+scale pass is a different resource
	// profile from copy+AAC encodes and must never starve
	// segmenting. trickInflight single-flights per-name generation
	// (guarded by trickMu).
	trickSem      chan struct{}
	trickMu       sync.Mutex
	trickInflight map[string]struct{}

	// frameMu/frameInflight single-flight on-demand frame
	// extraction per destination file (see EnsureFrame).
	frameMu       sync.Mutex
	frameInflight map[string]chan struct{}

	// startPTS caches probed actual first-segment start times by
	// HLS name (guarded by mu); startPTSSources remembers each
	// name's source path so StatusForName can lazily re-probe.
	startPTS        map[string]float64
	startPTSSources map[string]string

	// segmentGrids caches per-source HLS segment boundaries
	// (seconds, ascending; see SegmentGrid) keyed by
	// path|mtimeNs|size (guarded by mu).
	segmentGrids map[string][]float64

	// serveTracks tracks, per HLS prepare name, the furthest
	// window position the client has actually been served and how
	// far the background encode has processed. When the encode is
	// more than aheadWindowSec ahead of the served position it is
	// SIGSTOP-paused (zero CPU) until serves catch up — the same
	// throttle model Jellyfin/Plex use, so pausing playback or
	// closing the tab stops burning CPU without killing the encode.
	serveMu     sync.Mutex
	serveTracks map[string]*serveTrack
}

type serveTrack struct {
	posSec       float64 // furthest served window position (seconds)
	processedSec float64 // furthest encoded window position (seconds)
	paused       bool
}

// aheadWindowSec is how far a background HLS encode may run ahead
// of the furthest served segment before it is paused.
const aheadWindowSec = 180.0

// maxConcurrentPrepares bounds simultaneous background remuxes.
const maxConcurrentPrepares = 2

func (m *Manager) acquirePrepareSlot(ctx context.Context) bool {
	if m.prepareSem == nil {
		return true
	}
	select {
	case m.prepareSem <- struct{}{}:
		return true
	case <-ctx.Done():
		return false
	}
}

func (m *Manager) releasePrepareSlot() {
	if m.prepareSem == nil {
		return
	}
	select {
	case <-m.prepareSem:
	default:
	}
}

type keyLock struct {
	mu   sync.Mutex
	refs int
}

// NewManager builds a manager, sweeping partials and expired files (startup).
func NewManager(opts Options) *Manager {
	envLookup := opts.EnvLookup
	cacheDir := opts.CacheDir
	if cacheDir == "" {
		cacheDir = filepath.Join("state", "stream-cache")
	}
	maxBytes := opts.MaxBytes
	if maxBytes <= 0 {
		if envCap := CapFromEnv(envLookup); envCap != nil {
			maxBytes = *envCap
		} else {
			maxBytes = MachineDefaultCap(cacheDir)
		}
	}
	maxAge := opts.MaxAgeSeconds
	if maxAge <= 0 {
		maxAge = AgeFromEnv(envLookup)
	}
	ctx, cancel := context.WithCancel(context.Background())
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}
	m := &Manager{
		CacheDir: cacheDir, MaxBytes: maxBytes, MaxAgeSeconds: maxAge,
		WatchedIDs: opts.WatchedIDs, toolOpts: opts.ToolOptions,
		now: nowFn, logger: logger, ctx: ctx, cancel: cancel,
		procs: map[string]Process{}, prepares: map[string]*prepareTask{},
		state: map[string]*PrepareState{}, byEpisode: map[int64]string{},
		activeKeys: map[string]int{}, keyLocks: map[string]*keyLock{},
		prepareSem: make(chan struct{}, maxConcurrentPrepares),
		trickSem:   make(chan struct{}, 1), trickInflight: map[string]struct{}{},
		frameInflight:   map[string]chan struct{}{},
		startPTS:        map[string]float64{},
		startPTSSources: map[string]string{},
		segmentGrids:    map[string][]float64{},
		serveTracks:     map[string]*serveTrack{},
	}
	m.sweepPartials()
	m.SweepExpired("")
	return m
}

func (m *Manager) log() *slog.Logger { return m.logger }

// ConfiguredTools resolves ffmpeg/ffprobe at call time (env honored per call).
func (m *Manager) FFmpeg() *string  { return FindTool("ffmpeg", m.toolOpts) }
func (m *Manager) FFprobe() *string { return FindTool("ffprobe", m.toolOpts) }

// ---- active-key refcounts --------------------------------------------------

func (m *Manager) MarkActive(name string) {
	m.activeMu.Lock()
	defer m.activeMu.Unlock()
	m.activeKeys[name]++
}

// UnmarkActive releases one reference; returns remaining count.
func (m *Manager) UnmarkActive(name string) int {
	m.activeMu.Lock()
	defer m.activeMu.Unlock()
	remaining := m.activeKeys[name] - 1
	if remaining > 0 {
		m.activeKeys[name] = remaining
		return remaining
	}
	delete(m.activeKeys, name)
	return 0
}

// NoteServed records that the client has now been served the
// window position posSec (seconds into the HLS window) of prepare
// name. Monotonic: re-serves never move the position backwards.
// Resumes a throttled (SIGSTOP-paused) encode once the served
// position is back within aheadWindowSec of the encoded edge.
func (m *Manager) NoteServed(name string, posSec float64) {
	m.serveMu.Lock()
	if m.serveTracks == nil {
		m.serveTracks = map[string]*serveTrack{}
	}
	tr := m.serveTracks[name]
	if tr == nil {
		tr = &serveTrack{}
		m.serveTracks[name] = tr
	}
	if posSec > tr.posSec {
		tr.posSec = posSec
	}
	shouldResume := tr.paused && tr.processedSec-tr.posSec <= aheadWindowSec
	if shouldResume {
		tr.paused = false
	}
	m.serveMu.Unlock()
	m.mu.Lock()
	proc := m.procs["hls:"+name]
	m.mu.Unlock()
	if shouldResume && proc != nil {
		_ = proc.Resume()
	}
}

// maybePauseAhead pauses the background encode for name when it has
// processed more than aheadWindowSec beyond the served position.
// Called from HLS progress callbacks; a no-op when pauses are
// unsupported (Windows) or no process is registered yet.
func (m *Manager) maybePauseAhead(name string, processedSec float64) {
	m.serveMu.Lock()
	if m.serveTracks == nil {
		m.serveTracks = map[string]*serveTrack{}
	}
	tr := m.serveTracks[name]
	if tr == nil {
		tr = &serveTrack{}
		m.serveTracks[name] = tr
	}
	if processedSec > tr.processedSec {
		tr.processedSec = processedSec
	}
	shouldPause := !tr.paused && tr.processedSec-tr.posSec > aheadWindowSec
	m.serveMu.Unlock()
	m.mu.Lock()
	proc := m.procs["hls:"+name]
	m.mu.Unlock()
	if shouldPause && proc != nil {
		if err := proc.Pause(); err == nil {
			m.serveMu.Lock()
			tr.paused = true
			m.serveMu.Unlock()
		}
	}
}

func (m *Manager) forgetServeTrack(name string) {
	m.serveMu.Lock()
	delete(m.serveTracks, name)
	m.serveMu.Unlock()
}

var segFileRe = regexp.MustCompile(`^seg-(\d+)\.m4s$`)

// segmentStartSeconds returns the window-relative start time (in
// seconds) of segment file within playlist data: the summed
// EXTINF durations of all preceding segments. ok=false when the
// file is not a media segment or the playlist lacks it.
func segmentStartSeconds(playlist []byte, file string) (float64, bool) {
	matches := segFileRe.FindStringSubmatch(file)
	if matches == nil {
		return 0, false
	}
	wantIdx, err := strconv.Atoi(matches[1])
	if err != nil {
		return 0, false
	}
	var pos float64
	idx := 0
	for _, line := range strings.Split(string(playlist), "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "#EXTINF:") {
			durStr := strings.TrimPrefix(line, "#EXTINF:")
			durStr = strings.SplitN(durStr, ",", 2)[0]
			dur, perr := strconv.ParseFloat(strings.TrimSpace(durStr), 64)
			if perr != nil {
				return 0, false
			}
			if idx == wantIdx {
				return pos, true
			}
			pos += dur
			idx++
		}
	}
	return 0, false
}

// NoteServedSegment records a segment serve: posSec is derived
// from the playlist cumulative durations so the throttle tracks
// the real playhead. Falls back to position 0 (seed-only) when the
// playlist cannot be parsed.
func (m *Manager) NoteServedSegment(name, playlistPath, file string) {
	pos := 0.0
	if data, err := os.ReadFile(playlistPath); err == nil {
		if start, ok := segmentStartSeconds(data, file); ok {
			pos = start
		}
	}
	m.NoteServed(name, pos)
}

func (m *Manager) isActive(name string) bool {
	m.activeMu.Lock()
	defer m.activeMu.Unlock()
	if m.activeKeys[name] > 0 {
		return true
	}
	if strings.HasSuffix(name, ".partial") {
		return m.activeKeys[strings.TrimSuffix(name, ".partial")] > 0
	}
	return false
}

// IsActive reports serve/remux protection for a cache file name.
func (m *Manager) IsActive(name string) bool { return m.isActive(name) }

// ---- housekeeping -----------------------------------------------------------

func (m *Manager) sweepPartials() {
	entries, err := os.ReadDir(m.CacheDir)
	if err != nil {
		return
	}
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".partial") {
			if err := os.Remove(filepath.Join(m.CacheDir, e.Name())); err != nil {
				m.log().Warn("could not sweep stale partial", "name", e.Name(), "error", err)
			}
		}
	}
}

// TouchFile refreshes mtime (LRU).
func TouchFile(path string) {
	now := time.Now()
	_ = os.Chtimes(path, now, now)
}

type cacheEntry struct {
	mtimeNs int64
	name    string
	path    string
	size    int64
	isDir   bool
}

func (m *Manager) mp4Entries() []cacheEntry {
	entries := []cacheEntry{}
	found, _ := filepath.Glob(filepath.Join(m.CacheDir, "*.mp4"))
	for _, p := range found {
		info, err := os.Stat(p)
		if err != nil {
			continue
		}
		entries = append(entries, cacheEntry{mtimeNs: info.ModTime().UnixNano(), name: filepath.Base(p), path: p, size: info.Size()})
	}
	return entries
}

func (m *Manager) cacheEntries() []cacheEntry {
	entries := m.mp4Entries()
	partials, _ := filepath.Glob(filepath.Join(m.CacheDir, "*.mp4.partial"))
	for _, p := range partials {
		info, err := os.Stat(p)
		if err != nil {
			continue
		}
		entries = append(entries, cacheEntry{mtimeNs: info.ModTime().UnixNano(), name: filepath.Base(p), path: p, size: info.Size()})
	}
	entries = append(entries, m.hlsEntries()...)
	entries = append(entries, m.trickplayEntries()...)
	entries = append(entries, m.framesEntries()...)
	entries = append(entries, m.subtitlesEntries()...)
	return entries
}

// hlsEntries lists HLS segment dirs under <CacheDir>/hls/. A dir's
// size is the sum of its files; recency is the latest file mtime in
// the dir (falling back to the dir mtime for an empty dir). The walk
// is recursive: rendition dirs nest per-audio subdirectories (v/,
// a<idx>/) whose files count exactly like flat segment files.
func (m *Manager) hlsEntries() []cacheEntry {
	entries := []cacheEntry{}
	found, _ := filepath.Glob(filepath.Join(m.CacheDir, "hls", "*.hls"))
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

// dirEntries lists entry dirs under <CacheDir>/<subdir>/ matching
// pattern (size = summed files, recency = latest file mtime, whole
// dir eviction) — shared by trickplay and frames caches.
func (m *Manager) dirEntries(subdir, pattern string) []cacheEntry {
	entries := []cacheEntry{}
	found, _ := filepath.Glob(filepath.Join(m.CacheDir, subdir, pattern))
	for _, p := range found {
		dirInfo, err := os.Stat(p)
		if err != nil || !dirInfo.IsDir() {
			continue
		}
		var totalSize, latestNs int64
		files, _ := os.ReadDir(p)
		for _, f := range files {
			if f.IsDir() {
				continue
			}
			info, err := f.Info()
			if err != nil {
				continue
			}
			totalSize += info.Size()
			if ns := info.ModTime().UnixNano(); ns > latestNs {
				latestNs = ns
			}
		}
		if latestNs == 0 {
			latestNs = dirInfo.ModTime().UnixNano()
		}
		entries = append(entries, cacheEntry{mtimeNs: latestNs, name: filepath.Base(p), path: p, size: totalSize, isDir: true})
	}
	return entries
}

func (m *Manager) trickplayEntries() []cacheEntry {
	return m.dirEntries("trickplay", "ep*")
}

func (m *Manager) framesEntries() []cacheEntry {
	return m.dirEntries("frames", "ep*")
}

func (m *Manager) subtitlesEntries() []cacheEntry {
	return m.dirEntries("subtitles", "ep*")
}

// removeCacheEntry deletes a cache entry: whole dirs for HLS, files otherwise.
func removeCacheEntry(e cacheEntry) error {
	if e.isDir {
		return os.RemoveAll(e.path)
	}
	return os.Remove(e.path)
}

func episodeIDFromName(name string) (int64, bool) {
	if !strings.HasPrefix(name, "ep") {
		return 0, false
	}
	tail := name[2:]
	if idx := strings.Index(tail, "-"); idx >= 0 {
		tail = tail[:idx]
	}
	n, err := strconv.ParseInt(tail, 10, 64)
	if err != nil {
		return 0, false
	}
	return n, true
}

// SweepExpired deletes unused cache files older than MaxAgeSeconds.
func (m *Manager) SweepExpired(keepName string) int {
	if m.MaxAgeSeconds <= 0 {
		return 0
	}
	cutoff := m.now().UnixNano() - m.MaxAgeSeconds*1_000_000_000
	removed := 0
	sweepEntries := append(append(m.mp4Entries(), m.hlsEntries()...), m.trickplayEntries()...)
	sweepEntries = append(sweepEntries, m.framesEntries()...)
	sweepEntries = append(sweepEntries, m.subtitlesEntries()...)
	for _, e := range sweepEntries {
		if e.mtimeNs >= cutoff || e.name == keepName || m.isActive(e.name) || m.recentlyServed(e.mtimeNs) {
			continue
		}
		if err := removeCacheEntry(e); err != nil {
			m.log().Warn("could not sweep expired cache file", "name", e.name, "error", err)
			continue
		}
		removed++
		m.forgetPrepare(e.name)
	}
	return removed
}

// servedGraceNs is the post-serve lease window: an entry served
// (playlist/segment/file handlers touch it) within this window is
// treated as in-use playback and is exempt from cap eviction and
// expiry sweeps, even between individual HTTP requests when the
// per-request MarkActive refcount has dropped to zero. Handlers
// touch the entry on every serve, so an actively watched dir keeps
// renewing its lease; a paused player resumes within the window in
// normal use. Entries older than the grace by mtime are evictable
// as before (LRU order unchanged).
const servedGraceNs = int64(10 * time.Minute)

func (m *Manager) recentlyServed(mtimeNs int64) bool {
	return m.now().UnixNano()-mtimeNs < servedGraceNs
}

// EnforceCap sweeps expired then evicts watched-first, then LRU.
func (m *Manager) EnforceCap(keepName string, watchedIDs []int64) {
	m.SweepExpired(keepName)
	entries := m.cacheEntries()
	var total int64
	for _, e := range entries {
		total += e.size
	}
	if total <= m.MaxBytes {
		return
	}
	watched := map[int64]bool{}
	for _, id := range watchedIDs {
		watched[id] = true
	}
	sorted := append([]cacheEntry{}, entries...)
	sort.SliceStable(sorted, func(i, j int) bool {
		wi := victimWatched(sorted[i], watched)
		wj := victimWatched(sorted[j], watched)
		if wi != wj {
			return wi
		}
		return sorted[i].mtimeNs < sorted[j].mtimeNs
	})
	for _, e := range sorted {
		if total <= m.MaxBytes {
			break
		}
		if e.name == keepName || m.isActive(e.name) || m.recentlyServed(e.mtimeNs) {
			continue
		}
		if err := removeCacheEntry(e); err != nil {
			m.log().Warn("could not evict cache file", "name", e.name, "error", err)
			continue
		}
		total -= e.size
		m.forgetPrepare(e.name)
	}
}

func victimWatched(e cacheEntry, watched map[int64]bool) bool {
	id, ok := episodeIDFromName(e.name)
	return ok && watched[id]
}

// PurgeEpisode deletes cache files for one episode, including any
// HLS segment dirs for the episode.
func (m *Manager) PurgeEpisode(episodeID int64) int {
	found, _ := filepath.Glob(filepath.Join(m.CacheDir, fmt.Sprintf("ep%d-*", episodeID)))
	removed := 0
	for _, p := range found {
		info, err := os.Stat(p)
		if err != nil || info.IsDir() || m.isActive(filepath.Base(p)) {
			continue
		}
		if err := os.Remove(p); err == nil {
			removed++
			m.forgetPrepare(filepath.Base(p))
		} else {
			m.log().Warn("could not purge cache file", "name", filepath.Base(p), "error", err)
		}
	}
	hlsFound, _ := filepath.Glob(filepath.Join(m.CacheDir, "hls", fmt.Sprintf("ep%d-*.hls", episodeID)))
	for _, p := range hlsFound {
		base := filepath.Base(p)
		if m.isActive(base) {
			continue
		}
		if err := os.RemoveAll(p); err == nil {
			removed++
			m.forgetPrepare(base)
		} else {
			m.log().Warn("could not purge HLS dir", "name", base, "error", err)
		}
	}
	trickFound, _ := filepath.Glob(filepath.Join(m.CacheDir, "trickplay", fmt.Sprintf("ep%d-*", episodeID)))
	for _, p := range trickFound {
		base := filepath.Base(p)
		if m.isActive(base) {
			continue
		}
		if err := os.RemoveAll(p); err == nil {
			removed++
			m.forgetPrepare(base)
		} else {
			m.log().Warn("could not purge trickplay dir", "name", base, "error", err)
		}
	}
	frameFound, _ := filepath.Glob(filepath.Join(m.CacheDir, "frames", fmt.Sprintf("ep%d-*", episodeID)))
	for _, p := range frameFound {
		base := filepath.Base(p)
		if m.isActive(base) {
			continue
		}
		if err := os.RemoveAll(p); err == nil {
			removed++
			m.forgetPrepare(base)
		} else {
			m.log().Warn("could not purge frames dir", "name", base, "error", err)
		}
	}
	return removed
}

// PurgeAll purges episodes, or everything when ids is nil.
func (m *Manager) PurgeAll(episodeIDs []int64) int {
	if episodeIDs == nil {
		entries, err := os.ReadDir(m.CacheDir)
		if err != nil {
			return 0
		}
		removed := 0
		for _, e := range entries {
			if (e.Name() == "hls" || e.Name() == "trickplay" || e.Name() == "frames") && e.IsDir() {
				// HLS/trickplay dirs live one level down; purge each
				// non-active entry dir, then the (now empty) root.
				root := filepath.Join(m.CacheDir, e.Name())
				subs, _ := os.ReadDir(root)
				for _, sub := range subs {
					if m.isActive(sub.Name()) {
						continue
					}
					p := filepath.Join(root, sub.Name())
					var err error
					if sub.IsDir() {
						err = os.RemoveAll(p)
					} else {
						err = os.Remove(p)
					}
					if err == nil {
						removed++
						m.forgetPrepare(sub.Name())
					}
				}
				_ = os.Remove(root)
				continue
			}
			if e.IsDir() || m.isActive(e.Name()) {
				continue
			}
			if err := os.Remove(filepath.Join(m.CacheDir, e.Name())); err == nil {
				removed++
				m.forgetPrepare(e.Name())
			}
		}
		return removed
	}
	removed := 0
	seen := map[int64]bool{}
	for _, id := range episodeIDs {
		if !seen[id] {
			seen[id] = true
			removed += m.PurgeEpisode(id)
		}
	}
	return removed
}

// Usage returns (current cache bytes incl. partials, cap).
func (m *Manager) Usage() (int64, int64) {
	var total int64
	for _, e := range m.cacheEntries() {
		total += e.size
	}
	return total, m.MaxBytes
}

func (m *Manager) forgetPrepare(name string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, key := range []string{name, strings.TrimSuffix(name, ".partial")} {
		delete(m.state, key)
	}
	for ep, n := range m.byEpisode {
		if n == name || n == strings.TrimSuffix(name, ".partial") {
			delete(m.byEpisode, ep)
		}
	}
	m.serveMu.Lock()
	delete(m.serveTracks, name)
	m.serveMu.Unlock()
}

// ---- child registry -----------------------------------------------------------

func (m *Manager) registerToken(token string, proc Process) {
	m.mu.Lock()
	prev := m.procs[token]
	m.procs[token] = proc
	m.mu.Unlock()
	if prev != nil && prev != proc {
		terminateProc(prev)
	}
}

// RegisterRemux registers a remux child keyed by cache name when known.
func (m *Manager) RegisterRemux(episodeID int64, proc Process, cacheName string) {
	token := fmt.Sprintf("remux:%d", episodeID)
	if cacheName != "" {
		token = "remux:" + cacheName
	}
	m.registerToken(token, proc)
}

// RegisterChild registers a uniquely-tokened child (subtitles).
func (m *Manager) RegisterChild(token string, proc Process) {
	m.registerToken(token, proc)
}

func (m *Manager) retireToken(token string, proc Process) {
	m.mu.Lock()
	if cur, ok := m.procs[token]; ok && cur == proc {
		delete(m.procs, token)
	}
	m.mu.Unlock()
	terminateProc(proc)
}

// RetireChild unregisters and terminates a child on every path.
func (m *Manager) RetireChild(token string, proc Process) { m.retireToken(token, proc) }

// Retire unregisters and terminates a remux child.
func (m *Manager) Retire(episodeID int64, proc Process, cacheName string) {
	token := fmt.Sprintf("remux:%d", episodeID)
	if cacheName != "" {
		token = "remux:" + cacheName
	}
	m.retireToken(token, proc)
}

// TerminateRemux terminates a registered remux child.
func (m *Manager) TerminateRemux(episodeID int64, cacheName string) {
	token := fmt.Sprintf("remux:%d", episodeID)
	if cacheName != "" {
		token = "remux:" + cacheName
	}
	m.mu.Lock()
	proc := m.procs[token]
	delete(m.procs, token)
	m.mu.Unlock()
	terminateProc(proc)
}

// Shutdown cancels prepares and terminates all children.
func (m *Manager) Shutdown(ctx context.Context) {
	m.cancel()
	m.mu.Lock()
	tasks := make([]*prepareTask, 0, len(m.prepares))
	for _, t := range m.prepares {
		tasks = append(tasks, t)
	}
	procs := make([]Process, 0, len(m.procs))
	for _, p := range m.procs {
		procs = append(procs, p)
	}
	m.procs = map[string]Process{}
	m.mu.Unlock()
	for _, t := range tasks {
		select {
		case <-t.done:
		case <-ctx.Done():
		}
	}
	for _, p := range procs {
		terminateProc(p)
	}
}

// CacheName mirrors _cache_name.
func CacheName(episodeID int64, audioIndex *int64, modTimeNs int64, size int64) string {
	audioKey := "none"
	if audioIndex != nil {
		audioKey = strconv.FormatInt(*audioIndex, 10)
	}
	return fmt.Sprintf("ep%d-a%s-%d-%d.mp4", episodeID, audioKey, modTimeNs, size)
}

func (m *Manager) acquireKeyLock(name string) *keyLock {
	m.keyLocksMu.Lock()
	defer m.keyLocksMu.Unlock()
	kl, ok := m.keyLocks[name]
	if !ok {
		kl = &keyLock{}
		m.keyLocks[name] = kl
	}
	kl.refs++
	return kl
}

func (m *Manager) releaseKeyLock(name string, kl *keyLock) {
	kl.mu.Unlock()
	m.keyLocksMu.Lock()
	defer m.keyLocksMu.Unlock()
	kl.refs--
	if kl.refs <= 0 {
		delete(m.keyLocks, name)
	}
}

// EnsureRemux returns the final cache path, remuxing on miss.
func (m *Manager) EnsureRemux(ctx context.Context, episodeID int64, audioIndex *int64, sourcePath, ffmpeg string, onProgress func(float64)) (string, error) {
	info, err := os.Stat(sourcePath)
	if err != nil {
		return "", httpError(404, "Downloaded file not found on disk")
	}
	name := CacheName(episodeID, audioIndex, info.ModTime().UnixNano(), info.Size())
	final := filepath.Join(m.CacheDir, name)
	if st, err := os.Stat(final); err == nil && st.Size() > 0 {
		TouchFile(final)
		return final, nil
	}
	kl := m.acquireKeyLock(name)
	kl.mu.Lock()
	defer m.releaseKeyLock(name, kl)
	if st, err := os.Stat(final); err == nil && st.Size() > 0 {
		TouchFile(final)
		return final, nil
	}
	if err := os.MkdirAll(m.CacheDir, 0o755); err != nil {
		return "", httpError(503, "Could not remux media file")
	}
	m.MarkActive(name)
	defer m.UnmarkActive(name)
	return m.remuxLocked(ctx, episodeID, audioIndex, sourcePath, ffmpeg, name, final, onProgress)
}

func (m *Manager) evictOtherEpisodeRemuxes(episodeID int64, keepName string) {
	found, _ := filepath.Glob(filepath.Join(m.CacheDir, fmt.Sprintf("ep%d-*.mp4", episodeID)))
	for _, p := range found {
		base := filepath.Base(p)
		if base == keepName || m.isActive(base) {
			continue
		}
		if err := os.Remove(p); err != nil {
			m.log().Warn("could not evict stale remux", "name", base, "error", err)
		} else {
			m.forgetPrepare(base)
		}
	}
}

func (m *Manager) remuxLocked(ctx context.Context, episodeID int64, audioIndex *int64, sourcePath, ffmpeg, name, final string, onProgress func(float64)) (string, error) {
	m.evictOtherEpisodeRemuxes(episodeID, name)
	partial := final + ".partial"
	// Free-space preflight (507): output is roughly the source size.
	if info, err := os.Stat(sourcePath); err == nil {
		if free, ferr := downloads.FreeBytesForPath(downloads.ExistingAncestorPath(m.CacheDir)); ferr == nil {
			if free < info.Size()+256*1024*1024 {
				return "", httpError(507, "Not enough free disk space to prepare this file for browser playback")
			}
		}
	}
	cmd := []string{ffmpeg, "-y", "-i", sourcePath, "-map", "0:v:0"}
	if audioIndex != nil {
		cmd = append(cmd, "-map", fmt.Sprintf("0:%d", *audioIndex), "-c:a", "aac", "-b:a", "160k", "-threads", "2")
	} else {
		cmd = append(cmd, "-an")
	}
	if onProgress != nil {
		cmd = append(cmd, "-progress", "pipe:2")
	}
	cmd = append(cmd, "-c:v", "copy", "-movflags", "+faststart", "-f", "mp4", partial)
	rc, err := m.execRemux(ctx, cmd, episodeID, name, onProgress)
	if err != nil {
		_ = os.Remove(partial)
		return "", httpError(503, "Could not remux media file")
	}
	st, statErr := os.Stat(partial)
	if rc != 0 || statErr != nil || st.Size() == 0 {
		_ = os.Remove(partial)
		return "", httpError(503, "Could not remux media file")
	}
	if err := os.Rename(partial, final); err != nil {
		_ = os.Remove(partial)
		return "", httpError(503, "Could not remux media file")
	}
	var watched []int64
	if m.WatchedIDs != nil {
		watched = m.WatchedIDs()
	}
	m.EnforceCap(name, watched)
	return final, nil
}

// execRemux runs one ffmpeg command; registers the child for termination
// on replace/shutdown and pumps -progress stderr when requested.
func (m *Manager) execRemux(ctx context.Context, argv []string, episodeID int64, cacheName string, onProgress func(float64)) (int, error) {
	return m.execFFmpeg(ctx, argv, "remux:"+cacheName, onProgress)
}

// execFFmpeg runs one ffmpeg command under token (for termination
// registry) and pumps -progress stderr when requested.
func (m *Manager) execFFmpeg(ctx context.Context, argv []string, token string, onProgress func(float64)) (int, error) {
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	stderrPipe, err := cmd.StderrPipe()
	if err != nil {
		return -1, err
	}
	cmd.Stdout = nil
	if err := cmd.Start(); err != nil {
		return -1, err
	}
	proc := &execChild{cmd: cmd, done: make(chan struct{})}
	m.registerToken(token, proc)
	defer m.retireToken(token, proc)

	pumpDone := make(chan struct{})
	go func() {
		defer close(pumpDone)
		if onProgress == nil {
			_, _ = io.Copy(io.Discard, stderrPipe)
			return
		}
		scanner := bufio.NewScanner(stderrPipe)
		for scanner.Scan() {
			if secs, ok := ProgressSecondsFromLine(scanner.Text()); ok {
				onProgress(secs)
			}
		}
	}()
	waitErr := proc.Wait()
	<-pumpDone
	if waitErr != nil {
		// exec.ExitError is a non-zero exit, not a spawn failure; the
		// Python path surfaces it via returncode. Distinguish by type.
		var exitErr *exec.ExitError
		if errorsAsExit(waitErr, &exitErr) {
			return exitErr.ExitCode(), nil
		}
		return -1, waitErr
	}
	return proc.cmd.ProcessState.ExitCode(), nil
}

func errorsAsExit(err error, target **exec.ExitError) bool {
	for err != nil {
		if v, ok := err.(*exec.ExitError); ok {
			*target = v
			return true
		}
		type unwrapper interface{ Unwrap() error }
		u, ok := err.(unwrapper)
		if !ok {
			return false
		}
		err = u.Unwrap()
	}
	return false
}

// ProgressSecondsFromLine parses ffmpeg -progress out_time_ms (microseconds).
func ProgressSecondsFromLine(line string) (float64, bool) {
	if !strings.HasPrefix(line, "out_time_ms=") {
		return 0, false
	}
	v, err := strconv.ParseInt(strings.TrimSpace(line[len("out_time_ms="):]), 10, 64)
	if err != nil {
		return 0, false
	}
	return float64(v) / 1_000_000, true
}

// ---- background prepare ------------------------------------------------------

func (m *Manager) setState(name string, st *PrepareState) {
	m.mu.Lock()
	defer m.mu.Unlock()
	// StartPTS is sticky: progress/terminal overwrites must not drop
	// an already-probed actual start.
	if st.StartPTS == nil {
		if cur, ok := m.state[name]; ok && cur != nil {
			st.StartPTS = cur.StartPTS
		}
	}
	m.state[name] = st
}

// claimPrepare atomically registers a fresh prepare task for name
// when no live task owns it. Exactly one concurrent caller claims
// (claimed=true, running state set under the same lock); callers
// that lose the race get the live task back with claimed=false and
// must not touch the output dir. Settled or cancelling tasks are
// awaited outside the lock, identity-deleted, and the claim loops.
func (m *Manager) claimPrepare(name string) (*prepareTask, context.Context, bool) {
	for {
		m.mu.Lock()
		existing := m.prepares[name]
		if existing == nil {
			ctx, cancel := context.WithCancel(m.ctx)
			task := &prepareTask{cancel: cancel, done: make(chan struct{})}
			m.prepares[name] = task
			m.state[name] = &PrepareState{State: "running", Percent: float64Ptr(0)}
			m.mu.Unlock()
			return task, ctx, true
		}
		m.mu.Unlock()
		select {
		case <-existing.done:
			// Settled: fall through to identity-checked delete + reclaim.
		default:
			if !existing.cancelling.Load() {
				return existing, nil, false
			}
			// Cancel in flight: await settlement outside the lock.
			<-existing.done
		}
		m.mu.Lock()
		if cur, ok := m.prepares[name]; ok && cur == existing {
			delete(m.prepares, name)
		}
		m.mu.Unlock()
	}
}

// failClaimedPrepare settles a claimed task whose setup failed
// before its goroutine spawned: identity-checked unregister, error
// state, cancel, and done closure so claim waiters wake and can
// re-claim.
func (m *Manager) failClaimedPrepare(task *prepareTask, name string) {
	msg := "Could not prepare this file for browser playback"
	m.mu.Lock()
	if cur, ok := m.prepares[name]; ok && cur == task {
		delete(m.prepares, name)
	}
	m.state[name] = &PrepareState{State: "error", Error: &msg}
	m.mu.Unlock()
	task.cancel()
	close(task.done)
}

// StartPrepare starts (or reuses) a background remux and returns its name.
func (m *Manager) StartPrepare(episodeID int64, audioIndex *int64, sourcePath, ffmpeg string, durationSeconds float64) (string, error) {
	info, err := os.Stat(sourcePath)
	if err != nil {
		return "", httpError(404, "Downloaded file not found on disk")
	}
	name := CacheName(episodeID, audioIndex, info.ModTime().UnixNano(), info.Size())
	final := filepath.Join(m.CacheDir, name)
	m.mu.Lock()
	m.byEpisode[episodeID] = name
	m.mu.Unlock()
	if st, err := os.Stat(final); err == nil && st.Size() > 0 {
		TouchFile(final)
		m.setState(name, &PrepareState{State: "done", Percent: float64Ptr(100), ETASeconds: int64Ptr(0)})
		return name, nil
	}
	task, taskCtx, claimed := m.claimPrepare(name)
	if !claimed {
		return name, nil
	}
	go m.runPrepare(taskCtx, task, name, episodeID, audioIndex, sourcePath, ffmpeg, durationSeconds)
	return name, nil
}

func float64Ptr(f float64) *float64 { return &f }
func int64Ptr(n int64) *int64       { return &n }

// progressReporter builds the -progress callback that mirrors processed
// seconds into PrepareState (percent/ETA) for the given prepare name.
func (m *Manager) progressReporter(name string, durationSeconds float64) func(float64) {
	var startedAt *time.Time
	return func(processed float64) {
		m.mu.Lock()
		_, known := m.state[name]
		m.mu.Unlock()
		if !known {
			return
		}
		now := m.now()
		if startedAt == nil {
			t := now
			startedAt = &t
		}
		if durationSeconds <= 0 || math.IsNaN(durationSeconds) || math.IsInf(durationSeconds, 0) ||
			math.IsNaN(processed) || math.IsInf(processed, 0) {
			m.setState(name, &PrepareState{State: "running"})
			return
		}
		percent := processed / durationSeconds * 100
		if percent > 100 {
			percent = 100
		}
		if percent < 0 {
			percent = 0
		}
		rounded := math.Round(percent*10) / 10
		var eta *int64
		if percent > 0 {
			elapsed := now.Sub(*startedAt).Seconds()
			if elapsed < 0.001 {
				elapsed = 0.001
			}
			e := int64(elapsed * (100 - percent) / percent)
			eta = &e
		}
		m.setState(name, &PrepareState{State: "running", Percent: &rounded, ETASeconds: eta})
	}
}

func (m *Manager) runPrepare(ctx context.Context, task *prepareTask, name string, episodeID int64, audioIndex *int64, sourcePath, ffmpeg string, durationSeconds float64) {
	if !m.acquirePrepareSlot(ctx) {
		m.setState(name, &PrepareState{State: "cancelled"})
		m.mu.Lock()
		if cur, ok := m.prepares[name]; ok && cur == task {
			delete(m.prepares, name)
		}
		m.mu.Unlock()
		close(task.done)
		return
	}
	defer m.releasePrepareSlot()
	defer func() {
		m.mu.Lock()
		if cur, ok := m.prepares[name]; ok && cur == task {
			delete(m.prepares, name)
		}
		m.mu.Unlock()
		m.forgetServeTrack(name)
		close(task.done)
	}()
	onProgress := m.progressReporter(name, durationSeconds)
	_, err := m.EnsureRemux(ctx, episodeID, audioIndex, sourcePath, ffmpeg, onProgress)
	if err != nil {
		if ctx.Err() != nil {
			m.setState(name, &PrepareState{State: "cancelled"})
			return
		}
		var herr *Error
		if errorsAsStreaming(err, &herr) {
			m.setState(name, &PrepareState{State: "error", Error: &herr.Detail})
			return
		}
		m.log().Warn("background prepare failed", "name", name, "error", err)
		msg := "Could not prepare this file for browser playback"
		m.setState(name, &PrepareState{State: "error", Error: &msg})
		return
	}
	m.setState(name, &PrepareState{State: "done", Percent: float64Ptr(100), ETASeconds: int64Ptr(0)})
}

// ---- HLS segmented prepare ---------------------------------------------------

// QuantizeBucket floors a start offset to its 300s bucket. Negative
// or zero offsets are bucket 0 (the sequential-from-start entry).
func QuantizeBucket(start int64) int64 {
	if start <= 0 {
		return 0
	}
	return (start / 300) * 300
}

// HLSName derives the HLS prepare/cache key from the remux cache name
// by swapping the .mp4 suffix for .hls, so one episode/audio/source
// has one key per format and both share the ep<id>-a<idx>-<mtime>-<size>
// identity (source changes re-key both). A start bucket > 0 (already
// quantised by callers; floored defensively here) inserts "@<bucket>"
// before ".hls" so each seek window is a separate cache entry.
func HLSName(episodeID int64, audioIndex *int64, modTimeNs int64, size int64, bucket int64) string {
	base := strings.TrimSuffix(CacheName(episodeID, audioIndex, modTimeNs, size), ".mp4")
	if b := QuantizeBucket(bucket); b > 0 {
		return fmt.Sprintf("%s@%d.hls", base, b)
	}
	return base + ".hls"
}

func (m *Manager) hlsDir(name string) string {
	return filepath.Join(m.CacheDir, "hls", name)
}

// HLSLayout resolves the HLS name + segment dir for a source file
// and start bucket (404 when the source is missing, mirroring
// EnsureRemux). The bucket is floored to 300s boundaries.
func (m *Manager) HLSLayout(episodeID int64, audioIndex *int64, sourcePath string, bucket int64) (string, string, error) {
	info, err := os.Stat(sourcePath)
	if err != nil {
		return "", "", httpError(404, "Downloaded file not found on disk")
	}
	name := HLSName(episodeID, audioIndex, info.ModTime().UnixNano(), info.Size(), bucket)
	return name, m.hlsDir(name), nil
}

// playlistComplete reports whether an HLS playlist file is finalized
// (carries #EXT-X-ENDLIST). Playlists are small; a whole-file scan is fine.
func playlistComplete(playlistPath string) bool {
	data, err := os.ReadFile(playlistPath)
	if err != nil {
		return false
	}
	return strings.Contains(string(data), "#EXT-X-ENDLIST")
}

func (m *Manager) ffprobePath() string {
	if fp := m.FFprobe(); fp != nil {
		return *fp
	}
	return ""
}

// segmentGridIntervalSec is the minimum segment length when
// deriving HLS segment boundaries from source keyframes.
const segmentGridIntervalSec = 4.0

// segmentBoundaries derives segment start times from sorted video
// keyframe PTS values: the first keyframe (clamped ≥0), then the
// first keyframe at least segmentGridIntervalSec after the
// previous boundary. Deterministic from the source alone, so
// segment numbering is stable across sessions and restarts.
func segmentBoundaries(keyframes []float64) []float64 {
	if len(keyframes) == 0 {
		return []float64{0}
	}
	bounds := []float64{math.Max(0, keyframes[0])}
	for _, t := range keyframes[1:] {
		if t >= bounds[len(bounds)-1]+segmentGridIntervalSec {
			bounds = append(bounds, t)
		}
	}
	return bounds
}

// probeKeyframeTimes scans source video packets and returns every
// keyframe PTS (seconds, ascending as demuxed).
func probeKeyframeTimes(ffprobe, sourcePath string) ([]float64, error) {
	probeCtx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	out, err := exec.CommandContext(probeCtx, ffprobe, "-v", "error",
		"-select_streams", "v:0", "-show_packets",
		"-show_entries", "packet=pts_time,flags", "-of", "csv=p=0",
		sourcePath).Output()
	if err != nil {
		return nil, err
	}
	var times []float64
	for _, line := range strings.Split(string(out), "\n") {
		parts := strings.Split(line, ",")
		if len(parts) != 2 || !strings.HasPrefix(parts[1], "K") {
			continue
		}
		if pts, perr := strconv.ParseFloat(strings.TrimSpace(parts[0]), 64); perr == nil {
			times = append(times, pts)
		}
	}
	return times, nil
}

// SegmentGrid returns the cached segment boundary start times for
// a source file (see segmentBoundaries), probing ffprobe on first
// use. The cache key includes mtime+size so a replaced file
// re-derives its grid. Errors mirror probe failures (502-ish
// caller mapping is left to handlers); an empty keyframe list
// yields the single-boundary grid [0].
func (m *Manager) SegmentGrid(sourcePath string) ([]float64, error) {
	info, err := os.Stat(sourcePath)
	if err != nil {
		return nil, err
	}
	key := fmt.Sprintf("%s|%d|%d", sourcePath, info.ModTime().UnixNano(), info.Size())
	m.mu.Lock()
	if grid, ok := m.segmentGrids[key]; ok {
		m.mu.Unlock()
		return grid, nil
	}
	m.mu.Unlock()
	ffprobe := m.ffprobePath()
	if ffprobe == "" {
		return nil, httpError(503, "ffprobe is not available on this host")
	}
	times, err := probeKeyframeTimes(ffprobe, sourcePath)
	if err != nil {
		return nil, err
	}
	grid := segmentBoundaries(times)
	m.mu.Lock()
	if m.segmentGrids == nil {
		m.segmentGrids = map[string][]float64{}
	}
	m.segmentGrids[key] = grid
	m.mu.Unlock()
	return grid, nil
}

// actualStartPTS resolves the actual media start (seconds) of the
// first segment for a bucket: segmenting input-seeks to the bucket
// and lands on the source video KEYFRAME at-or-before it, so the
// actual start is that keyframe's PTS in the SOURCE (not the
// playlist, whose start_time is window-relative ~0). Probes source
// packets in [bucket-120, bucket+1] via ffprobe -read_intervals
// ("lo%hi"), widening once to [bucket-600, bucket+1] when no
// keyframe is found. Cached per HLS name. Returns false on any
// probe failure or when no keyframe exists in either window.
func (m *Manager) actualStartPTS(name, sourcePath string, bucket int64, ffprobe string) (float64, bool) {
	m.mu.Lock()
	if v, ok := m.startPTS[name]; ok {
		m.mu.Unlock()
		return v, true
	}
	m.mu.Unlock()
	if ffprobe == "" {
		return 0, false
	}
	// Callers pass the already-quantised bucket (HLSLayout/StartHLSPrepare
	// floor via QuantizeBucket); use it as-is.
	for _, lo := range []int64{maxInt64(0, bucket-120), maxInt64(0, bucket-600)} {
		if pts, ok := probeKeyframeAtOrBefore(ffprobe, sourcePath, lo, bucket); ok {
			m.mu.Lock()
			if m.startPTS == nil {
				m.startPTS = map[string]float64{}
			}
			m.startPTS[name] = pts
			m.mu.Unlock()
			return pts, true
		}
	}
	return 0, false
}

func maxInt64(a, b int64) int64 {
	if a > b {
		return a
	}
	return b
}

// probeKeyframeAtOrBefore scans source packets in [lo, bucket+1]
// and returns the largest keyframe pts_time <= bucket.
func probeKeyframeAtOrBefore(ffprobe, sourcePath string, lo, bucket int64) (float64, bool) {
	interval := fmt.Sprintf("%d%%%d", lo, bucket+1)
	probeCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(probeCtx, ffprobe, "-v", "error",
		"-select_streams", "v:0", "-show_packets",
		"-show_entries", "packet=pts_time,flags", "-of", "csv=p=0",
		"-read_intervals", interval, sourcePath).Output()
	if err != nil {
		return 0, false
	}
	best := -1.0
	found := false
	for _, line := range strings.Split(string(out), "\n") {
		parts := strings.Split(line, ",")
		if len(parts) != 2 {
			continue
		}
		if !strings.HasPrefix(parts[1], "K") {
			continue
		}
		pts, err := strconv.ParseFloat(strings.TrimSpace(parts[0]), 64)
		if err != nil || pts > float64(bucket) {
			continue
		}
		if !found || pts > best {
			best = pts
			found = true
		}
	}
	return best, found
}

// StartPTSFor resolves the actual first-segment start for an
// episode/audio/bucket by probing the source keyframe at-or-before
// the bucket (cached per HLS name).
func (m *Manager) StartPTSFor(episodeID int64, audioIndex *int64, sourcePath string, bucket int64) (float64, bool) {
	name, _, err := m.HLSLayout(episodeID, audioIndex, sourcePath, bucket)
	if err != nil {
		return 0, false
	}
	return m.actualStartPTS(name, sourcePath, bucket, m.ffprobePath())
}

func (m *Manager) noteStartPTSSource(name, sourcePath string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.startPTSSources == nil {
		m.startPTSSources = map[string]string{}
	}
	m.startPTSSources[name] = sourcePath
}

func (m *Manager) startPTSSource(name string) (string, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	src, ok := m.startPTSSources[name]
	return src, ok
}

// bucketFromHLSName extracts the @bucket infix from an HLS name
// (0 when absent).
func bucketFromHLSName(name string) int64 {
	stem := strings.TrimSuffix(name, ".hls")
	idx := strings.LastIndex(stem, "@")
	if idx < 0 {
		return 0
	}
	n, err := strconv.ParseInt(stem[idx+1:], 10, 64)
	if err != nil || n < 0 {
		return 0
	}
	return n
}

func (m *Manager) setStartPTS(name string, pts float64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	v := pts
	if cur, ok := m.state[name]; ok && cur != nil {
		cur.StartPTS = &v
	} else {
		m.state[name] = &PrepareState{State: "running", StartPTS: &v}
	}
}

// StartHLSPrepare starts (or reuses) background HLS segmenting for a
// start bucket (already quantised by the caller; floored defensively)
// and returns the HLS prepare name. Lifecycle mirrors StartPrepare: a
// finalized playlist (ENDLIST) is a fast-path done, a running task is
// reused, and a settled non-done task (error/cancelled/incomplete)
// restarts with the segment dir cleaned first. Tasks are registered
// in m.prepares keyed by the HLS name and bounded by prepareSem.
func (m *Manager) StartHLSPrepare(episodeID int64, audioIndex *int64, sourcePath, ffmpeg string, durationSeconds float64, bucket int64) (string, error) {
	bucket = QuantizeBucket(bucket)
	name, dir, err := m.HLSLayout(episodeID, audioIndex, sourcePath, bucket)
	if err != nil {
		return "", err
	}
	playlist := filepath.Join(dir, "index.m3u8")
	if playlistComplete(playlist) {
		TouchFile(playlist)
		m.setState(name, &PrepareState{State: "done", Percent: float64Ptr(100), ETASeconds: int64Ptr(0)})
		m.noteStartPTSSource(name, sourcePath)
		if pts, ok := m.actualStartPTS(name, sourcePath, bucket, m.ffprobePath()); ok {
			m.setStartPTS(name, pts)
		}
		return name, nil
	}
	// Atomically claim the registry slot: only the claimer cleans
	// the dir and spawns ffmpeg, so concurrent callers can neither
	// double-spawn nor RemoveAll a live task's segment dir.
	task, taskCtx, claimed := m.claimPrepare(name)
	if !claimed {
		return name, nil
	}
	// Under the won claim: resume partial output from a previous
	// settled attempt when its playlist parses and its segments
	// are intact (append_list continuation); otherwise clear it
	// and segment fresh.
	resumeCount, resumeOffsetSec, resumeComplete, resumable := parsePartialPlaylist(dir)
	if resumable && resumeComplete {
		// Finished between the fast-path check and the claim.
		m.mu.Lock()
		if cur, ok := m.prepares[name]; ok && cur == task {
			delete(m.prepares, name)
		}
		m.state[name] = &PrepareState{State: "done", Percent: float64Ptr(100), ETASeconds: int64Ptr(0)}
		m.mu.Unlock()
		task.cancel()
		close(task.done)
		m.noteStartPTSSource(name, sourcePath)
		if pts, ok := m.actualStartPTS(name, sourcePath, bucket, m.ffprobePath()); ok {
			m.setStartPTS(name, pts)
		}
		return name, nil
	}
	if !resumable {
		if err := os.RemoveAll(dir); err != nil {
			m.failClaimedPrepare(task, name)
			return "", httpError(503, "Could not prepare this file for browser playback")
		}
		resumeCount, resumeOffsetSec = 0, 0
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		m.failClaimedPrepare(task, name)
		return "", httpError(503, "Could not prepare this file for browser playback")
	}
	m.NoteServed(name, 0)
	go m.runHLSPrepare(taskCtx, task, name, episodeID, audioIndex, sourcePath, ffmpeg, durationSeconds, bucket, resumeCount, resumeOffsetSec)
	// Probe the source keyframe synchronously (independent of
	// ffmpeg progress) and stamp StartPTS so this response carries
	// the actual first-segment start when probing succeeds.
	m.noteStartPTSSource(name, sourcePath)
	if pts, ok := m.actualStartPTS(name, sourcePath, bucket, m.ffprobePath()); ok {
		m.setStartPTS(name, pts)
	}
	return name, nil
}

func (m *Manager) runHLSPrepare(ctx context.Context, task *prepareTask, name string, episodeID int64, audioIndex *int64, sourcePath, ffmpeg string, durationSeconds float64, bucket int64, resumeCount int, resumeOffsetSec float64) {
	if !m.acquirePrepareSlot(ctx) {
		m.setState(name, &PrepareState{State: "cancelled"})
		m.mu.Lock()
		if cur, ok := m.prepares[name]; ok && cur == task {
			delete(m.prepares, name)
		}
		m.mu.Unlock()
		close(task.done)
		return
	}
	defer m.releasePrepareSlot()
	defer func() {
		m.mu.Lock()
		if cur, ok := m.prepares[name]; ok && cur == task {
			delete(m.prepares, name)
		}
		m.mu.Unlock()
		m.forgetServeTrack(name)
		close(task.done)
	}()
	// Percent/ETA track the window from the bucket to EOF, not the
	// whole file, when segmenting a seek window.
	remaining := durationSeconds
	if bucket > 0 {
		remaining = durationSeconds - float64(bucket)
		if remaining < 0 {
			remaining = 0
		}
	}
	baseProgress := m.progressReporter(name, remaining)
	onProgress := func(p float64) {
		baseProgress(p)
		m.maybePauseAhead(name, p)
	}
	_, dir, err := m.HLSLayout(episodeID, audioIndex, sourcePath, bucket)
	if err == nil {
		err = m.segmentLocked(ctx, episodeID, audioIndex, sourcePath, ffmpeg, name, dir, bucket, onProgress, resumeCount, resumeOffsetSec)
	}
	if err != nil {
		if ctx.Err() != nil {
			m.setState(name, &PrepareState{State: "cancelled"})
			return
		}
		var herr *Error
		if errorsAsStreaming(err, &herr) {
			m.setState(name, &PrepareState{State: "error", Error: &herr.Detail})
			return
		}
		m.log().Warn("background HLS prepare failed", "name", name, "error", err)
		msg := "Could not prepare this file for browser playback"
		m.setState(name, &PrepareState{State: "error", Error: &msg})
		return
	}
	m.setState(name, &PrepareState{State: "done", Percent: float64Ptr(100), ETASeconds: int64Ptr(0)})
}

func (m *Manager) evictOtherEpisodeHLS(episodeID int64, keepName string) {
	found, _ := filepath.Glob(filepath.Join(m.CacheDir, "hls", fmt.Sprintf("ep%d-*.hls", episodeID)))
	keepStem := sourceStem(keepName)
	for _, p := range found {
		base := filepath.Base(p)
		// Same SOURCE (episode+mtime+size) in any audio/bucket
		// coexists — audio switches must not delete the previous
		// rendition; only stale-source dirs evict here.
		if base == keepName || sourceStem(base) == keepStem || m.isActive(base) {
			continue
		}
		if err := os.RemoveAll(p); err != nil {
			m.log().Warn("could not evict stale HLS dir", "name", base, "error", err)
		} else {
			m.forgetPrepare(base)
		}
	}
}

// sourceStem strips ".hls", any "@<bucket>" infix, and the
// "-a<idx>" audio component from an HLS name, yielding the
// episode+mtime+size source identity shared across audios/buckets
// (ep<id>-<mtime>-<size>).
func sourceStem(name string) string {
	stem := strings.TrimSuffix(name, ".hls")
	if idx := strings.Index(stem, "@"); idx >= 0 {
		stem = stem[:idx]
	}
	// Remove the audio component: ep<id>-a<idx>-<rest> -> ep<id>-<rest>
	if dash := strings.Index(stem, "-"); dash >= 0 {
		rest := stem[dash+1:]
		if strings.HasPrefix(rest, "a") {
			if dash2 := strings.Index(rest, "-"); dash2 >= 0 {
				stem = stem[:dash+1] + rest[dash2+1:]
			}
		}
	}
	return stem
}

// segmentLocked runs ffmpeg HLS segmenting (event playlist, fMP4
// segments, video copy + AAC) into dir. The event playlist is flushed
// incrementally by ffmpeg and served live by the API layer while this
// runs; on success the finalized playlist is enforced against the cap.
// parsePartialPlaylist inspects an existing HLS dir for resumable
// partial output: a parseable event playlist whose segments are
// seg-%04d.m4s sequential from 0, whose last listed segment file
// and init.mp4 exist. Returns segment count, summed EXTINF
// duration (the resume offset within the window), ENDLIST
// presence, and whether the dir is safely resumable.
func parsePartialPlaylist(dir string) (count int, offsetSec float64, complete bool, ok bool) {
	data, err := os.ReadFile(filepath.Join(dir, "index.m3u8"))
	if err != nil {
		return 0, 0, false, false
	}
	var lastURI string
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(line, "#EXTINF:"):
			durStr := strings.SplitN(strings.TrimPrefix(line, "#EXTINF:"), ",", 2)[0]
			dur, perr := strconv.ParseFloat(strings.TrimSpace(durStr), 64)
			if perr != nil {
				return 0, 0, false, false
			}
			offsetSec += dur
			count++
		case line == "#EXT-X-ENDLIST":
			complete = true
		case line != "" && !strings.HasPrefix(line, "#"):
			lastURI = line
		}
	}
	if count == 0 || lastURI != fmt.Sprintf("seg-%04d.m4s", count-1) {
		return 0, 0, complete, false
	}
	if _, err := os.Stat(filepath.Join(dir, lastURI)); err != nil {
		return 0, 0, complete, false
	}
	if _, err := os.Stat(filepath.Join(dir, "init.mp4")); err != nil {
		return 0, 0, complete, false
	}
	return count, offsetSec, complete, true
}

func (m *Manager) segmentLocked(ctx context.Context, episodeID int64, audioIndex *int64, sourcePath, ffmpeg, name, dir string, bucket int64, onProgress func(float64), resumeCount int, resumeOffsetSec float64) error {
	m.evictOtherEpisodeHLS(episodeID, name)
	// Free-space preflight (507): output is roughly the source size.
	if info, err := os.Stat(sourcePath); err == nil {
		if free, ferr := downloads.FreeBytesForPath(downloads.ExistingAncestorPath(m.CacheDir)); ferr == nil {
			if free < info.Size()+256*1024*1024 {
				return httpError(507, "Not enough free disk space to prepare this file for browser playback")
			}
		}
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return httpError(503, "Could not segment media file")
	}
	m.MarkActive(name)
	defer m.UnmarkActive(name)
	bucket = QuantizeBucket(bucket)
	// Resume path: snapshot the first run's init so it can be
	// restored after the resumed encode (which overwrites
	// init.mp4 with its own offset variant) — segments from both
	// runs must share the first run's initialization segment.
	var savedInit []byte
	if resumeCount > 0 {
		if b, rerr := os.ReadFile(filepath.Join(dir, "init.mp4")); rerr == nil {
			savedInit = b
		}
	}
	cmd := []string{ffmpeg, "-y"}
	seekSec := float64(bucket) + resumeOffsetSec
	if seekSec > 0 {
		// Input-seek to the bucket start (or, when resuming, to the
		// first unencoded segment boundary). No output timestamp
		// offset on a fresh encode: segments start near tfdt 0 and
		// the playlist timeline stays window-relative; the frontend
		// owns absolute-time mapping.
		if resumeOffsetSec > 0 {
			cmd = append(cmd, "-ss", strconv.FormatFloat(seekSec, 'f', 3, 64))
		} else {
			cmd = append(cmd, "-ss", strconv.FormatInt(bucket, 10))
		}
	}
	// -readrate 10 paces input consumption (Jellyfin-style throttle):
	// the background encode spreads over ~10x realtime instead of
	// bursting every core to race to EOF, while still staying far
	// ahead of the playhead.
	cmd = append(cmd, "-readrate", "10", "-i", sourcePath, "-map", "0:v:0")
	if audioIndex != nil {
		// -ac 2: Chromium MSE rejects 6-channel 5.1(side) AAC in fMP4
		// HLS (append fails); stereo downmix plays in Chromium/Firefox.
		cmd = append(cmd, "-map", fmt.Sprintf("0:%d", *audioIndex), "-c:a", "aac", "-b:a", "160k", "-ac", "2", "-threads", "1")
	} else {
		cmd = append(cmd, "-an")
	}
	if onProgress != nil {
		cmd = append(cmd, "-progress", "pipe:2")
	}
	cmd = append(cmd, "-c:v", "copy",
		"-f", "hls", "-hls_time", "4", "-hls_playlist_type", "event",
		"-hls_segment_type", "fmp4")
	if resumeCount > 0 {
		// Continue the existing event playlist: shift output
		// timestamps by the already-encoded offset so resumed
		// segments' tfdt continues the first run's timeline, and
		// append with continuing segment numbers.
		cmd = append(cmd,
			"-output_ts_offset", strconv.FormatFloat(resumeOffsetSec, 'f', 3, 64),
			"-hls_flags", "append_list",
			"-start_number", strconv.Itoa(resumeCount))
	}
	cmd = append(cmd,
		"-hls_segment_filename", filepath.Join(dir, "seg-%04d.m4s"),
		filepath.Join(dir, "index.m3u8"))
	prog := onProgress
	if resumeCount > 0 && onProgress != nil {
		prog = func(p float64) { onProgress(p + resumeOffsetSec) }
	}
	rc, err := m.execFFmpeg(ctx, cmd, "hls:"+name, prog)
	if savedInit != nil {
		// Restore the first run's init (atomically) so segments
		// from both runs share one initialization segment.
		tmp, terr := os.CreateTemp(dir, ".init-restore-*")
		if terr == nil {
			if _, werr := tmp.Write(savedInit); werr == nil {
				_ = tmp.Close()
				if rerr := os.Rename(tmp.Name(), filepath.Join(dir, "init.mp4")); rerr != nil {
					m.log().Warn("could not restore initial init segment", "name", name, "error", rerr)
				}
			} else {
				_ = tmp.Close()
			}
			_ = os.Remove(tmp.Name())
		}
	}
	if err != nil {
		return httpError(503, "Could not segment media file")
	}
	playlist := filepath.Join(dir, "index.m3u8")
	st, statErr := os.Stat(playlist)
	if rc != 0 || statErr != nil || st.Size() == 0 {
		return httpError(503, "Could not segment media file")
	}
	var watched []int64
	if m.WatchedIDs != nil {
		watched = m.WatchedIDs()
	}
	m.EnforceCap(name, watched)
	return nil
}

// ---- Alternate-audio HLS renditions -------------------------------------------
//
// For multi-audio sources segmenting produces ONE layout whose root
// index.m3u8 is a server-generated MASTER playlist: a shared video
// rendition (v/) plus one audio rendition per audio stream
// (a<streamIdx>/), all from a single ffmpeg pass. Switching audio is
// then an hls.js track change (no re-encode, no remount). Single-
// audio sources keep the legacy flat layout byte-identically.

// RenditionAudio describes one audio rendition of a multi-audio
// source, in probe order (the order EXT-X-MEDIA lines are written).
type RenditionAudio struct {
	StreamIndex int64
	Name        string
	Language    string
	Default     bool
}

// RenditionName derives the audio-independent rendition cache key:
// ep<id>-anone-<mtime>-<size>, with the "@<bucket>" infix for seek
// windows (same convention as HLSName). Its sourceStem coincides
// with per-audio legacy names, so same-source eviction logic treats
// a rendition dir and legacy per-audio dirs as one source family.
func RenditionName(episodeID int64, modTimeNs int64, size int64, bucket int64) string {
	base := strings.TrimSuffix(CacheName(episodeID, nil, modTimeNs, size), ".mp4")
	if b := QuantizeBucket(bucket); b > 0 {
		return fmt.Sprintf("%s@%d.hls", base, b)
	}
	return base + ".hls"
}

// RenditionLayout resolves the rendition name + root dir for a source
// file and start bucket (404 when the source is missing).
func (m *Manager) RenditionLayout(episodeID int64, sourcePath string, bucket int64) (string, string, error) {
	info, err := os.Stat(sourcePath)
	if err != nil {
		return "", "", httpError(404, "Downloaded file not found on disk")
	}
	name := RenditionName(episodeID, info.ModTime().UnixNano(), info.Size(), bucket)
	return name, m.hlsDir(name), nil
}

func sanitizePlaylistAttr(v string) string {
	v = strings.ReplaceAll(v, `"`, "")
	v = strings.ReplaceAll(v, "\n", " ")
	v = strings.ReplaceAll(v, "\r", " ")
	return strings.TrimSpace(v)
}

// BuildMasterPlaylist renders the rendition master playlist: one
// EXT-X-MEDIA AUDIO line per rendition (probe order, DEFAULT=YES on
// the marked default — or the first rendition when none is marked)
// plus a single video stream. CODECS is omitted (hls.js reads the
// init segments); rendition URIs are relative so bucket query
// rewriting appends ?start=<bucket> at serve time.
func BuildMasterPlaylist(audios []RenditionAudio) []byte {
	var b strings.Builder
	b.WriteString("#EXTM3U\n#EXT-X-VERSION:7\n")
	hasDefault := false
	for _, a := range audios {
		if a.Default {
			hasDefault = true
		}
	}
	for i, a := range audios {
		name := sanitizePlaylistAttr(a.Name)
		lang := sanitizePlaylistAttr(a.Language)
		if name == "" {
			if lang != "" {
				name = lang
			} else {
				name = fmt.Sprintf("Track %d", a.StreamIndex)
			}
		}
		b.WriteString("#EXT-X-MEDIA:TYPE=AUDIO,GROUP-ID=\"audio\",NAME=\"" + name + "\"")
		if lang != "" {
			b.WriteString(",LANGUAGE=\"" + lang + "\"")
		}
		if a.Default || (!hasDefault && i == 0) {
			b.WriteString(",DEFAULT=YES")
		}
		// URIs carry the r/ prefix: relative to the master URL
		// (/hls/index.m3u8) they must resolve onto the rendition
		// route (/hls/r/<rendition>/index.m3u8).
		b.WriteString(fmt.Sprintf(",AUTOSELECT=YES,URI=\"r/a%d/index.m3u8\"\n", a.StreamIndex))
	}
	b.WriteString("#EXT-X-STREAM-INF:BANDWIDTH=0,AUDIO=\"audio\"\nr/v/index.m3u8\n")
	return []byte(b.String())
}

// RewriteHLSMaster appends ?start=<bucket> to every rendition/stream
// URI line (and any URI="..." attribute) of a master playlist so
// hls.js rendition fetches carry the bucket back to the rendition
// playlist handler. Bucket 0 is the identity.
func RewriteHLSMaster(data []byte, bucket int64) []byte {
	if bucket <= 0 || len(data) == 0 {
		return data
	}
	suffix := "?start=" + strconv.FormatInt(bucket, 10)
	lines := strings.Split(string(data), "\n")
	for i, line := range lines {
		cr := ""
		if strings.HasSuffix(line, "\r") {
			cr = "\r"
			line = strings.TrimSuffix(line, "\r")
		}
		switch {
		case strings.HasPrefix(line, "#EXT-X-MEDIA:"):
			if idx := strings.Index(line, `URI="`); idx >= 0 {
				rest := line[idx+len(`URI="`):]
				if end := strings.Index(rest, `"`); end >= 0 {
					lines[i] = line[:idx+len(`URI="`)] + rest[:end] + suffix + rest[end:] + cr
				}
			}
		case line != "" && !strings.HasPrefix(line, "#"):
			lines[i] = line + suffix + cr
		}
	}
	return []byte(strings.Join(lines, "\n"))
}

// StartHLSRenditions starts (or reuses) multi-output rendition
// segmenting for a start bucket and returns the rendition prepare
// name. Lifecycle mirrors StartHLSPrepare (finalized video playlist
// is a fast-path done; claimPrepare owns dir cleaning), except the
// claimer also writes the master playlist synchronously so the
// playlist route can serve it before ffmpeg creates renditions.
func (m *Manager) StartHLSRenditions(episodeID int64, audios []RenditionAudio, sourcePath, ffmpeg string, durationSeconds float64, bucket int64) (string, error) {
	bucket = QuantizeBucket(bucket)
	name, dir, err := m.RenditionLayout(episodeID, sourcePath, bucket)
	if err != nil {
		return "", err
	}
	if playlistComplete(filepath.Join(dir, "v", "index.m3u8")) {
		TouchFile(filepath.Join(dir, "index.m3u8"))
		m.setState(name, &PrepareState{State: "done", Percent: float64Ptr(100), ETASeconds: int64Ptr(0)})
		m.noteStartPTSSource(name, sourcePath)
		if pts, ok := m.actualStartPTS(name, sourcePath, bucket, m.ffprobePath()); ok {
			m.setStartPTS(name, pts)
		}
		return name, nil
	}
	task, taskCtx, claimed := m.claimPrepare(name)
	if !claimed {
		return name, nil
	}
	if err := os.RemoveAll(dir); err != nil {
		m.failClaimedPrepare(task, name)
		return "", httpError(503, "Could not prepare this file for browser playback")
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		m.failClaimedPrepare(task, name)
		return "", httpError(503, "Could not prepare this file for browser playback")
	}
	if err := os.WriteFile(filepath.Join(dir, "index.m3u8"), BuildMasterPlaylist(audios), 0o644); err != nil {
		m.failClaimedPrepare(task, name)
		return "", httpError(503, "Could not prepare this file for browser playback")
	}
	audiosCopy := append([]RenditionAudio(nil), audios...)
	m.NoteServed(name, 0)
	go m.runHLSRenditions(taskCtx, task, name, episodeID, audiosCopy, sourcePath, ffmpeg, durationSeconds, bucket)
	m.noteStartPTSSource(name, sourcePath)
	if pts, ok := m.actualStartPTS(name, sourcePath, bucket, m.ffprobePath()); ok {
		m.setStartPTS(name, pts)
	}
	return name, nil
}

func (m *Manager) runHLSRenditions(ctx context.Context, task *prepareTask, name string, episodeID int64, audios []RenditionAudio, sourcePath, ffmpeg string, durationSeconds float64, bucket int64) {
	if !m.acquirePrepareSlot(ctx) {
		m.setState(name, &PrepareState{State: "cancelled"})
		m.mu.Lock()
		if cur, ok := m.prepares[name]; ok && cur == task {
			delete(m.prepares, name)
		}
		m.mu.Unlock()
		close(task.done)
		return
	}
	defer m.releasePrepareSlot()
	defer func() {
		m.mu.Lock()
		if cur, ok := m.prepares[name]; ok && cur == task {
			delete(m.prepares, name)
		}
		m.mu.Unlock()
		m.forgetServeTrack(name)
		close(task.done)
	}()
	remaining := durationSeconds
	if bucket > 0 {
		remaining = durationSeconds - float64(bucket)
		if remaining < 0 {
			remaining = 0
		}
	}
	baseProgress := m.progressReporter(name, remaining)
	onProgress := func(p float64) {
		baseProgress(p)
		m.maybePauseAhead(name, p)
	}
	_, dir, err := m.RenditionLayout(episodeID, sourcePath, bucket)
	if err == nil {
		err = m.segmentRenditionsLocked(ctx, episodeID, audios, sourcePath, ffmpeg, name, dir, bucket, onProgress)
	}
	if err != nil {
		if ctx.Err() != nil {
			m.setState(name, &PrepareState{State: "cancelled"})
			return
		}
		var herr *Error
		if errorsAsStreaming(err, &herr) {
			m.setState(name, &PrepareState{State: "error", Error: &herr.Detail})
			return
		}
		m.log().Warn("background HLS rendition prepare failed", "name", name, "error", err)
		msg := "Could not prepare this file for browser playback"
		m.setState(name, &PrepareState{State: "error", Error: &msg})
		return
	}
	m.setState(name, &PrepareState{State: "done", Percent: float64Ptr(100), ETASeconds: int64Ptr(0)})
}

// segmentRenditionsLocked runs ONE ffmpeg pass with a video-copy
// output plus one AAC-stereo output per audio rendition into
// per-rendition subdirectories (each needs its own init.mp4 name —
// a shared init filename across outputs corrupts the MSE append).
func (m *Manager) segmentRenditionsLocked(ctx context.Context, episodeID int64, audios []RenditionAudio, sourcePath, ffmpeg, name, dir string, bucket int64, onProgress func(float64)) error {
	m.evictOtherEpisodeHLS(episodeID, name)
	if info, err := os.Stat(sourcePath); err == nil {
		if free, ferr := downloads.FreeBytesForPath(downloads.ExistingAncestorPath(m.CacheDir)); ferr == nil {
			if free < info.Size()+256*1024*1024 {
				return httpError(507, "Not enough free disk space to prepare this file for browser playback")
			}
		}
	}
	m.MarkActive(name)
	defer m.UnmarkActive(name)
	bucket = QuantizeBucket(bucket)
	cmd := []string{ffmpeg, "-y"}
	if bucket > 0 {
		cmd = append(cmd, "-ss", strconv.FormatInt(bucket, 10))
	}
	// -readrate 10: pace the background encode (see legacy path).
	cmd = append(cmd, "-readrate", "10", "-i", sourcePath)
	hlsOut := func(sub string) []string {
		subDir := filepath.Join(dir, sub)
		_ = os.MkdirAll(subDir, 0o755)
		return []string{
			"-f", "hls", "-hls_time", "4", "-hls_playlist_type", "event",
			"-hls_segment_type", "fmp4",
			"-hls_segment_filename", filepath.Join(subDir, "seg-%04d.m4s"),
			filepath.Join(subDir, "index.m3u8"),
		}
	}
	cmd = append(cmd, "-map", "0:v:0", "-c:v", "copy")
	if onProgress != nil {
		cmd = append(cmd, "-progress", "pipe:2")
	}
	cmd = append(cmd, hlsOut("v")...)
	for _, a := range audios {
		// -ac 2: Chromium MSE rejects multichannel AAC (see legacy path).
		// -threads 1 per rendition bounds background encode CPU when
		// several audio encodes run in the same pass.
		cmd = append(cmd, "-map", fmt.Sprintf("0:%d", a.StreamIndex), "-c:a", "aac", "-b:a", "160k", "-ac", "2", "-threads", "1")
		cmd = append(cmd, hlsOut(fmt.Sprintf("a%d", a.StreamIndex))...)
	}
	rc, err := m.execFFmpeg(ctx, cmd, "hls:"+name, onProgress)
	if err != nil {
		return httpError(503, "Could not segment media file")
	}
	videoPlaylist := filepath.Join(dir, "v", "index.m3u8")
	st, statErr := os.Stat(videoPlaylist)
	if rc != 0 || statErr != nil || st.Size() == 0 {
		return httpError(503, "Could not segment media file")
	}
	for _, a := range audios {
		pl := filepath.Join(dir, fmt.Sprintf("a%d", a.StreamIndex), "index.m3u8")
		if ast, aerr := os.Stat(pl); aerr != nil || ast.Size() == 0 {
			return httpError(503, "Could not segment media file")
		}
	}
	var watched []int64
	if m.WatchedIDs != nil {
		watched = m.WatchedIDs()
	}
	m.EnforceCap(name, watched)
	return nil
}

func errorsAsStreaming(err error, target **Error) bool {
	for err != nil {
		if v, ok := err.(*Error); ok {
			*target = v
			return true
		}
		type unwrapper interface{ Unwrap() error }
		u, ok := err.(unwrapper)
		if !ok {
			return false
		}
		err = u.Unwrap()
	}
	return false
}

// NoteNativeDone records a done state for browser-native files.
func (m *Manager) NoteNativeDone(episodeID int64, name string) {
	m.mu.Lock()
	m.byEpisode[episodeID] = name
	m.mu.Unlock()
	m.setState(name, &PrepareState{State: "done", Percent: float64Ptr(100), ETASeconds: int64Ptr(0)})
}

func idleState() *PrepareState { return &PrepareState{State: "idle"} }

// StatusForName mirrors status_for_name. HLS names (".hls") resolve
// against their segment dir: a finalized playlist (ENDLIST) is done.
func (m *Manager) StatusForName(name string) PrepareState {
	if strings.HasSuffix(name, ".hls") {
		dir := m.hlsDir(name)
		// Lazily resolve the actual start from the recorded source
		// (source-keyframe probe, cached per name).
		lazyPTS := func() (float64, bool) {
			src, ok := m.startPTSSource(name)
			if !ok {
				return 0, false
			}
			return m.actualStartPTS(name, src, bucketFromHLSName(name), m.ffprobePath())
		}
		// Rendition dirs finalize via their video sub-playlist (the
		// root index.m3u8 is a master playlist and never carries
		// ENDLIST); legacy dirs finalize via the root playlist.
		rootPlaylist := filepath.Join(dir, "index.m3u8")
		videoPlaylist := filepath.Join(dir, "v", "index.m3u8")
		done := playlistComplete(rootPlaylist)
		if _, err := os.Stat(filepath.Join(dir, "v")); err == nil {
			done = playlistComplete(videoPlaylist)
		}
		if done {
			st := PrepareState{State: "done", Percent: float64Ptr(100), ETASeconds: int64Ptr(0)}
			if pts, ok := lazyPTS(); ok {
				st.StartPTS = &pts
			}
			return st
		}
		m.mu.Lock()
		var out PrepareState
		if st, ok := m.state[name]; ok && st != nil {
			out = *st
		} else {
			out = *idleState()
		}
		m.mu.Unlock()
		if out.StartPTS == nil {
			if pts, ok := lazyPTS(); ok {
				out.StartPTS = &pts
				m.setStartPTS(name, pts)
			}
		}
		return out
	}
	final := filepath.Join(m.CacheDir, name)
	if st, err := os.Stat(final); err == nil && st.Size() > 0 {
		return PrepareState{State: "done", Percent: float64Ptr(100), ETASeconds: int64Ptr(0)}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if st, ok := m.state[name]; ok && st != nil {
		return *st
	}
	return *idleState()
}

// StatusForEpisode mirrors status_for_episode.
func (m *Manager) StatusForEpisode(episodeID int64) PrepareState {
	m.mu.Lock()
	name, ok := m.byEpisode[episodeID]
	m.mu.Unlock()
	if !ok {
		return *idleState()
	}
	return m.StatusForName(name)
}

// CancelPrepareName cancels and awaits settlement, returning post-cancel state.
func (m *Manager) CancelPrepareName(ctx context.Context, name string) PrepareState {
	m.mu.Lock()
	task := m.prepares[name]
	m.mu.Unlock()
	if task != nil {
		task.cancelling.Store(true)
		task.cancel()
		select {
		case <-task.done:
		case <-ctx.Done():
		}
		m.mu.Lock()
		if st, ok := m.state[name]; ok && st.State == "running" {
			m.state[name] = &PrepareState{State: "cancelled"}
		}
		if cur, ok := m.prepares[name]; ok && cur == task {
			delete(m.prepares, name)
		}
		m.mu.Unlock()
	}
	return m.StatusForName(name)
}

// CancelPrepare cancels without awaiting (legacy helper parity).
func (m *Manager) CancelPrepare(episodeID int64) bool {
	m.mu.Lock()
	name, ok := m.byEpisode[episodeID]
	task := m.prepares[name]
	m.mu.Unlock()
	if !ok || task == nil {
		return false
	}
	select {
	case <-task.done:
		return false
	default:
		task.cancelling.Store(true)
		task.cancel()
		return true
	}
}

// SubtitleLayout resolves the cached extracted-subtitle dir for a
// source file: <CacheDir>/subtitles/<stem>/ (audio-independent,
// shared across audio selections like frames/trickplay).
func (m *Manager) SubtitleLayout(episodeID int64, sourcePath string) (string, string, error) {
	return m.stemLayout(episodeID, sourcePath, "subtitles")
}

// readCachedSubtitle loads a previously extracted WebVTT file,
// validating size cap and header; ok=false means treat as a miss.
func readCachedSubtitle(dest string) ([]byte, bool) {
	body, err := os.ReadFile(dest)
	if err != nil || len(body) > SubtitleCapBytes {
		return nil, false
	}
	if !strings.HasPrefix(strings.TrimLeft(string(body), " \t\r\n"), "WEBVTT") {
		return nil, false
	}
	return body, true
}

// writeCachedSubtitle atomically stores an extraction (temp+rename
// in the destination dir). Best-effort: failures are ignored so a
// cache-write problem never fails the subtitle request itself.
func writeCachedSubtitle(dest string, body []byte) {
	dir := filepath.Dir(dest)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return
	}
	tmp, err := os.CreateTemp(dir, ".subs-*.vtt")
	if err != nil {
		return
	}
	tmpPath := tmp.Name()
	defer func() { _ = os.Remove(tmpPath) }()
	if _, err := tmp.Write(body); err != nil {
		_ = tmp.Close()
		return
	}
	if err := tmp.Close(); err != nil {
		return
	}
	_ = os.Rename(tmpPath, dest)
}

// ExtractSubtitles returns the WebVTT extraction for a track,
// cached on disk per (source, track): subtitle tracks are
// re-fetched on every seek restart/remount, so re-running ffmpeg
// per request (the Python-era behaviour) wasted seconds of CPU
// per fetch. Concurrent misses single-flight like frame
// extraction; the caller still applies any seek-window shift.
func (m *Manager) ExtractSubtitles(ctx context.Context, ffmpeg, sourcePath string, trackIndex int64, episodeID int64) ([]byte, error) {
	_, dir, layoutErr := m.SubtitleLayout(episodeID, sourcePath)
	if layoutErr != nil {
		return m.extractSubtitlesUncached(ctx, ffmpeg, sourcePath, trackIndex, episodeID)
	}
	dest := filepath.Join(dir, fmt.Sprintf("%d.vtt", trackIndex))
	if body, ok := readCachedSubtitle(dest); ok {
		return body, nil
	}
	for {
		m.frameMu.Lock()
		if m.frameInflight == nil {
			m.frameInflight = map[string]chan struct{}{}
		}
		if done, running := m.frameInflight[dest]; running {
			m.frameMu.Unlock()
			select {
			case <-done:
				if body, ok := readCachedSubtitle(dest); ok {
					return body, nil
				}
				continue // leader failed; re-claim as the next leader
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		done := make(chan struct{})
		m.frameInflight[dest] = done
		m.frameMu.Unlock()

		body, err := m.extractSubtitlesUncached(ctx, ffmpeg, sourcePath, trackIndex, episodeID)
		if err == nil {
			writeCachedSubtitle(dest, body)
		}
		m.frameMu.Lock()
		delete(m.frameInflight, dest)
		m.frameMu.Unlock()
		close(done)
		return body, err
	}
}

// extractSubtitlesUncached mirrors the subtitles endpoint extraction.
func (m *Manager) extractSubtitlesUncached(ctx context.Context, ffmpeg, sourcePath string, trackIndex int64, episodeID int64) ([]byte, error) {
	extractCtx, cancel := context.WithTimeout(ctx, 120*time.Second)
	defer cancel()
	cmd := exec.CommandContext(extractCtx, ffmpeg, "-v", "error", "-i", sourcePath,
		"-map", fmt.Sprintf("0:%d", trackIndex), "-f", "webvtt", "pipe:1")
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, httpError(503, "Could not extract subtitles")
	}
	if err := cmd.Start(); err != nil {
		return nil, httpError(503, "Could not extract subtitles")
	}
	proc := &execChild{cmd: cmd, done: make(chan struct{})}
	m.mu.Lock()
	m.subtitleSeq++
	seq := m.subtitleSeq
	m.mu.Unlock()
	token := fmt.Sprintf("subs:%d:%d", episodeID, seq)
	m.registerToken(token, proc)
	defer m.retireToken(token, proc)

	body, readErr := io.ReadAll(io.LimitReader(stdout, SubtitleCapBytes+1))
	if readErr != nil || len(body) > SubtitleCapBytes {
		// Cap breach or timeout/cancel: kill and reap before waiting,
		// so a still-writing child cannot block on the full pipe.
		// Output is discarded on this path; no graceful flush applies.
		_ = proc.Kill()
		_ = proc.Wait()
		return nil, httpError(422, "Could not convert subtitle track to WebVTT")
	}
	if waitErr := proc.Wait(); waitErr != nil {
		return nil, httpError(422, "Could not convert subtitle track to WebVTT")
	}
	trimmed := strings.TrimLeft(string(body), " \t\r\n")
	if !strings.HasPrefix(trimmed, "WEBVTT") {
		return nil, httpError(422, "Could not convert subtitle track to WebVTT")
	}
	return body, nil
}

var vttTimingRe = regexp.MustCompile(`^(?:(\d+):)?(\d{2}):(\d{2})\.(\d{3})[ \t]*-->[ \t]*(?:(\d+):)?(\d{2}):(\d{2})\.(\d{3})(.*)$`)

func vttTimestampMs(hours, minutes, seconds, ms string) int64 {
	parse := func(s string) int64 {
		if s == "" {
			return 0
		}
		n, _ := strconv.ParseInt(s, 10, 64)
		return n
	}
	return ((parse(hours)*60+parse(minutes))*60+parse(seconds))*1000 + parse(ms)
}

func formatVTTTimestamp(ms int64) string {
	if ms < 0 {
		ms = 0
	}
	return fmt.Sprintf("%02d:%02d:%02d.%03d", ms/3600000, (ms/60000)%60, (ms/1000)%60, ms%1000)
}

// RewriteHLSPlaylist appends the effective query (?audio=<idx> and/or
// ?start=<bucket>, in that stable order, each only when applicable)
// to the init MAP URI and every segment URI, so hls.js relative
// segment requests resolve back to the same audio+bucket dir
// (hls.js drops the playlist URL's query when resolving). Everything
// else is byte-identical, including trailing-newline structure.
// audioIndex==nil && bucket<=0 is the identity.
func RewriteHLSPlaylist(data []byte, audioIndex *int64, bucket int64) []byte {
	var params []string
	if audioIndex != nil {
		params = append(params, "audio="+strconv.FormatInt(*audioIndex, 10))
	}
	if bucket > 0 {
		params = append(params, "start="+strconv.FormatInt(bucket, 10))
	}
	if len(params) == 0 || len(data) == 0 {
		return data
	}
	suffix := "?" + strings.Join(params, "&")
	lines := strings.Split(string(data), "\n")
	for i, line := range lines {
		cr := ""
		if strings.HasSuffix(line, "\r") {
			cr = "\r"
			line = strings.TrimSuffix(line, "\r")
		}
		switch {
		case strings.HasPrefix(line, "#EXT-X-MAP:"):
			if idx := strings.Index(line, `URI="`); idx >= 0 {
				rest := line[idx+len(`URI="`):]
				if end := strings.Index(rest, `"`); end >= 0 {
					lines[i] = line[:idx+len(`URI="`)] + rest[:end] + suffix + rest[end:] + cr
				}
			}
		case line != "" && !strings.HasPrefix(line, "#"):
			lines[i] = line + suffix + cr
		}
	}
	return []byte(strings.Join(lines, "\n"))
}

// ShiftWebVTT subtracts offsetMs from every cue timestamp so cues
// align with a seek-window HLS stream that starts at that offset
// (the actual first-segment start, which may undershoot the seek
// bucket by up to one GOP). Cues ending at or before the offset
// are dropped whole; a straddling cue clamps its start to
// 00:00:00.000. Headers, NOTE blocks, identifiers and payload text
// are otherwise preserved; the output ends with a newline.
// Offset <= 0 is the identity.
func ShiftWebVTT(body []byte, offsetMs int64) []byte {
	if offsetMs <= 0 || len(body) == 0 {
		return body
	}
	lines := strings.Split(strings.ReplaceAll(string(body), "\r\n", "\n"), "\n")
	var out []string
	var pending []string
	dropping := false
	inPayload := false
	flushPending := func() {
		out = append(out, pending...)
		pending = nil
	}
	for _, line := range lines {
		if dropping {
			if line == "" {
				dropping = false
				// The blank terminating a dropped cue is part of
				// that cue block; only keep a separator if the
				// previous kept block did not already end with one.
				if len(out) > 0 && out[len(out)-1] != "" {
					out = append(out, "")
				}
			}
			continue
		}
		if inPayload {
			out = append(out, line)
			if line == "" {
				inPayload = false
			}
			continue
		}
		if line == "" {
			flushPending()
			out = append(out, "")
			continue
		}
		m := vttTimingRe.FindStringSubmatch(line)
		if m == nil {
			pending = append(pending, line)
			continue
		}
		startMs := vttTimestampMs(m[1], m[2], m[3], m[4])
		endMs := vttTimestampMs(m[5], m[6], m[7], m[8])
		if endMs <= offsetMs {
			dropping = true
			pending = nil
			continue
		}
		newStart := startMs - offsetMs
		if newStart < 0 {
			newStart = 0
		}
		flushPending()
		out = append(out, formatVTTTimestamp(newStart)+" --> "+formatVTTTimestamp(endMs-offsetMs)+m[9])
		inPayload = true
	}
	if !dropping {
		flushPending()
	}
	for len(out) > 0 && out[len(out)-1] == "" {
		out = out[:len(out)-1]
	}
	if len(out) == 0 {
		return []byte{}
	}
	return []byte(strings.Join(out, "\n") + "\n")
}
