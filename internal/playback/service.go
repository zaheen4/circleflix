package playback

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/zaheen4/circleflix/internal/config"
	"github.com/zaheen4/circleflix/internal/db/sqlc"
	"github.com/zaheen4/circleflix/internal/winutil"
)

const (
	// ResumeMinSeconds mirrors playback.RESUME_MIN_SECONDS.
	ResumeMinSeconds = 30
	// WatchedFraction mirrors playback.WATCHED_FRACTION.
	WatchedFraction                = 0.92
	persistMinDeltaSeconds         = 5
	advanceNewPositionSlackSeconds = 60
	advanceSustainedPolls          = 2
	maxPositionOverrunSeconds      = 10
)

// ComputeResumeSeconds mirrors playback.compute_resume_seconds.
func ComputeResumeSeconds(progressSeconds int64, runtimeSeconds *int64) int64 {
	if progressSeconds < ResumeMinSeconds {
		return 0
	}
	if runtimeSeconds != nil && *runtimeSeconds > 0 &&
		float64(progressSeconds) >= WatchedFraction*float64(*runtimeSeconds) {
		return 0
	}
	return progressSeconds
}

// ErrEpisodeNotFound is returned by Play/PlayPlaylist for a missing
// episode row (API maps it to its 404 detail shape).
var ErrEpisodeNotFound = errors.New("episode not found")

// ErrPlaySuperseded is returned by an older Play/PlayPlaylist request
// that was waiting behind a newer request for the same service; the
// newer request owns the transition (API maps it to 409).
var ErrPlaySuperseded = errors.New("playback superseded by a newer request")

// PlayResult mirrors playback.PlayResult.
type PlayResult struct {
	Mode           string
	EpisodeID      int64
	ResumedFrom    int64
	AlreadyPlaying bool
}

// PlaylistPlayResult mirrors playback.PlaylistPlayResult.
type PlaylistPlayResult struct {
	Mode                  string
	EpisodeIDs            []int64
	PlayerEpisodesStarted int
	EpisodeID             int64
	ResumedFrom           int64
}

// PlaylistItem is one (episode, path) playlist entry.
type PlaylistItem struct {
	EpisodeID int64
	Path      string
}

// SessionSnapshot mirrors PlaybackService.active()'s dict.
type SessionSnapshot struct {
	EpisodeID          int64     `json:"episode_id"`
	Player             string    `json:"player"`
	PositionSeconds    *int64    `json:"position_seconds"`
	RuntimeSeconds     *int64    `json:"runtime_seconds"`
	StartedAt          time.Time `json:"started_at"`
	PlaylistEpisodeIDs []int64   `json:"playlist_episode_ids"`
	PlaylistIndex      int       `json:"playlist_index"`
}

// Options carries the service seams (spawn/fetchers injectable).
type Options struct {
	DB               *sql.DB
	Spawn            SpawnFunc
	VLCStatus        func(ctx context.Context, s *Session) (Position, error)
	MPVPosition      func(ctx context.Context, s *Session) (Position, error)
	Probes           Probes
	PollInterval     time.Duration
	TerminateTimeout time.Duration
	OnEpisodeWatched func(episodeID int64)
	LaunchFallback   func(ctx context.Context, path string) error
	// FocusWindow overrides window activation for tests; nil uses the
	// platform best-effort activation.
	FocusWindow func(pid int)
	Logger      *slog.Logger
}

// Session is one tracked playback session.
type Session struct {
	EpisodeID      int64
	Player         string // vlc|mpv
	Proc           Process
	StartedAt      time.Time
	LastPosition   *float64
	RuntimeSeconds *int64
	Password       string
	Port           int
	SocketPath     string

	mu             sync.Mutex
	finalized      atomic.Bool
	lastDBPosition *float64
	lastDBRuntime  *int64

	PlaylistEpisodeIDs []int64
	PlaylistPaths      []string
	PlaylistIndex      int
	ResumeSeconds      int64

	pendingAdvanceIndex *int
	pendingAdvanceCount int

	ctx        context.Context
	pollCancel context.CancelFunc
	pollDone   chan struct{}
	waitDone   chan struct{}
	procExited atomic.Bool
}

func (sess *Session) currentPath() string {
	if sess.PlaylistIndex >= 0 && sess.PlaylistIndex < len(sess.PlaylistPaths) {
		return sess.PlaylistPaths[sess.PlaylistIndex]
	}
	if len(sess.PlaylistPaths) > 0 {
		return sess.PlaylistPaths[0]
	}
	return ""
}

type execProcess struct {
	cmd      *exec.Cmd
	waitOnce sync.Once
	done     chan struct{}
	waitErr  error
	stdinW   *os.File
	stderr   *cappedBuffer
}

func (p *execProcess) Pid() int {
	if p.cmd.Process == nil {
		return 0
	}
	return p.cmd.Process.Pid
}

// cappedBuffer captures child stderr up to a bound so player startup
// failures (Qt platform/geometry errors) are diagnosable from the
// backend log instead of vanishing into /dev/null.
type cappedBuffer struct {
	mu  sync.Mutex
	buf []byte
}

const maxStderrCapture = 64 * 1024

func (b *cappedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if room := maxStderrCapture - len(b.buf); room > 0 {
		if len(p) > room {
			b.buf = append(b.buf, p[:room]...)
		} else {
			b.buf = append(b.buf, p...)
		}
	}
	return len(p), nil
}

func (b *cappedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return string(b.buf)
}

func newExecProcess(cmd *exec.Cmd) *execProcess {
	return &execProcess{cmd: cmd, done: make(chan struct{})}
}

func (p *execProcess) Terminate() error {
	if p.cmd.Process == nil {
		return nil
	}
	return p.cmd.Process.Signal(terminateSignal())
}

func (p *execProcess) Kill() error {
	if p.cmd.Process == nil {
		return nil
	}
	return p.cmd.Process.Kill()
}

func (p *execProcess) Wait() error {
	p.waitOnce.Do(func() {
		p.waitErr = p.cmd.Wait()
		close(p.done)
		if p.stdinW != nil {
			_ = p.stdinW.Close()
		}
		if p.waitErr != nil && p.stderr != nil {
			if tail := strings.TrimSpace(p.stderr.String()); tail != "" {
				slog.Warn("player process exited with error", "pid", p.Pid(), "error", p.waitErr, "stderr_tail", tailString(tail, 500))
			}
		}
	})
	<-p.done
	return p.waitErr
}

func tailString(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[len(s)-n:]
}

func (p *execProcess) Exited() bool {
	select {
	case <-p.done:
		return true
	default:
		return false
	}
}

func defaultSpawn(argv []string) (Process, error) {
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Env = launchEnv(os.Environ())
	// Hold the child's stdin open on a pipe instead of inheriting
	// Go's nil (/dev/null): mpv stalls at startup reading /dev/null
	// stdin (IPC never answers), while an inherited terminal/pipe
	// stdin works. The write end is closed once the process is reaped.
	stdinR, stdinW, err := os.Pipe()
	if err == nil {
		cmd.Stdin = stdinR
	} else {
		stdinW = nil
	}
	stderrBuf := &cappedBuffer{}
	cmd.Stderr = stderrBuf
	if err := cmd.Start(); err != nil {
		if stdinR != nil {
			_ = stdinR.Close()
		}
		if stdinW != nil {
			_ = stdinW.Close()
		}
		return nil, err
	}
	if stdinR != nil {
		_ = stdinR.Close()
	}
	proc := newExecProcess(cmd)
	proc.stdinW = stdinW
	proc.stderr = stderrBuf
	return proc, nil
}

// parseHyprClients finds the window address for a pid in
// `hyprctl clients -j` output.
func parseHyprClients(data []byte, pid int) (string, bool) {
	var clients []struct {
		PID     int    `json:"pid"`
		Address string `json:"address"`
	}
	if err := json.Unmarshal(data, &clients); err != nil {
		return "", false
	}
	for _, c := range clients {
		if c.PID == pid && c.Address != "" {
			return c.Address, true
		}
	}
	return "", false
}

func (s *Service) focusWindow(ctx context.Context, pid int) {
	if ctx.Err() != nil {
		return
	}
	if s.opts.FocusWindow != nil {
		s.opts.FocusWindow(pid)
		return
	}
	s.activateSpawnedWindow(ctx, pid)
}

// activateSpawnedWindow best-effort focuses a freshly spawned player
// window on Hyprland. Spawns carry no xdg-activation token (the
// backend owns no focused surface), so without this the window can
// land unfocused/behind the browser while audio plays. Silent no-op
// on other compositors or when hyprctl is unavailable. The caller
// context cancels retries when the session is stopped/replaced.
func (s *Service) activateSpawnedWindow(parent context.Context, pid int) {
	if pid <= 0 || parent.Err() != nil {
		return
	}
	if runtime.GOOS == "windows" {
		if winutil.FocusWindowByPID(pid, 3*time.Second) {
			s.logger().Info("player window focused", "pid", pid)
		} else if parent.Err() == nil {
			s.logger().Warn("player window not found for activation", "pid", pid)
		}
		return
	}
	if runtime.GOOS != "linux" {
		return
	}
	env := launchEnv(os.Environ())
	if envValue(env, "HYPRLAND_INSTANCE_SIGNATURE") == "" {
		return
	}
	hyprctl, err := exec.LookPath("hyprctl")
	if err != nil {
		return
	}
	ctx, cancel := context.WithTimeout(parent, 3*time.Second)
	defer cancel()
	run := func(args ...string) ([]byte, error) {
		cmd := exec.CommandContext(ctx, hyprctl, args...)
		cmd.Env = env
		return cmd.Output()
	}
	for {
		out, cerr := run("clients", "-j")
		if cerr == nil {
			if addr, ok := parseHyprClients(out, pid); ok {
				// Hyprland 0.57+ uses Lua dispatchers; older releases
				// take the legacy focuswindow command.
				_, ferr := run("dispatch", fmt.Sprintf(`hl.dsp.focus({ window = %q })`, "address:"+addr))
				if ferr != nil {
					_, ferr = run("dispatch", "focuswindow", "address:"+addr)
				}
				if ferr != nil {
					s.logger().Warn("player window focus failed", "pid", pid, "error", ferr)
				} else {
					s.logger().Info("player window focused", "pid", pid, "address", addr)
				}
				return
			}
		}
		select {
		case <-ctx.Done():
			if parent.Err() == nil {
				s.logger().Warn("player window not found for activation", "pid", pid)
			}
			return
		case <-time.After(150 * time.Millisecond):
		}
	}
}

func freeLoopbackPort() (int, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	defer func() { _ = ln.Close() }()
	return ln.Addr().(*net.TCPAddr).Port, nil
}

func tokenString(nbytes int) (string, error) {
	buf := make([]byte, nbytes)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("generate random token: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(buf), nil
}

// Service is the single tracked host-playback session service.
type Service struct {
	cfg     *config.Config
	queries *sqlc.Queries
	db      *sql.DB
	opts    Options

	mu      sync.Mutex
	session atomic.Pointer[Session]
	playSeq atomic.Uint64

	// SSE subscribers for /api/playback/stream (mirrors the downloads
	// worker fan-out): snapshots broadcast on session start, persisted
	// progress, playlist advance, and session end. No idle traffic.
	subsMu      sync.Mutex
	subs        map[*ActiveSubscriber]bool
	broadcastMu sync.Mutex
}

func NewService(cfg *config.Config, q *sqlc.Queries, opts Options) *Service {
	if opts.Spawn == nil {
		opts.Spawn = defaultSpawn
	}
	if opts.PollInterval <= 0 {
		opts.PollInterval = 5 * time.Second
	}
	if opts.TerminateTimeout <= 0 {
		opts.TerminateTimeout = 5 * time.Second
	}
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	if opts.LaunchFallback == nil {
		opts.LaunchFallback = defaultLaunchFallback
	}
	return &Service{
		cfg: cfg, queries: q, db: opts.DB, opts: opts,
		subs: map[*ActiveSubscriber]bool{},
	}
}

func (s *Service) logger() *slog.Logger { return s.opts.Logger }

// WithTx mirrors the downloads worker helper (DB may be nil).
func (s *Service) withTx(ctx context.Context, fn func(q *sqlc.Queries) error) error {
	if s.db == nil {
		return fn(s.queries)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	q := s.queries.WithTx(tx)
	if err := fn(q); err != nil {
		_ = tx.Rollback()
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit tx: %w", err)
	}
	return nil
}

// ActiveSession returns the live session (diagnostics/tests).
func (s *Service) ActiveSession() *Session {
	return s.session.Load()
}

// ActiveSubscriber is one /api/playback/stream SSE subscription.
type ActiveSubscriber struct {
	Ch      chan *SessionSnapshot
	Dropped chan struct{}
}

const activeSubscriberQueueMaxSize = 64

// InitialActive registers a subscriber and reads the current
// snapshot under the broadcast lock, so no broadcast can slip a
// stale snapshot into the queue between subscribe and snapshot.
func (s *Service) InitialActive() (*ActiveSubscriber, *SessionSnapshot) {
	s.broadcastMu.Lock()
	defer s.broadcastMu.Unlock()
	sub := s.Subscribe()
	return sub, s.Active()
}

// Subscribe registers an active-session snapshot subscriber.
func (s *Service) Subscribe() *ActiveSubscriber {
	sub := &ActiveSubscriber{
		Ch:      make(chan *SessionSnapshot, activeSubscriberQueueMaxSize),
		Dropped: make(chan struct{}),
	}
	s.subsMu.Lock()
	if s.subs == nil {
		s.subs = map[*ActiveSubscriber]bool{}
	}
	s.subs[sub] = true
	s.subsMu.Unlock()
	return sub
}

// Unsubscribe removes a subscriber.
func (s *Service) Unsubscribe(sub *ActiveSubscriber) {
	s.subsMu.Lock()
	delete(s.subs, sub)
	s.subsMu.Unlock()
}

func (s *Service) dropActiveSubscriber(sub *ActiveSubscriber) {
	s.subsMu.Lock()
	if _, ok := s.subs[sub]; ok {
		delete(s.subs, sub)
		close(sub.Dropped)
	}
	s.subsMu.Unlock()
}

// broadcastActive delivers the current session snapshot (possibly nil)
// to every subscriber, serialized so a stale snapshot can never land
// after a fresher one. Slow subscribers are dropped.
func (s *Service) broadcastActive() {
	s.broadcastMu.Lock()
	defer s.broadcastMu.Unlock()
	s.subsMu.Lock()
	if len(s.subs) == 0 {
		s.subsMu.Unlock()
		return
	}
	subs := make([]*ActiveSubscriber, 0, len(s.subs))
	for sub := range s.subs {
		subs = append(subs, sub)
	}
	s.subsMu.Unlock()

	snap := s.Active()
	for _, sub := range subs {
		select {
		case sub.Ch <- snap:
		default:
			s.dropActiveSubscriber(sub)
		}
	}
}

// Active mirrors PlaybackService.active().
func (s *Service) Active() *SessionSnapshot {
	session := s.session.Load()
	if session == nil {
		return nil
	}
	session.mu.Lock()
	defer session.mu.Unlock()
	ids := session.PlaylistEpisodeIDs
	if len(ids) == 0 {
		ids = []int64{session.EpisodeID}
	}
	index := session.PlaylistIndex
	for i, id := range ids {
		if id == session.EpisodeID {
			index = i
			break
		}
	}
	var pos *int64
	if session.LastPosition != nil {
		n := int64(*session.LastPosition)
		pos = &n
	}
	return &SessionSnapshot{
		EpisodeID:          session.EpisodeID,
		Player:             session.Player,
		PositionSeconds:    pos,
		RuntimeSeconds:     session.RuntimeSeconds,
		StartedAt:          session.StartedAt,
		PlaylistEpisodeIDs: ids,
		PlaylistIndex:      index,
	}
}

func (s *Service) readEpisodeProgress(ctx context.Context, episodeID int64) (progress int64, runtime *int64, err error) {
	ep, err := s.queries.GetEpisode(ctx, episodeID)
	if err != nil {
		return 0, nil, err
	}
	progress = ep.ProgressSeconds
	if ep.RuntimeSeconds.Valid {
		runtime = &ep.RuntimeSeconds.Int64
	}
	return progress, runtime, nil
}

func (s *Service) detect() (*string, *string) {
	return DetectMode(s.cfg.PlayerMode, s.cfg.PlayerPath, s.opts.Probes)
}

func (s *Service) startSession(sess *Session) {
	ctx, cancel := context.WithCancel(context.Background())
	sess.ctx = ctx
	sess.pollCancel = cancel
	sess.pollDone = make(chan struct{})
	sess.waitDone = make(chan struct{})
	s.session.Store(sess)
	waitDone := sess.waitDone
	proc := sess.Proc
	go func() {
		_ = proc.Wait()
		sess.procExited.Store(true)
		close(waitDone)
	}()
	go s.pollLoop(ctx, sess)
	if sess.Player == "vlc" {
		go s.focusWindow(ctx, proc.Pid())
	}
	s.broadcastActive()
}

func (s *Service) stopSessionLocked(ctx context.Context, session *Session) {
	timeout := 3*s.opts.TerminateTimeout + time.Second
	if timeout <= time.Second {
		timeout = 30 * time.Second
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), timeout)
	defer cancel()
	if session.pollCancel != nil {
		session.pollCancel()
	}
	if session.pollDone != nil {
		select {
		case <-session.pollDone:
		case <-time.After(s.opts.TerminateTimeout):
		case <-ctx.Done():
		}
	}
	proc := session.Proc
	if proc != nil && !proc.Exited() {
		_ = proc.Terminate()
		select {
		case <-session.waitDone:
		case <-time.After(s.opts.TerminateTimeout):
			_ = proc.Kill()
			select {
			case <-session.waitDone:
			case <-time.After(s.opts.TerminateTimeout):
			}
		}
	}
	s.finalizeSession(ctx, session)
	if session.SocketPath != "" && !strings.HasPrefix(session.SocketPath, mpvPipePrefix) {
		_ = os.Remove(session.SocketPath)
	}
	// Broadcast after finalize so listeners refetching title/home
	// observe the final persisted progress/watched state.
	if s.session.CompareAndSwap(session, nil) {
		s.broadcastActive()
	}
}

// Shutdown stops the tracked session, if any. Never raises in Python;
// Go returns nil after best-effort cleanup.
func (s *Service) Shutdown(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if sess := s.session.Load(); sess != nil {
		s.stopSessionLocked(ctx, sess)
	}
	return nil
}

func (s *Service) samePlaySession(sess *Session, episodeID int64, path, mode string) bool {
	if sess == nil || sess.EpisodeID != episodeID || sess.currentPath() != path || sess.Player != mode {
		return false
	}
	if sess.Proc == nil || sess.procExited.Load() || sess.Proc.Exited() {
		return false
	}
	return true
}

// Play mirrors PlaybackService.play. The service lock is held across
// stop-previous, spawn, and registration so concurrent plays cannot
// interleave or orphan a spawned process (poll loops never take s.mu).
// Requesting the episode that is already playing refocuses its window
// instead of replacing the session; a request that waited behind a
// newer one is superseded without stopping or spawning.
func (s *Service) Play(ctx context.Context, episodeID int64, path string) (PlayResult, error) {
	seq := s.playSeq.Add(1)
	if err := ctx.Err(); err != nil {
		return PlayResult{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if seq < s.playSeq.Load() {
		return PlayResult{}, ErrPlaySuperseded
	}
	if err := ctx.Err(); err != nil {
		return PlayResult{}, err
	}
	mode, binary := s.detect()
	if sess := s.session.Load(); sess != nil {
		if mode != nil && s.samePlaySession(sess, episodeID, path, *mode) {
			if sess.ctx != nil {
				go s.focusWindow(sess.ctx, sess.Proc.Pid())
			}
			return PlayResult{
				Mode:           sess.Player,
				EpisodeID:      episodeID,
				ResumedFrom:    sess.ResumeSeconds,
				AlreadyPlaying: true,
			}, nil
		}
		s.stopSessionLocked(ctx, sess)
	}
	progress, runtimeSecs, err := s.readEpisodeProgress(ctx, episodeID)
	if err != nil {
		return PlayResult{}, fmt.Errorf("%w: %d", ErrEpisodeNotFound, episodeID)
	}
	resume := ComputeResumeSeconds(progress, runtimeSecs)
	if mode == nil {
		if err := s.opts.LaunchFallback(ctx, path); err != nil {
			return PlayResult{}, err
		}
		return PlayResult{Mode: "fallback", EpisodeID: episodeID, ResumedFrom: resume}, nil
	}
	sess, err := s.buildSession(*mode, *binary, resume, []int64{episodeID}, []string{path}, progress, runtimeSecs)
	if err != nil {
		return PlayResult{}, err
	}
	s.startSession(sess)
	return PlayResult{Mode: *mode, EpisodeID: episodeID, ResumedFrom: resume}, nil
}

// PlayPlaylist mirrors PlaybackService.play_playlist.
func (s *Service) PlayPlaylist(ctx context.Context, items []PlaylistItem) (PlaylistPlayResult, error) {
	if len(items) == 0 {
		return PlaylistPlayResult{}, fmt.Errorf("playlist playback needs at least one episode")
	}
	seq := s.playSeq.Add(1)
	if err := ctx.Err(); err != nil {
		return PlaylistPlayResult{}, err
	}
	episodeIDs := make([]int64, len(items))
	paths := make([]string, len(items))
	for i, it := range items {
		episodeIDs[i] = it.EpisodeID
		paths[i] = it.Path
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if seq < s.playSeq.Load() {
		return PlaylistPlayResult{}, ErrPlaySuperseded
	}
	if err := ctx.Err(); err != nil {
		return PlaylistPlayResult{}, err
	}
	if sess := s.session.Load(); sess != nil {
		s.stopSessionLocked(ctx, sess)
	}
	progress, runtimeSecs, err := s.readEpisodeProgress(ctx, items[0].EpisodeID)
	if err != nil {
		return PlaylistPlayResult{}, fmt.Errorf("%w: %d", ErrEpisodeNotFound, items[0].EpisodeID)
	}
	resume := ComputeResumeSeconds(progress, runtimeSecs)
	mode, binary := s.detect()
	if mode == nil {
		if err := s.opts.LaunchFallback(ctx, paths[0]); err != nil {
			return PlaylistPlayResult{}, err
		}
		return PlaylistPlayResult{Mode: "fallback", EpisodeIDs: episodeIDs, PlayerEpisodesStarted: 1, EpisodeID: items[0].EpisodeID, ResumedFrom: resume}, nil
	}
	sess, err := s.buildSession(*mode, *binary, resume, episodeIDs, paths, progress, runtimeSecs)
	if err != nil {
		return PlaylistPlayResult{}, err
	}
	s.startSession(sess)
	return PlaylistPlayResult{Mode: *mode, EpisodeIDs: episodeIDs, PlayerEpisodesStarted: len(items), EpisodeID: items[0].EpisodeID, ResumedFrom: resume}, nil
}

func (s *Service) buildSession(mode, binary string, resume int64, episodeIDs []int64, paths []string, progress int64, runtimeSecs *int64) (*Session, error) {
	common := &Session{
		EpisodeID:          episodeIDs[0],
		StartedAt:          time.Now().UTC(),
		RuntimeSeconds:     runtimeSecs,
		PlaylistEpisodeIDs: episodeIDs,
		PlaylistPaths:      paths,
		PlaylistIndex:      0,
		ResumeSeconds:      resume,
	}
	common.lastDBPosition = float64Ptr(float64(progress))
	common.lastDBRuntime = runtimeSecs
	switch mode {
	case "vlc":
		port, err := freeLoopbackPort()
		if err != nil {
			return nil, err
		}
		password, err := tokenString(16)
		if err != nil {
			return nil, err
		}
		argv := VLCArgv(binary, port, password, int(resume), paths...)
		proc, err := s.opts.Spawn(argv)
		if err != nil {
			return nil, err
		}
		common.Player = "vlc"
		common.Proc = proc
		common.Password = password
		common.Port = port
		s.logger().Info("spawned vlc", "pid", proc.Pid(), "port", port)
		spawnEnv := launchEnv(os.Environ())
		if envValue(spawnEnv, "DISPLAY") == "" && envValue(spawnEnv, "WAYLAND_DISPLAY") == "" {
			s.logger().Warn("spawned vlc without DISPLAY/WAYLAND_DISPLAY; window may not appear", "pid", proc.Pid())
		}
	default: // mpv
		socketPath, err := MPVSocketPath()
		if err != nil {
			return nil, err
		}
		proc, err := s.opts.Spawn(MPVArgv(binary, socketPath, int(resume), paths...))
		if err != nil {
			return nil, err
		}
		common.Player = "mpv"
		common.Proc = proc
		common.SocketPath = socketPath
	}
	return common, nil
}

func float64Ptr(f float64) *float64 { return &f }

// LaunchFallbackPath launches a file untracked (fallback mode).
func (s *Service) LaunchFallback(ctx context.Context, path string) error {
	return s.opts.LaunchFallback(ctx, path)
}

// DefaultLaunchFallback launches a file with the OS default handler.
func DefaultLaunchFallback(ctx context.Context, path string) error {
	return defaultLaunchFallback(ctx, path)
}
