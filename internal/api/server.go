package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"

	"github.com/zaheen4/circleflix/internal/config"
	"github.com/zaheen4/circleflix/internal/db/sqlc"
	"github.com/zaheen4/circleflix/internal/downloads"
	"github.com/zaheen4/circleflix/internal/metadata"
	"github.com/zaheen4/circleflix/internal/playback"
	"github.com/zaheen4/circleflix/internal/scraper"
	"github.com/zaheen4/circleflix/internal/streaming"
)

// Deps carries the server's dependencies. Tests inject fakes through
// these fields; nil fields fall back to production defaults where safe.
type Deps struct {
	Port    int
	Config  *config.Config
	Queries *sqlc.Queries
	Logger  *slog.Logger
	// AppVersion is the tag-stamped build version ("dev" sentinel
	// for unstamped dev builds, which never prompt for updates).
	AppVersion string
	// Platform mirrors sys.platform ("linux", "win32", ...).
	Platform    string
	QueuePaused func() bool
	TVmaze      *metadata.TVmazeClient
	TMDB        *metadata.TMDBClient
	Scraper     *scraper.Client
	// DetectPlayer overrides player discovery; nil uses the PATH stage.
	DetectPlayer func(mode, playerPath string) playback.Detected
	// DetectAllPlayers overrides the per-mode probe-all used by the
	// Settings detections list; nil uses playback.DetectAll.
	DetectAllPlayers func(playerPath string) []playback.PlayerCandidate
	// Worker is the downloads worker; nil disables download writes/SSE.
	Worker *downloads.Worker
	// Restart relaunches the process (settings that only apply after a
	// restart); nil disables POST /api/system/restart.
	Restart func()
	// Playback is the host-playback service; constructed from
	// Config/Queries/Worker when nil and Config is present.
	Playback *playback.Service
	// StreamCache is the built-in player remux cache manager.
	StreamCache *streaming.Manager
	// DB enables transactional writes in playback finalization.
	DB *sql.DB
	// ReadOnlyDB marks a downgrade open (database newer than this
	// binary): writes are refused at the HTTP layer with a plain
	// message on top of the SQLite-level query_only guard.
	ReadOnlyDB bool
	// DBSchemaVersion / DBLatestKnown describe the opened schema
	// for /api/system/status (0 when unknown).
	DBSchemaVersion int
	DBLatestKnown   int
	// OpenFile launches the OS default handler (episode /open);
	// nil uses the playback package fallback launcher.
	OpenFile func(path string) error
	// PickFolder is the native folder-dialog seam (settings pick);
	// nil uses the platform picker.
	PickFolder func(startDir string) (*string, error)
	// PlayerTestRunner probes `<binary> --version` for settings player
	// test; nil runs the real command with a 3s bound.
	PlayerTestRunner func(binary string) (stdout, stderr string, exitCode int, err error)
}

// Server is the HTTP API surface. JSON CRUD operations are Huma
// operations on the stdlib mux (humago adapter); streaming/SSE/download
// live endpoints stay hand-rolled stdlib handlers (later phases).
type Server struct {
	deps       Deps
	humaAPI    huma.API
	settingsMu sync.Mutex
	// restartRequired is set by settings PATCHes that only apply after
	// a process restart (player, library path, TMDB key).
	restartRequired atomic.Bool
	// metadataApplyMu serializes candidate application (collision
	// check + write) across the match endpoint and add-time
	// auto-match, since external IDs have no unique index to guard
	// the check-then-apply sequence.
	metadataApplyMu sync.Mutex
	// enrichRunning tracks in-flight lazy enrichment runs per title
	// ID. Per-instance (not package-global) so parallel test servers
	// with colliding title IDs cannot block each other.
	enrichRunning sync.Map

	// installer tracks the single in-flight in-app update install
	// (download progress and outcome) behind the status endpoint.
	installer updateInstallTracker

	// detectCache memoizes player detection (it shells out to
	// xdg-mime/LookPath probes); inputs are the configured mode+path,
	// so a key change re-detects.
	detectMu  sync.Mutex
	detectKey string
	detectVal playback.Detected
	detectOK  bool
	detectAt  time.Time
	// detectSeq/detectStoredSeq order concurrent probes: a probe
	// that started earlier must never overwrite a fresher result.
	detectSeq          uint64
	detectStoredSeq    uint64
	detectAllSeq       uint64
	detectAllStoredSeq uint64

	// detectAllCache memoizes the probe-all list for the settings
	// detections endpoint under the same TTL; keyed by player path.
	detectAllKey string
	detectAllVal []playback.PlayerCandidate
	detectAllOK  bool
	detectAllAt  time.Time
}

// NewServer builds a Server from deps, applying defaults.
func NewServer(deps Deps) *Server {
	s := &Server{deps: deps}
	if s.deps.Logger == nil {
		s.deps.Logger = slog.Default()
	}
	if s.deps.AppVersion == "" {
		s.deps.AppVersion = "dev"
	}
	if s.deps.Platform == "" {
		s.deps.Platform = platformName()
	}
	if s.deps.TVmaze == nil {
		s.deps.TVmaze = &metadata.TVmazeClient{}
	}
	if s.deps.TMDB == nil {
		tmdb := &metadata.TMDBClient{Logger: s.deps.Logger}
		if deps.Config != nil {
			tmdb.APIKey = deps.Config.TMDBAPIKey
		}
		s.deps.TMDB = tmdb
	}
	if s.deps.Scraper == nil {
		s.deps.Scraper = scraper.NewClient()
	}
	if s.deps.Playback == nil && deps.Config != nil && deps.Queries != nil {
		var hook func(int64)
		if deps.Worker != nil && deps.Queries != nil {
			hook = func(episodeID int64) {
				if ep, err := deps.Queries.GetEpisode(context.Background(), episodeID); err == nil {
					deps.Worker.NotifyWatched(context.Background(), ep.TitleID)
				}
			}
		}
		s.deps.Playback = playback.NewService(deps.Config, deps.Queries, playback.Options{
			DB:               deps.DB,
			OnEpisodeWatched: hook,
			Logger:           s.deps.Logger,
			Probes:           playback.Probes{FrozenExeDir: executableDir()},
		})
	}
	if s.deps.StreamCache == nil && deps.Config != nil {
		s.deps.StreamCache = streaming.NewManager(streamingOptions(deps))
	}
	if s.deps.QueuePaused == nil && deps.Worker != nil {
		s.deps.QueuePaused = deps.Worker.QueuePaused
	}
	if s.deps.DetectPlayer == nil {
		s.deps.DetectPlayer = func(mode, playerPath string) playback.Detected {
			return playback.DetectDetailed(mode, playerPath, playback.Probes{FrozenExeDir: executableDir()})
		}
	}
	return s
}

// executableDir is the running binary's directory. The Go binary is
// always a packaged executable, so its directory is the bundled-tools
// root (Python checks the PyInstaller frozen exe dir).
var executableDir = func() string {
	exe, err := os.Executable()
	if err != nil {
		return ""
	}
	return filepath.Dir(exe)
}

func runtimeGOOS() string { return runtime.GOOS }

func platformName() string {
	if runtime.GOOS == "windows" {
		return "win32"
	}
	return runtime.GOOS
}

// NewMux is the minimal mux: health + JSON 404 + SPA only.
func NewMux(port int, webFS fs.FS, logger *slog.Logger) http.Handler {
	return NewServer(Deps{Port: port, Logger: logger}).Handler(webFS)
}

// Handler builds the root handler: Huma operations, thumb proxy, API
// 404 catch-all, and SPA fallback, wrapped in the origin guard.
func (s *Server) Handler(webFS fs.FS) http.Handler {
	mux := http.NewServeMux()

	humaConfig := huma.DefaultConfig("CircleFlix", s.deps.AppVersion)
	// Disable the schema-link transformer: responses must not gain
	// $schema fields (Python parity).
	humaConfig.CreateHooks = nil
	humaConfig.OpenAPIPath = "/openapi"
	docsPath := "/docs"
	humaConfig.DocsPath = docsPath
	humaAPI := humago.New(mux, humaConfig)
	s.humaAPI = humaAPI

	registerHealth(humaAPI, s)
	if s.deps.Queries != nil {
		registerLibrary(humaAPI, s)
		registerHome(humaAPI, s)
		registerEpisodePatch(humaAPI, s)
		registerLibraryWrites(humaAPI, s)
		registerImports(humaAPI, s)
		registerMetadataEndpoints(humaAPI, s)
		registerDownloadsRead(humaAPI, s)
		registerCandidates(humaAPI, s)
		registerUnifiedSearch(humaAPI, s)
	}
	if s.deps.Config != nil {
		registerSettings(humaAPI, s)
		registerSettingsExtra(humaAPI, s)
		registerOnboarding(humaAPI, s)
		registerUpdateInstall(humaAPI, s)
		mux.HandleFunc("/api/sources/thumb", s.thumbHandler)
		registerPosters(mux, s)
	}
	if s.deps.Worker != nil {
		mux.HandleFunc("/api/library/migration", s.libraryMigrationHandler)
		mux.HandleFunc("/api/library/migration/cancel", s.libraryMigrationCancelHandler)
		registerDownloadsWrite(humaAPI, s)
		mux.HandleFunc("/api/downloads/stream", s.downloadsStreamHandler)
		mux.HandleFunc("/api/downloads/{job_id}/move-position", s.downloadMovePositionHandler)
	}
	if s.deps.Config != nil {
		mux.HandleFunc("/api/system/status", s.systemStatusHandler)
		mux.HandleFunc("/api/system/restart", s.systemRestartHandler)
		mux.HandleFunc("/api/user-prefs", s.userPrefsHandler)
		mux.HandleFunc("/api/settings/player/detections", s.playerDetectionsHandler)
	}
	if s.deps.Playback != nil {
		registerPlayback(humaAPI, s)
		mux.HandleFunc("/api/playback/stream", s.playbackStreamHandler)
	}
	if s.deps.StreamCache != nil {
		registerStreamingTracks(humaAPI, s)
		registerStreamingRoutes(mux, s)
		registerOrphansRoutes(mux, s)
	}
	registerSources(humaAPI, s)

	mux.HandleFunc("/api", notFoundStdlib)
	mux.HandleFunc("/api/", notFoundStdlib)
	mux.HandleFunc("/", spaHandler(webFS))

	lan := s.deps.Config != nil && s.deps.Config.LAN
	return requestLog(s.deps.Logger, securityHeaders(hostGuard(lan, readOnlyGuard(s.deps.ReadOnlyDB, originGuard(lan, emptyTitlesQueryGuard(mux))))))
}

// readOnlyGuard refuses every non-read request in a downgrade
// (read-only) open with one plain-language message, before routing.
func readOnlyGuard(readOnly bool, next http.Handler) http.Handler {
	if !readOnly {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet, http.MethodHead, http.MethodOptions:
			next.ServeHTTP(w, r)
		default:
			writeJSON(w, http.StatusServiceUnavailable, notFoundBody{Detail: "This library was upgraded by a newer CircleFlix. Update CircleFlix to make changes."})
		}
	})
}

// securityHeaders sets conservative response hardening headers on
// every response (API, posters, SPA). CSP is deliberately not set:
// the player relies on blob workers and same-origin media, and a
// half-right policy would break playback silently.
func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "no-referrer")
		next.ServeHTTP(w, r)
	})
}

// logResponseWriter captures the status code for request logging
// while preserving Flush (SSE handlers) and unwrapping for
// http.ResponseController users.
type logResponseWriter struct {
	http.ResponseWriter
	status int
}

func (w *logResponseWriter) WriteHeader(status int) {
	w.status = status
	w.ResponseWriter.WriteHeader(status)
}

func (w *logResponseWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (w *logResponseWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// requestLog logs one line per request: failures (>=400) at WARN,
// slow successes (>2s) at INFO, routine successes at DEBUG. Python's
// uvicorn access-logged every request; the Go server previously
// logged only lifecycle lines, leaving bug reports with no
// request trail to triage from.
func requestLog(logger *slog.Logger, next http.Handler) http.Handler {
	if logger == nil {
		logger = slog.Default()
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rec := &logResponseWriter{ResponseWriter: w}
		next.ServeHTTP(rec, r)
		status := rec.status
		if status == 0 {
			status = http.StatusOK
		}
		args := []any{
			"method", r.Method,
			"path", r.URL.Path,
			"status", status,
			"duration_ms", time.Since(start).Milliseconds(),
		}
		switch {
		case status >= 400:
			// Only the explicit HLS-not-ready transient (503 +
			// X-CircleFlix-HLS-Not-Ready marker set by the playlist
			// handler when no segment exists yet) demotes to DEBUG;
			// genuine 503s (ffmpeg unavailable, setup failures)
			// stay at WARN.
			if status == http.StatusServiceUnavailable && rec.Header().Get("X-CircleFlix-HLS-Not-Ready") == "1" {
				logger.Debug("request", args...)
			} else {
				logger.Warn("request", args...)
			}
		case time.Since(start) > 2*time.Second:
			logger.Info("request", args...)
		default:
			logger.Debug("request", args...)
		}
	})
}

// emptyTitlesQueryGuard rejects present-but-empty filter/sort/kind
// values on GET /api/titles. Huma v2 cannot distinguish an absent
// query param from an empty one (pointer params panic at
// registration), while Python treats "" as an invalid value: kind
// fails framework validation (422) before the handler, filter/sort
// fail handler validation (400) in that order.
func emptyTitlesQueryGuard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/api/titles" {
			present := func(name string) bool {
				values, ok := r.URL.Query()[name]
				return ok && len(values) > 0 && values[0] == ""
			}
			switch {
			case present("kind"):
				writeJSON(w, http.StatusUnprocessableEntity, notFoundBody{Detail: "Invalid kind ''; expected one of ('tv', 'movie')"})
				return
			case present("filter"):
				writeJSON(w, http.StatusBadRequest, notFoundBody{Detail: fmt.Sprintf("Invalid filter ''; expected one of %s", tupleRepr(titleFilters))})
				return
			case present("sort"):
				writeJSON(w, http.StatusBadRequest, notFoundBody{Detail: fmt.Sprintf("Invalid sort ''; expected one of %s", tupleRepr(titleSorts))})
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

// GenerateOpenAPI builds the handler and returns the OpenAPI 3.1 JSON
// document. Regenerate the committed artifact with:
//
//	CIRCLEFLIX_WRITE_OPENAPI=1 go test ./internal/api/ -run TestWriteOpenAPIArtifact
func (s *Server) GenerateOpenAPI(webFS fs.FS) ([]byte, error) {
	_ = s.Handler(webFS)
	data, err := json.MarshalIndent(s.humaAPI.OpenAPI(), "", "  ")
	if err != nil {
		return nil, fmt.Errorf("marshal openapi: %w", err)
	}
	return append(data, '\n'), nil
}

type notFoundBody struct {
	Detail string `json:"detail"`
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	data, err := json.Marshal(v)
	if err != nil {
		http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(data)
	_, _ = w.Write([]byte("\n"))
}

func notFoundStdlib(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusNotFound, notFoundBody{Detail: "Not Found"})
}

// registerPosters mounts <state>/posters at /posters/, mirroring the
// Python StaticFiles mount: the frontend loads every artwork image
// from /posters/<basename> using the basename of a stored relpath
// such as "data/posters/tvmaze-1871.jpg".
func registerPosters(mux *http.ServeMux, s *Server) {
	root := s.deps.Config.PostersDir()
	if root == "" {
		return
	}
	if err := os.MkdirAll(root, 0o755); err != nil {
		s.deps.Logger.Warn("cannot create posters dir", "error", err)
		return
	}
	mux.HandleFunc("/posters/", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			notFoundStdlib(w, r)
			return
		}
		name := strings.TrimPrefix(r.URL.Path, "/posters/")
		if name == "" || name == "." || name == ".." || name != path.Base(name) {
			notFoundStdlib(w, r)
			return
		}
		full := filepath.Join(root, name)
		info, err := os.Stat(full)
		if err != nil || info.IsDir() || !withinResolvedDir(root, full) {
			notFoundStdlib(w, r)
			return
		}
		// Same-name replacements (heal/rematch) must appear
		// promptly: revalidate (cheap 304 on localhost) instead
		// of caching by filename.
		w.Header().Set("Cache-Control", "no-cache")
		http.ServeFile(w, r, full)
	})
}

func spaHandler(webFS fs.FS) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			notFoundStdlib(w, r)
			return
		}
		name := strings.TrimPrefix(path.Clean("/"+r.URL.Path), "/")
		if !isFile(webFS, name) {
			// Python's catch-all 404s asset misses instead of serving
			// the SPA shell for a missing static file.
			if strings.HasPrefix(name, "assets/") {
				notFoundStdlib(w, r)
				return
			}
			name = "index.html"
		}
		if strings.HasPrefix(name, "assets/") {
			// Vite content hashes make filenames immutable per build.
			w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		}
		http.ServeFileFS(w, r, webFS, name)
	}
}

func isFile(fsys fs.FS, name string) bool {
	info, err := fs.Stat(fsys, name)
	return err == nil && !info.IsDir()
}

type healthInput struct{}

type healthOutput struct {
	Body HealthResponse
}

func registerHealth(api huma.API, s *Server) {
	huma.Register(api, huma.Operation{
		OperationID: "health_api_health_get",
		Method:      http.MethodGet,
		Path:        "/api/health",
		Summary:     "Health",
		Tags:        []string{"health"},
	}, func(ctx context.Context, _ *healthInput) (*healthOutput, error) {
		return &healthOutput{Body: HealthResponse{Status: "ok", Port: s.deps.Port}}, nil
	})
}

func streamingOptions(deps Deps) streaming.Options {
	cfg := deps.Config
	opts := streaming.Options{
		CacheDir:      filepath.Join(cfg.StateDir, "stream-cache"),
		MaxBytes:      cfg.StreamCacheMaxBytes,
		MaxAgeSeconds: cfg.StreamCacheMaxAgeSeconds,
		Logger:        deps.Logger,
		ToolOptions: streaming.ToolOptions{
			ExeDir: executableDir(),
			Frozen: true,
		},
	}
	if deps.Queries != nil {
		opts.WatchedIDs = func() []int64 {
			ids, err := deps.Queries.ListWatchedEpisodeIDs(context.Background())
			if err != nil {
				return nil
			}
			return ids
		}
	}
	return opts
}

// detectPlayerTTL bounds how long a memoized detection is trusted
// before re-probing (players can be installed/removed while the
// server runs).
const detectPlayerTTL = 60 * time.Second

// detectPlayerCached returns the memoized DetectPlayer result for
// (mode, playerPath), refreshing on key change or TTL expiry.
func (s *Server) detectPlayerCached(mode, playerPath string) playback.Detected {
	key := mode + "\x00" + playerPath
	s.detectMu.Lock()
	if s.detectOK && s.detectKey == key && time.Since(s.detectAt) < detectPlayerTTL {
		v := s.detectVal
		s.detectMu.Unlock()
		return v
	}
	s.detectSeq++
	mySeq := s.detectSeq
	s.detectMu.Unlock()

	v := s.deps.DetectPlayer(mode, playerPath)

	s.detectMu.Lock()
	if mySeq >= s.detectStoredSeq {
		s.detectKey, s.detectVal, s.detectOK, s.detectAt = key, v, true, time.Now()
		s.detectStoredSeq = mySeq
	}
	s.detectMu.Unlock()
	return v
}

// detectPlayerFresh always re-probes and refreshes the cache —
// used by the settings "test player" action, whose purpose is a
// fresh probe. Probe runs outside the lock; the sequence guard
// keeps an older in-flight probe from overwriting this result.
func (s *Server) detectPlayerFresh(mode, playerPath string) playback.Detected {
	key := mode + "\x00" + playerPath
	s.detectMu.Lock()
	s.detectSeq++
	mySeq := s.detectSeq
	s.detectMu.Unlock()

	v := s.deps.DetectPlayer(mode, playerPath)

	s.detectMu.Lock()
	if mySeq >= s.detectStoredSeq {
		s.detectKey, s.detectVal, s.detectOK, s.detectAt = key, v, true, time.Now()
		s.detectStoredSeq = mySeq
	}
	s.detectMu.Unlock()
	return v
}

// Close stops playback + streaming children (process shutdown seam).
func (s *Server) Close(ctx context.Context) {
	if s.deps.StreamCache != nil {
		s.deps.StreamCache.Shutdown(ctx)
	}
	if s.deps.Playback != nil {
		_ = s.deps.Playback.Shutdown(ctx)
	}
}
