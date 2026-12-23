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
	// StartPTS is kept for wire compatibility (always 0: the VOD
	// timeline is absolute from segment 0).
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
	trickSem chan struct{}
	// frameSem bounds concurrent frame extractions (hover
	// previews + captures) to 2-wide: single-flight is
	// per-destination only, so scrubbing across slots would
	// otherwise spawn unbounded ffmpeg input-seeks.
	frameSem      chan struct{}
	trickMu       sync.Mutex
	trickInflight map[string]struct{}

	// frameMu/frameInflight single-flight on-demand frame
	// extraction per destination file (see EnsureFrame).
	frameMu       sync.Mutex
	frameInflight map[string]chan struct{}

	// segmentGrids caches per-source HLS segment boundaries
	// (seconds, ascending; see SegmentGrid) keyed by
	// path|mtimeNs|size (guarded by mu).
	segmentGrids map[string][]float64
	// sourceKeyframes caches the full source keyframe PTS list
	// per source (same keys), used to align encoded segment
	// timelines to grid boundaries during sample trimming.
	sourceKeyframes map[string][]float64

	// vodSessions holds full-timeline VOD HLS sessions by name
	// (see vod.go).
	vodMu       sync.Mutex
	vodSessions map[string]*vodSession
	closing     atomic.Bool // set at Shutdown start; blocks new prefetch kicks
}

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
		vodSessions: map[string]*vodSession{},
		now:         nowFn, logger: logger, ctx: ctx, cancel: cancel,
		procs: map[string]Process{}, prepares: map[string]*prepareTask{},
		state: map[string]*PrepareState{}, byEpisode: map[int64]string{},
		activeKeys: map[string]int{}, keyLocks: map[string]*keyLock{},
		prepareSem: make(chan struct{}, maxConcurrentPrepares),
		trickSem:   make(chan struct{}, 1), trickInflight: map[string]struct{}{},
		frameSem:        make(chan struct{}, 2),
		frameInflight:   map[string]chan struct{}{},
		segmentGrids:    map[string][]float64{},
		sourceKeyframes: map[string][]float64{},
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
	entries = append(entries, m.vodEntries()...)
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
	sweepEntries := append(append(append(m.mp4Entries(), m.hlsEntries()...), m.vodEntries()...), m.trickplayEntries()...)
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
	vodFound, _ := filepath.Glob(filepath.Join(m.CacheDir, "hls-vod", fmt.Sprintf("ep%d-*.hls", episodeID)))
	for _, p := range vodFound {
		base := filepath.Base(p)
		if m.isActive(base) {
			continue
		}
		if err := os.RemoveAll(p); err == nil {
			removed++
			m.forgetPrepare(base)
			m.vodMu.Lock()
			delete(m.vodSessions, base)
			m.vodMu.Unlock()
		} else {
			m.log().Warn("could not purge VOD dir", "name", base, "error", err)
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
	subFound, _ := filepath.Glob(filepath.Join(m.CacheDir, "subtitles", fmt.Sprintf("ep%d-*", episodeID)))
	for _, p := range subFound {
		base := filepath.Base(p)
		if m.isActive(base) {
			continue
		}
		if err := os.RemoveAll(p); err == nil {
			removed++
			m.forgetPrepare(base)
		} else {
			m.log().Warn("could not purge subtitles dir", "name", base, "error", err)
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
			if (e.Name() == "hls" || e.Name() == "hls-vod" || e.Name() == "trickplay" || e.Name() == "frames" || e.Name() == "subtitles") && e.IsDir() {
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
						m.vodMu.Lock()
						delete(m.vodSessions, sub.Name())
						m.vodMu.Unlock()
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
	// Evicted VOD session dirs must not resurrect via a stale
	// in-memory session (it would re-encode into the just-evicted
	// dir until the next sweep); drop the registration too.
	m.vodMu.Lock()
	delete(m.vodSessions, name)
	m.vodMu.Unlock()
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
	m.closing.Store(true)
	m.cancel()
	// In-flight VOD segment encodes derive from m.ctx (cancelled
	// above) and their processes are in the registry below. Block
	// new prefetch kicks per-session under prefetchMu (so no
	// WaitGroup Add can race the Wait below), then await workers
	// bounded by ctx so no encode outlives the manager.
	m.vodMu.Lock()
	sessions := make([]*vodSession, 0, len(m.vodSessions))
	for _, s := range m.vodSessions {
		sessions = append(sessions, s)
	}
	m.vodSessions = map[string]*vodSession{}
	m.vodMu.Unlock()
	for _, s := range sessions {
		s.prefetchMu.Lock()
		s.closing = true
		s.prefetchMu.Unlock()
	}
	waitCh := make(chan struct{})
	go func() {
		for _, s := range sessions {
			s.prefetchWg.Wait()
		}
		close(waitCh)
	}()
	select {
	case <-waitCh:
	case <-ctx.Done():
	}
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
	argv = wrapNice(argv) // background priority; see signal_*.go
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	hideConsoleWindow(cmd)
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

// ---- HLS VOD sessions ----------------------------------------------------------

// HLSName derives the HLS session/cache key from the remux cache
// name by swapping the .mp4 suffix for .hls, so one
// episode/audio/source has one key per format and both share the
// ep<id>-a<idx>-<mtime>-<size> identity (source changes re-key
// both). The full-timeline VOD session for a source is unique.
// hlsCacheVersion bumps whenever the segment format changes in a
// way cached segments cannot satisfy (e.g. absolute-timeline tfdt
// + single-init playlist): old segments stay valid files but the
// wrong timeline, so the session dir name must change with it.
// v3: sample-trim end tolerance removed (v2 segments have ~0.33s
// timestamp holes at every boundary from the dropped tail frames).
const hlsCacheVersion = "v3"

func HLSName(episodeID int64, audioIndex *int64, modTimeNs int64, size int64) string {
	return strings.TrimSuffix(CacheName(episodeID, audioIndex, modTimeNs, size), ".mp4") + "-" + hlsCacheVersion + ".hls"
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
	cmd := exec.CommandContext(probeCtx, ffprobe, "-v", "error",
		"-select_streams", "v:0", "-show_packets",
		"-show_entries", "packet=pts_time,flags", "-of", "csv=p=0",
		sourcePath)
	hideConsoleWindow(cmd)
	out, err := cmd.Output()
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
	if m.sourceKeyframes == nil {
		m.sourceKeyframes = map[string][]float64{}
	}
	m.segmentGrids[key] = grid
	m.sourceKeyframes[key] = times
	m.mu.Unlock()
	return grid, nil
}

// SourceKeyframes returns the full source keyframe PTS list for a
// source file (probing on first use, same cache key as SegmentGrid).
func (m *Manager) SourceKeyframes(sourcePath string) ([]float64, error) {
	if _, err := m.SegmentGrid(sourcePath); err != nil {
		return nil, err
	}
	info, err := os.Stat(sourcePath)
	if err != nil {
		return nil, err
	}
	key := fmt.Sprintf("%s|%d|%d", sourcePath, info.ModTime().UnixNano(), info.Size())
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.sourceKeyframes[key], nil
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

// StatusForName mirrors status_for_name. VOD session names
// (".hls") resolve against their registered session; other names
// resolve against the remux cache file/state.
func (m *Manager) StatusForName(name string) PrepareState {
	if s := m.vodSessionForName(name); s != nil {
		return m.VODSessionStatus(name)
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
	hideConsoleWindow(cmd)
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

// formatVTTTimestamp formats milliseconds as HH:MM:SS.mmm
// (shared by storyboard generation in trickplay.go).
func formatVTTTimestamp(ms int64) string {
	return fmt.Sprintf("%02d:%02d:%02d.%03d", ms/3600000, (ms/60000)%60, (ms/1000)%60, ms%1000)
}

// RewriteHLSPlaylist appends the effective ?audio=<idx> query
// (when applicable) to every init MAP URI and segment URI, so
// hls.js relative segment requests resolve back to the same
// audio session (hls.js drops the playlist URL's query when
// resolving). Everything else is byte-identical, including
// trailing-newline structure. audioIndex==nil is the identity.
func RewriteHLSPlaylist(data []byte, audioIndex *int64) []byte {
	var params []string
	if audioIndex != nil {
		params = append(params, "audio="+strconv.FormatInt(*audioIndex, 10))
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
