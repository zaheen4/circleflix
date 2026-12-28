package playback

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zaheen4/circleflix/internal/config"
	"github.com/zaheen4/circleflix/internal/db"
	"github.com/zaheen4/circleflix/internal/db/sqlc"
)

type fakeProc struct {
	release chan struct{}
	once    sync.Once
	argv    []string
}

func newFakeProc(argv []string) *fakeProc { return &fakeProc{release: make(chan struct{}), argv: argv} }
func (p *fakeProc) Pid() int              { return 0 }
func (p *fakeProc) Terminate() error      { p.finish(); return nil }
func (p *fakeProc) Kill() error           { p.finish(); return nil }
func (p *fakeProc) Wait() error           { <-p.release; return nil }
func (p *fakeProc) Exited() bool {
	select {
	case <-p.release:
		return true
	default:
		return false
	}
}
func (p *fakeProc) finish() { p.once.Do(func() { close(p.release) }) }

type recordSpawn struct {
	mu    sync.Mutex
	procs []*fakeProc
}

func (r *recordSpawn) spawn(argv []string) (Process, error) {
	p := newFakeProc(argv)
	r.mu.Lock()
	r.procs = append(r.procs, p)
	r.mu.Unlock()
	return p, nil
}

func (r *recordSpawn) last() *fakeProc {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.procs) == 0 {
		return nil
	}
	return r.procs[len(r.procs)-1]
}

func (r *recordSpawn) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.procs)
}

type sessionEnv struct {
	root    string
	cfg     *config.Config
	db      *sql.DB
	queries *sqlc.Queries
	spawn   *recordSpawn
}

func newSessionEnv(t *testing.T, mode string) *sessionEnv {
	t.Helper()
	root := t.TempDir()
	cfg := &config.Config{
		ConfigDir:   filepath.Join(root, "config"),
		StateDir:    filepath.Join(root, "state"),
		LibraryPath: filepath.Join(root, "library"),
		Port:        18765,
		PlayerMode:  mode,
	}
	if err := os.MkdirAll(cfg.LibraryPath, 0o755); err != nil {
		t.Fatal(err)
	}
	dbPath := filepath.Join(root, "state", "test.db")
	if err := os.MkdirAll(filepath.Dir(dbPath), 0o755); err != nil {
		t.Fatal(err)
	}
	sqldb, err := db.Open(context.Background(), dbPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sqldb.Close() })
	return &sessionEnv{root: root, cfg: cfg, db: sqldb, queries: sqlc.New(sqldb), spawn: &recordSpawn{}}
}

func (e *sessionEnv) seedEpisode(t *testing.T, titleName string, number int64, progress int64, runtime int64) sqlc.Episode {
	t.Helper()
	ctx := context.Background()
	title, err := e.queries.InsertTitle(ctx, sqlc.InsertTitleParams{Kind: "tv", Name: titleName, Genres: `["Drama"]`})
	if err != nil {
		t.Fatal(err)
	}
	ep, err := e.queries.InsertEpisode(ctx, sqlc.InsertEpisodeParams{
		TitleID: title.ID, SeasonNumber: sql.NullInt64{Int64: 1, Valid: true},
		Number:          sql.NullInt64{Int64: number, Valid: true},
		Name:            sql.NullString{String: fmt.Sprintf("Ep%d", number), Valid: true},
		Filename:        sql.NullString{String: fmt.Sprintf("ep%d.mkv", number), Valid: true},
		ProgressSeconds: progress,
		RuntimeSeconds:  sql.NullInt64{Int64: runtime, Valid: true},
		Status:          "downloaded",
	})
	if err != nil {
		t.Fatal(err)
	}
	return ep
}

func (e *sessionEnv) service(opts Options) *Service {
	if opts.Spawn == nil {
		opts.Spawn = e.spawn.spawn
	}
	if opts.PollInterval == 0 {
		opts.PollInterval = 2 * time.Millisecond
	}
	if opts.TerminateTimeout == 0 {
		opts.TerminateTimeout = time.Second
	}
	if opts.Logger == nil {
		opts.Logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	if opts.DB == nil {
		opts.DB = e.db
	}
	if opts.Probes.Which == nil {
		opts.Probes.Which = func(name string) (string, error) {
			switch name {
			case "vlc":
				return "/usr/bin/vlc", nil
			case "mpv":
				return "/usr/bin/mpv", nil
			default:
				return "", fmt.Errorf("not found: %s", name)
			}
		}
	}
	if opts.Probes.Exists == nil {
		opts.Probes.Exists = func(string) bool { return false }
	}
	if opts.Probes.MimeQuery == nil {
		opts.Probes.MimeQuery = func(string) string { return "" }
	}
	if opts.Probes.EnvLookup == nil {
		opts.Probes.EnvLookup = func(string) (string, bool) { return "", false }
	}
	return NewService(e.cfg, e.queries, opts)
}

func waitSession(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(2 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func f64p(f float64) *float64 { return &f }
func i64p(n int64) *int64     { return &n }
func strp2(s string) *string  { return &s }

func TestComputeResumeSeconds(t *testing.T) {
	t.Parallel()
	cases := []struct {
		progress, runtime, want int64
	}{
		{0, 1000, 0},
		{29, 1000, 0},
		{30, 1000, 30},
		{500, 1000, 500},
		{919, 1000, 919},
		{920, 1000, 0},
		{500, 0, 500},
	}
	for _, tt := range cases {
		var rt *int64
		if tt.runtime != 0 {
			rt = &tt.runtime
		}
		if got := ComputeResumeSeconds(tt.progress, rt); got != tt.want {
			t.Errorf("resume(%d,%d) = %d, want %d", tt.progress, tt.runtime, got, tt.want)
		}
	}
}

func TestServicePlayVLCResumePersistFinalizeHook(t *testing.T) {
	t.Parallel()
	env := newSessionEnv(t, "vlc")
	ep := env.seedEpisode(t, "Show", 1, 100, 1000)
	hook := make(chan int64, 4)
	var mu sync.Mutex
	calls := 0
	svc := env.service(Options{
		OnEpisodeWatched: func(id int64) { hook <- id },
		VLCStatus: func(ctx context.Context, s *Session) (Position, error) {
			mu.Lock()
			defer mu.Unlock()
			calls++
			if calls == 1 {
				return Position{Position: f64p(200), Duration: i64p(1000), KeyString: strp2("/media/ep1.mkv")}, nil
			}
			return Position{Position: f64p(950), Duration: i64p(1000), KeyString: strp2("/media/ep1.mkv")}, nil
		},
	})
	defer func() { _ = svc.Shutdown(context.Background()) }()
	result, err := svc.Play(context.Background(), ep.ID, "/media/ep1.mkv")
	if err != nil {
		t.Fatal(err)
	}
	if result.Mode != "vlc" || result.ResumedFrom != 100 {
		t.Errorf("result = %+v, want vlc resumed 100", result)
	}
	proc := env.spawn.last()
	if proc == nil {
		t.Fatal("no process spawned")
	}
	joined := ""
	for _, a := range proc.argv {
		joined += a + " "
	}
	for _, want := range []string{"/usr/bin/vlc", "--extraintf http", "--http-host=127.0.0.1", "--start-time 100", "--qt-continue=0", "--no-one-instance", "--", "/media/ep1.mkv"} {
		if !strings.Contains(joined, want) {
			t.Errorf("argv %q missing %q", joined, want)
		}
	}
	if !strings.Contains(joined, "--http-password=") {
		t.Errorf("argv missing http password: %q", joined)
	}
	waitSession(t, "progress persisted 200", func() bool {
		got, err := env.queries.GetEpisode(context.Background(), ep.ID)
		return err == nil && got.ProgressSeconds >= 200
	})
	proc.finish()
	select {
	case watchedID := <-hook:
		if watchedID != ep.ID {
			t.Errorf("hook episode = %d, want %d", watchedID, ep.ID)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("watched hook not fired after >=92% finalize")
	}
	got, _ := env.queries.GetEpisode(context.Background(), ep.ID)
	if !got.WatchedAt.Valid {
		t.Error("episode not marked watched after 95% finalize")
	}
	// Hook fires exactly once.
	select {
	case extra := <-hook:
		t.Errorf("hook fired again for episode %d", extra)
	case <-time.After(80 * time.Millisecond):
	}
}

func TestServiceBroadcastsActiveSnapshots(t *testing.T) {
	t.Parallel()
	env := newSessionEnv(t, "vlc")
	ep := env.seedEpisode(t, "Show", 1, 0, 1000)
	svc := env.service(Options{
		VLCStatus: func(ctx context.Context, s *Session) (Position, error) {
			return Position{Position: f64p(200), Duration: i64p(1000), KeyString: strp2("/media/ep1.mkv")}, nil
		},
	})
	defer func() { _ = svc.Shutdown(context.Background()) }()
	sub := svc.Subscribe()
	defer svc.Unsubscribe(sub)

	if _, err := svc.Play(context.Background(), ep.ID, "/media/ep1.mkv"); err != nil {
		t.Fatal(err)
	}
	proc := env.spawn.last()
	if proc == nil {
		t.Fatal("no process spawned")
	}
	collect := func(what string, match func(*SessionSnapshot) bool) {
		t.Helper()
		deadline := time.After(3 * time.Second)
		for {
			select {
			case snap := <-sub.Ch:
				if match(snap) {
					return
				}
			case <-sub.Dropped:
				t.Fatalf("subscriber dropped while waiting for %s", what)
			case <-deadline:
				t.Fatalf("timed out waiting for %s snapshot", what)
			}
		}
	}
	// Start snapshot, then a persisted-progress snapshot.
	collect("start", func(snap *SessionSnapshot) bool {
		return snap != nil && snap.EpisodeID == ep.ID && snap.Player == "vlc"
	})
	collect("persisted progress", func(snap *SessionSnapshot) bool {
		return snap != nil && snap.PositionSeconds != nil && *snap.PositionSeconds == 200
	})
	proc.finish()
	collect("end", func(snap *SessionSnapshot) bool { return snap == nil })
	if svc.Active() != nil {
		t.Fatal("active session still registered after exit")
	}
}

func TestServicePlayFallback(t *testing.T) {
	t.Parallel()
	env := newSessionEnv(t, "none")
	ep := env.seedEpisode(t, "Show", 1, 0, 100)
	var launched []string
	svc := env.service(Options{
		LaunchFallback: func(ctx context.Context, path string) error {
			launched = append(launched, path)
			return nil
		},
	})
	defer func() { _ = svc.Shutdown(context.Background()) }()
	result, err := svc.Play(context.Background(), ep.ID, "/media/ep1.mkv")
	if err != nil {
		t.Fatal(err)
	}
	if result.Mode != "fallback" {
		t.Errorf("mode = %q, want fallback", result.Mode)
	}
	if len(launched) != 1 || launched[0] != "/media/ep1.mkv" {
		t.Errorf("launched = %v", launched)
	}
	if env.spawn.count() != 0 {
		t.Errorf("spawned tracked processes = %d, want 0", env.spawn.count())
	}
	if svc.Active() != nil {
		t.Error("fallback must not create a tracked session")
	}
}

func TestServicePlaylistAdvanceAndSustained(t *testing.T) {
	t.Parallel()
	env := newSessionEnv(t, "vlc")
	ep1 := env.seedEpisode(t, "Show", 1, 0, 1000)
	ctx := context.Background()
	titleID := ep1.TitleID
	ep2, err := env.queries.InsertEpisode(ctx, sqlc.InsertEpisodeParams{
		TitleID: titleID, SeasonNumber: sql.NullInt64{Int64: 1, Valid: true},
		Number:         sql.NullInt64{Int64: 2, Valid: true},
		Name:           sql.NullString{String: "Ep2", Valid: true},
		Filename:       sql.NullString{String: "ep2.mkv", Valid: true},
		RuntimeSeconds: sql.NullInt64{Int64: 1000, Valid: true},
		Status:         "downloaded",
	})
	if err != nil {
		t.Fatal(err)
	}
	hook := make(chan int64, 4)
	var mu sync.Mutex
	calls := 0
	svc := env.service(Options{
		OnEpisodeWatched: func(id int64) { hook <- id },
		VLCStatus: func(ctx context.Context, s *Session) (Position, error) {
			mu.Lock()
			defer mu.Unlock()
			calls++
			switch {
			case calls == 1:
				return Position{Position: f64p(500), Duration: i64p(1000), KeyString: strp2("/media/ep1.mkv")}, nil
			case calls <= 3:
				// Implausible jump to ep2 mid-episode: rejected twice
				// (needs sustained count 2 to accept on the 2nd).
				return Position{Position: f64p(500), Duration: i64p(1000), KeyString: strp2("/media/ep2.mkv")}, nil
			default:
				return Position{Position: f64p(510), Duration: i64p(1000), KeyString: strp2("/media/ep2.mkv")}, nil
			}
		},
	})
	defer func() { _ = svc.Shutdown(context.Background()) }()
	result, err := svc.PlayPlaylist(ctx, []PlaylistItem{
		{EpisodeID: ep1.ID, Path: "/media/ep1.mkv"},
		{EpisodeID: ep2.ID, Path: "/media/ep2.mkv"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.PlayerEpisodesStarted != 2 {
		t.Errorf("started = %d, want 2", result.PlayerEpisodesStarted)
	}
	waitSession(t, "advance to ep2", func() bool {
		active := svc.Active()
		return active != nil && active.EpisodeID == ep2.ID
	})
	// ep1 finalized from its own last position (500/1000 = not watched,
	// progress kept since >= 30s).
	got1, _ := env.queries.GetEpisode(ctx, ep1.ID)
	if got1.ProgressSeconds != 500 {
		t.Errorf("ep1 progress after advance = %d, want 500", got1.ProgressSeconds)
	}
	if got1.WatchedAt.Valid {
		t.Error("ep1 marked watched at 50%")
	}
	select {
	case id := <-hook:
		t.Errorf("hook fired unexpectedly for episode %d", id)
	default:
	}
}

func TestServicePlaySameEpisodeRefocusesInsteadOfRespawning(t *testing.T) {
	t.Parallel()
	env := newSessionEnv(t, "vlc")
	ctx := context.Background()
	ep := env.seedEpisode(t, "Show", 1, 100, 1000)
	focus := make(chan int, 4)
	svc := env.service(Options{
		FocusWindow: func(pid int) { focus <- pid },
		VLCStatus: func(ctx context.Context, s *Session) (Position, error) {
			return Position{Position: f64p(10), Duration: i64p(1000)}, nil
		},
	})
	defer func() { _ = svc.Shutdown(context.Background()) }()

	first, err := svc.Play(ctx, ep.ID, "/media/ep1.mkv")
	if err != nil {
		t.Fatal(err)
	}
	if first.AlreadyPlaying || first.Mode != "vlc" || first.ResumedFrom != 100 {
		t.Fatalf("first play = %+v, want fresh vlc resumed 100", first)
	}
	select {
	case <-focus:
	case <-time.After(2 * time.Second):
		t.Fatal("initial window activation not called")
	}
	second, err := svc.Play(ctx, ep.ID, "/media/ep1.mkv")
	if err != nil {
		t.Fatal(err)
	}
	if !second.AlreadyPlaying || second.Mode != "vlc" || second.ResumedFrom != 100 {
		t.Fatalf("repeat play = %+v, want already playing vlc resumed 100", second)
	}
	select {
	case <-focus:
	case <-time.After(2 * time.Second):
		t.Fatal("repeat play did not refocus existing window")
	}
	if n := env.spawn.count(); n != 1 {
		t.Fatalf("spawned processes = %d, want 1 (no relaunch)", n)
	}
	if active := svc.Active(); active == nil || active.EpisodeID != ep.ID {
		t.Fatalf("active = %+v, want episode %d", active, ep.ID)
	}
}

func TestServiceSupersededPlaySkipsStopAndSpawn(t *testing.T) {
	t.Parallel()
	env := newSessionEnv(t, "vlc")
	ctx := context.Background()
	ep1 := env.seedEpisode(t, "Show", 1, 0, 1000)
	ep2 := env.seedEpisode(t, "Show", 2, 0, 1000)
	ep3 := env.seedEpisode(t, "Show", 3, 0, 1000)

	spawnEntered := make(chan struct{})
	releaseSpawn := make(chan struct{})
	var mu sync.Mutex
	var procs []*fakeProc
	spawn := func(argv []string) (Process, error) {
		p := newFakeProc(argv)
		mu.Lock()
		procs = append(procs, p)
		first := len(procs) == 1
		mu.Unlock()
		if first {
			close(spawnEntered)
			<-releaseSpawn
		}
		return p, nil
	}
	svc := env.service(Options{
		Spawn:       spawn,
		FocusWindow: func(int) {},
		VLCStatus: func(ctx context.Context, s *Session) (Position, error) {
			return Position{Position: f64p(10), Duration: i64p(1000)}, nil
		},
	})
	defer func() { _ = svc.Shutdown(context.Background()) }()

	resultA := make(chan error, 1)
	go func() {
		_, err := svc.Play(ctx, ep1.ID, "/media/ep1.mkv")
		resultA <- err
	}()
	select {
	case <-spawnEntered:
	case <-time.After(2 * time.Second):
		t.Fatal("first play never entered spawn")
	}
	resultB := make(chan error, 1)
	resultC := make(chan error, 1)
	go func() {
		_, err := svc.Play(ctx, ep2.ID, "/media/ep2.mkv")
		resultB <- err
	}()
	go func() {
		_, err := svc.Play(ctx, ep3.ID, "/media/ep3.mkv")
		resultC <- err
	}()
	waitSession(t, "both later plays queued", func() bool {
		return svc.playSeq.Load() >= 3
	})
	close(releaseSpawn)

	collect := func(name string, ch <-chan error) error {
		t.Helper()
		select {
		case err := <-ch:
			return err
		case <-time.After(3 * time.Second):
			t.Fatalf("%s did not return", name)
			return nil
		}
	}
	if err := collect("first", resultA); err != nil {
		t.Fatalf("first play: %v", err)
	}
	errs := []error{collect("second", resultB), collect("third", resultC)}
	superseded := 0
	succeeded := 0
	for _, err := range errs {
		switch {
		case err == nil:
			succeeded++
		case errors.Is(err, ErrPlaySuperseded):
			superseded++
		default:
			t.Fatalf("queued play unexpected error: %v", err)
		}
	}
	if superseded != 1 || succeeded != 1 {
		t.Fatalf("queued results superseded=%d succeeded=%d, want 1 and 1 (errs=%v)", superseded, succeeded, errs)
	}
	mu.Lock()
	gotProcs := append([]*fakeProc(nil), procs...)
	mu.Unlock()
	if len(gotProcs) != 2 {
		t.Fatalf("spawned processes = %d, want 2 (first + newest)", len(gotProcs))
	}
	running := 0
	for _, p := range gotProcs {
		if !p.Exited() {
			running++
		}
	}
	if running != 1 {
		t.Fatalf("running procs = %d, want exactly 1", running)
	}
	if active := svc.Active(); active == nil {
		t.Fatal("no active session after superseded plays")
	}
}

func TestServiceConcurrentPlaySingleSession(t *testing.T) {
	t.Parallel()
	env := newSessionEnv(t, "vlc")
	ctx := context.Background()
	ep1 := env.seedEpisode(t, "Show", 1, 0, 1000)
	ep2, err := env.queries.InsertEpisode(ctx, sqlc.InsertEpisodeParams{
		TitleID: ep1.TitleID, SeasonNumber: sql.NullInt64{Int64: 1, Valid: true},
		Number:         sql.NullInt64{Int64: 2, Valid: true},
		Name:           sql.NullString{String: "Ep2", Valid: true},
		Filename:       sql.NullString{String: "ep2.mkv", Valid: true},
		RuntimeSeconds: sql.NullInt64{Int64: 1000, Valid: true},
		Status:         "downloaded",
	})
	if err != nil {
		t.Fatal(err)
	}
	svc := env.service(Options{
		FocusWindow: func(int) {},
		VLCStatus: func(ctx context.Context, s *Session) (Position, error) {
			return Position{Position: f64p(10), Duration: i64p(1000)}, nil
		},
	})
	defer func() { _ = svc.Shutdown(context.Background()) }()

	var wg sync.WaitGroup
	errs := make([]error, 2)
	eps := []int64{ep1.ID, ep2.ID}
	paths := []string{"/media/ep1.mkv", "/media/ep2.mkv"}
	for i := range eps {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, errs[i] = svc.Play(ctx, eps[i], paths[i])
		}(i)
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil && !errors.Is(err, ErrPlaySuperseded) {
			t.Fatalf("concurrent play %d: %v", i, err)
		}
	}
	if n := env.spawn.count(); n < 1 || n > 2 {
		t.Fatalf("spawned processes = %d, want 1 or 2 (at most one per request)", n)
	}
	procs := env.spawn.procs
	// Exactly one proc still running: the registered session's proc.
	running := 0
	var runningPath string
	for _, p := range procs {
		if !p.Exited() {
			running++
			runningPath = p.argv[len(p.argv)-1]
		}
	}
	if running != 1 {
		t.Fatalf("running procs = %d, want exactly 1 (no orphan)", running)
	}
	active := svc.Active()
	if active == nil {
		t.Fatal("no active session after concurrent plays")
	}
	wantPath := paths[0]
	if active.EpisodeID == ep2.ID {
		wantPath = paths[1]
	}
	if runningPath != wantPath {
		t.Errorf("running proc path = %q, want active episode path %q", runningPath, wantPath)
	}
}

func TestServiceStopFinalizesWithCanceledRequestContext(t *testing.T) {
	t.Parallel()
	env := newSessionEnv(t, "vlc")
	ep := env.seedEpisode(t, "Show", 1, 100, 1000)
	svc := env.service(Options{
		FocusWindow: func(int) {},
		VLCStatus: func(ctx context.Context, s *Session) (Position, error) {
			return Position{Position: f64p(10), Duration: i64p(1000)}, nil
		},
	})
	if _, err := svc.Play(context.Background(), ep.ID, "/media/ep1.mkv"); err != nil {
		t.Fatal(err)
	}
	proc := env.spawn.last()
	if proc == nil {
		t.Fatal("no process spawned")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	svc.mu.Lock()
	svc.stopSessionLocked(ctx, svc.session.Load())
	svc.mu.Unlock()
	if !proc.Exited() {
		t.Error("player process still running after stop with canceled context")
	}
	if svc.Active() != nil {
		t.Error("active session still registered after stop with canceled context")
	}
}

func TestServiceStuckFetcherFinalizePrompt(t *testing.T) {
	// G4-05: a fetcher hung beyond the poll tick must not block exit
	// finalization; the session clears promptly after process exit.
	t.Parallel()
	env := newSessionEnv(t, "vlc")
	ep := env.seedEpisode(t, "Show", 1, 100, 1000)
	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	svc := env.service(Options{
		VLCStatus: func(ctx context.Context, s *Session) (Position, error) {
			select {
			case entered <- struct{}{}:
			default:
			}
			<-release // ignores ctx: hung transport seam
			return Position{Position: f64p(10), Duration: i64p(1000)}, nil
		},
	})
	defer close(release)
	defer func() { _ = svc.Shutdown(context.Background()) }()
	if _, err := svc.Play(context.Background(), ep.ID, "/media/ep1.mkv"); err != nil {
		t.Fatal(err)
	}
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("fetcher never entered")
	}
	proc := env.spawn.last()
	if proc == nil {
		t.Fatal("no process spawned")
	}
	proc.finish()
	waitSession(t, "session cleared after stuck fetch + proc exit", func() bool {
		return svc.Active() == nil
	})
	start := time.Now()
	if err := svc.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Errorf("shutdown with abandoned stuck fetch took %v, want prompt", elapsed)
	}
	// Progress untouched (no poll was ever attributed).
	got, _ := env.queries.GetEpisode(context.Background(), ep.ID)
	if got.ProgressSeconds != 100 {
		t.Errorf("progress = %d, want saved 100 preserved", got.ProgressSeconds)
	}
}
