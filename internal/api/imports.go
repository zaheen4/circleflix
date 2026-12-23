package api

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/zaheen4/circleflix/internal/config"
	"github.com/zaheen4/circleflix/internal/db/sqlc"
	"github.com/zaheen4/circleflix/internal/downloads"
	"github.com/zaheen4/circleflix/internal/filemove"
	"github.com/zaheen4/circleflix/internal/scraper"
	"github.com/zaheen4/circleflix/internal/streaming"
)

const (
	// DefaultScanPath mirrors imports.DEFAULT_SCAN_PATH.
	DefaultScanPath = "~/Downloads/Videos"
	// MaxScanDepth is the default scan depth; requests may raise it to
	// MaxScanDepthLimit for deeply nested dumps.
	MaxScanDepth      = 3
	MaxScanDepthLimit = 8
)

// importsHome anchors relative scan/commit paths (patchable in tests,
// mirroring imports._home). Absolute paths outside home are accepted
// unless importPathDenied rejects them.
var importsHome = func() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return home
}

var importTokenRe = regexp.MustCompile(`[a-z0-9]+`)

// importStopwords are dropped from both sides of suggestion scoring so
// generic title words ("The Office", "Lord of the Rings") do not
// inflate matches between unrelated titles.
var importStopwords = map[string]bool{
	"the": true, "a": true, "an": true, "and": true, "or": true,
	"of": true, "to": true, "in": true, "on": true, "at": true,
	"for": true, "with": true, "from": true, "by": true,
}

func tokensOf(text string) map[string]bool {
	out := map[string]bool{}
	for _, tok := range importTokenRe.FindAllString(strings.ToLower(text), -1) {
		if importStopwords[tok] {
			continue
		}
		out[tok] = true
	}
	return out
}

func tokensIntersection(a, b map[string]bool) int {
	n := 0
	for tok := range a {
		if b[tok] {
			n++
		}
	}
	return n
}

// ---- shapes ---------------------------------------------------------------

// ParsedEpisodeOut mirrors schemas.ParsedEpisodeOut.
type ParsedEpisodeOut struct {
	Season  int `json:"season"`
	Episode int `json:"episode"`
}

// ImportSuggestionOut mirrors schemas.ImportSuggestionOut.
type ImportSuggestionOut struct {
	EpisodeID       int64  `json:"episode_id"`
	TitleID         int64  `json:"title_id"`
	TitleName       string `json:"title_name"`
	SeasonNumber    *int64 `json:"season_number"`
	Number          *int64 `json:"number"`
	FileURLFilename string `json:"file_url_filename"`
	Score           int64  `json:"score"`
}

// ImportScanItemOut mirrors schemas.ImportScanItemOut.
type ImportScanItemOut struct {
	Path            string                `json:"path"`
	SizeBytes       int64                 `json:"size_bytes"`
	DurationSeconds *int64                `json:"duration_seconds,omitempty" nullable:"true" doc:"Probed runtime when ffprobe is available; null when probing is unavailable or fails"`
	ParsedEpisode   *ParsedEpisodeOut     `json:"parsed_episode"`
	ParentName      string                `json:"parent_name"`
	Suggestions     []ImportSuggestionOut `json:"suggestions"`
}

// ImportScanOut mirrors schemas.ImportScanOut.
type ImportScanOut struct {
	Path  string              `json:"path"`
	Items []ImportScanItemOut `json:"items"`
}

// NewMovieIn mirrors schemas.NewMovieIn.
type NewMovieIn struct {
	Name string `json:"name" doc:"Movie title name"`
	Year *int64 `json:"year,omitempty" nullable:"true"`
}

type NewTVIn struct {
	Name string `json:"name" doc:"Series title name"`
	Year *int64 `json:"year,omitempty" nullable:"true"`
}

// ImportCommitItem mirrors schemas.ImportCommitItem.
type ImportCommitItem struct {
	SrcPath       string      `json:"src_path" doc:"Scanned source file path"`
	EpisodeID     *int64      `json:"episode_id,omitempty" nullable:"true"`
	NewMovie      *NewMovieIn `json:"new_movie,omitempty"`
	NewTV         *NewTVIn    `json:"new_tv,omitempty"`
	SeasonNumber  *int64      `json:"season_number,omitempty" nullable:"true" doc:"Season for new_tv items (default 1)"`
	EpisodeNumber *int64      `json:"episode_number,omitempty" nullable:"true" doc:"Episode number for new_tv items (default 1)"`
}

// ImportCommitResultOut mirrors schemas.ImportCommitResultOut.
type ImportCommitResultOut struct {
	SrcPath  string  `json:"src_path"`
	OK       bool    `json:"ok"`
	DestPath *string `json:"dest_path"`
	Error    *string `json:"error"`
}

// ImportCommitOut mirrors schemas.ImportCommitOut.
type ImportCommitOut struct {
	Results   []ImportCommitResultOut `json:"results"`
	JournalID *int64                  `json:"journal_id,omitempty"`
}

type scanOutput struct{ Body ImportScanOut }
type commitOutput struct{ Body ImportCommitOut }

type scanInput struct {
	Body struct {
		Path     *string `json:"path,omitempty" nullable:"true" doc:"Folder to scan"`
		MaxDepth *int    `json:"max_depth,omitempty" nullable:"true" doc:"Folder levels below the root to walk (1-8, default 3)"`
	}
}

type commitInput struct {
	Body struct {
		Items  []ImportCommitItem `json:"items" doc:"Items to import"`
		DryRun *bool              `json:"dry_run,omitempty" nullable:"true" doc:"When true, validate and report destinations without moving files or writing the database"`
	}
}

func registerImports(api huma.API, s *Server) {
	registerMoveUndo(api, s)
	huma.Register(api, huma.Operation{
		OperationID: "scan_import_api_import_scan_post",
		Method:      http.MethodPost,
		Path:        "/api/import/scan",
		Summary:     "Scan Import",
		Tags:        []string{"import"},
	}, func(ctx context.Context, in *scanInput) (*scanOutput, error) {
		raw := in.Body.Path
		root, err := s.resolveScanRoot(raw)
		if err != nil {
			return nil, err
		}
		depth := MaxScanDepth
		if in.Body.MaxDepth != nil {
			if *in.Body.MaxDepth < 1 || *in.Body.MaxDepth > MaxScanDepthLimit {
				return nil, errBadRequest(fmt.Sprintf("max_depth must be between 1 and %d", MaxScanDepthLimit))
			}
			depth = *in.Body.MaxDepth
		}
		if info, statErr := os.Stat(root); statErr != nil || !info.IsDir() {
			return nil, errBadRequest(fmt.Sprintf("Folder not found: %s", root))
		}
		paths := walkVideoFiles(root, depth)
		durations := probeImportDurations(ctx, paths)
		items := []ImportScanItemOut{}
		for i, path := range paths {
			season, number, matched := scraper.ParseEpisodeTagInContext(filepath.Base(path), filepath.Base(filepath.Dir(path)))
			info, statErr := os.Stat(path)
			if statErr != nil {
				continue
			}
			var parsed *ParsedEpisodeOut
			if matched {
				parsed = &ParsedEpisodeOut{Season: season, Episode: number}
			}
			suggestions, err := s.importSuggestions(ctx, path, season, number, matched, durations[i])
			if err != nil {
				return nil, internalErr(s, "import suggestions", err)
			}
			items = append(items, ImportScanItemOut{
				Path: path, SizeBytes: info.Size(), DurationSeconds: durations[i], ParsedEpisode: parsed,
				ParentName: filepath.Base(filepath.Dir(path)), Suggestions: suggestions,
			})
		}
		return &scanOutput{Body: ImportScanOut{Path: root, Items: items}}, nil
	})

	huma.Register(api, huma.Operation{
		OperationID: "commit_import_api_import_commit_post",
		Method:      http.MethodPost,
		Path:        "/api/import/commit",
		Summary:     "Commit Import",
		Tags:        []string{"import"},
	}, func(ctx context.Context, in *commitInput) (*commitOutput, error) {
		if msg := libraryUsableErr(s.deps.Config.LibraryPath); msg != "" {
			return nil, errUnprocessable(msg)
		}
		dryRun := in.Body.DryRun != nil && *in.Body.DryRun
		results := make([]ImportCommitResultOut, 0, len(in.Body.Items))
		var journalMoves []filemove.Pair
		var journalTitleIDs []int64
		for _, item := range in.Body.Items {
			res, outcome := s.commitOne(ctx, item, dryRun)
			results = append(results, res)
			if outcome != nil {
				journalMoves = append(journalMoves, outcome.pairs...)
				if outcome.titleID > 0 {
					journalTitleIDs = append(journalTitleIDs, outcome.titleID)
				}
			}
		}
		out := ImportCommitOut{Results: results}
		if !dryRun && len(journalMoves) > 0 {
			if id, err := s.recordMoveJournal(ctx, "import", journalMoves, journalTitleIDs, ""); err != nil {
				s.deps.Logger.Warn("import: record move journal failed", "error", err)
			} else {
				out.JournalID = &id
			}
		}
		return &commitOutput{Body: out}, nil
	})
}

// pathFromUser mirrors imports._path_from_user.
func pathFromUser(value, home string) string {
	if value == "~" || strings.HasPrefix(value, "~/") {
		return filepath.Join(home, strings.TrimLeft(strings.TrimPrefix(value, "~"), "/"))
	}
	expanded := expandUserPath(value)
	if !filepath.IsAbs(expanded) {
		return filepath.Join(home, expanded)
	}
	return expanded
}

// importPathDenied reports whether an import source/root path is in
// a location imports must never touch: the library, state, or config
// trees, system pseudo-filesystems, or a filesystem root. Explicit
// roots outside home (media drives, NAS mounts) are otherwise allowed.
func importPathDenied(resolved string, cfg *config.Config) bool {
	if resolved == filepath.VolumeName(resolved)+string(filepath.Separator) {
		return true
	}
	if cfg != nil {
		for _, dir := range []string{cfg.LibraryPath, cfg.StateDir, cfg.ConfigDir} {
			if dir != "" && pathWithin(resolved, resolvePath(dir)) {
				return true
			}
		}
	}
	if runtime.GOOS != "windows" {
		for _, prefix := range []string{"/proc", "/sys", "/dev"} {
			if resolved == prefix || strings.HasPrefix(resolved, prefix+"/") {
				return true
			}
		}
	}
	return false
}

// resolveScanRoot validates the scan folder: home-relative values
// expand against importsHome, absolute paths are accepted when not
// denied (see importPathDenied).
func (s *Server) resolveScanRoot(raw *string) (string, error) {
	home := resolvePath(importsHome())
	value := ""
	if raw != nil {
		value = strings.TrimSpace(*raw)
	}
	if value == "" {
		value = DefaultScanPath
	}
	resolved := resolvePath(pathFromUser(value, home))
	if s.deps.Config != nil && importPathDenied(resolved, s.deps.Config) {
		return "", errBadRequest(fmt.Sprintf("Refusing to scan that location: %s", value))
	}
	return resolved, nil
}

// walkVideoFiles walks root to maxDepth levels (root's files are
// depth 0). Hidden directories are pruned. Symlinked directories are
// followed with a visited-set cycle guard; the resolved target becomes
// the containment boundary for that subtree, so a link to another
// drive works while files escaping their own subtree do not.
// Directories are traversed concurrently on a bounded pool: a worker
// holds a slot only for its local ReadDir/Lstat section and releases
// it before spawning children, so the pool cannot deadlock. The final
// sort makes output independent of scheduling.
func walkVideoFiles(root string, maxDepth int) []string {
	const maxWorkers = 8
	rootResolved := resolvePath(root)
	sem := make(chan struct{}, maxWorkers)
	spawnSem := make(chan struct{}, 64)
	var mu sync.Mutex
	files := []string{}
	visited := map[string]bool{}
	var wg sync.WaitGroup

	type subdir struct {
		path     string
		boundary string
	}
	var walk func(dir string, depth int, boundary string)
	walk = func(dir string, depth int, boundary string) {
		defer wg.Done()
		if depth > maxDepth {
			return
		}
		resolvedDir := resolvePath(dir)
		mu.Lock()
		if visited[resolvedDir] {
			mu.Unlock()
			return
		}
		visited[resolvedDir] = true
		mu.Unlock()

		sem <- struct{}{}
		var subdirs []struct {
			subdir
		}
		var found []string
		if entries, err := os.ReadDir(dir); err == nil {
			names := make([]string, 0, len(entries))
			for _, e := range entries {
				names = append(names, e.Name())
			}
			sort.Strings(names)
			for _, name := range names {
				path := filepath.Join(dir, name)
				info, err := os.Lstat(path)
				if err != nil {
					continue
				}
				if info.Mode()&os.ModeSymlink != 0 {
					target, statErr := os.Stat(path)
					if statErr != nil {
						continue
					}
					if target.IsDir() {
						if strings.HasPrefix(name, ".") || depth+1 > maxDepth {
							continue
						}
						resolvedTarget := resolvePath(path)
						if runtime.GOOS != "windows" && importPathDenied(resolvedTarget, nil) {
							continue
						}
						subdirs = append(subdirs, struct{ subdir }{subdir{path: path, boundary: resolvedTarget}})
						continue
					}
					if !scraper.IsVideoFile(name) {
						continue
					}
					if !pathWithin(resolvePath(path), boundary) {
						continue
					}
					found = append(found, path)
					continue
				}
				if info.IsDir() {
					if strings.HasPrefix(name, ".") || depth+1 > maxDepth {
						continue
					}
					subdirs = append(subdirs, struct{ subdir }{subdir{path: path, boundary: boundary}})
					continue
				}
				if !scraper.IsVideoFile(name) {
					continue
				}
				resolved := resolvePath(path)
				if !pathWithin(resolved, boundary) {
					continue
				}
				found = append(found, path)
			}
		}
		<-sem
		mu.Lock()
		files = append(files, found...)
		mu.Unlock()
		for _, sub := range subdirs {
			spawnSem <- struct{}{}
			wg.Add(1)
			go func(sub subdir, depth int) {
				<-spawnSem
				walk(sub.path, depth, sub.boundary)
			}(sub.subdir, depth+1)
		}
	}
	wg.Add(1)
	walk(root, 0, rootResolved)
	wg.Wait()
	sort.Strings(files)
	return files
}

// probeImportDuration resolves ffprobe once per scan (bundled beside
// the exe first, then PATH) and reads each file's container duration.
// Probing is best-effort: no ffprobe or a failed probe yields nil and
// matching simply proceeds without the duration signal.
var probeImportDuration = func(ctx context.Context, ffprobe, path string) *int64 {
	if ffprobe == "" {
		return nil
	}
	pctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(pctx, ffprobe, "-v", "error",
		"-show_entries", "format=duration", "-of", "default=noprint_wrappers=1:nokey=1", path)
	hideConsoleWindow(cmd)
	out, err := cmd.Output()
	if err != nil {
		return nil
	}
	secs, err := strconv.ParseFloat(strings.TrimSpace(string(out)), 64)
	if err != nil || secs <= 0 {
		return nil
	}
	v := int64(secs + 0.5)
	return &v
}

func resolveImportFFprobe() string {
	hit := streaming.FindTool("ffprobe", streaming.ToolOptions{ExeDir: executableDir(), Frozen: true})
	if hit == nil {
		return ""
	}
	return *hit
}

// probeImportDurations probes up to 4 files concurrently. Results are
// index-aligned with paths; nil means unknown.
func probeImportDurations(ctx context.Context, paths []string) []*int64 {
	out := make([]*int64, len(paths))
	ffprobe := resolveImportFFprobe()
	if ffprobe == "" {
		return out
	}
	const workers = 4
	sem := make(chan struct{}, workers)
	var wg sync.WaitGroup
	for i, p := range paths {
		wg.Add(1)
		sem <- struct{}{}
		go func(i int, p string) {
			defer wg.Done()
			defer func() { <-sem }()
			out[i] = probeImportDuration(ctx, ffprobe, p)
		}(i, p)
	}
	wg.Wait()
	return out
}

// durationBonus scores runtime agreement between a scanned file and a
// library episode: near-exact matches are strong evidence (the main
// signal left for renamed files), rough matches weak evidence.
func durationBonus(fileSeconds *int64, episodeSeconds sql.NullInt64) float64 {
	if fileSeconds == nil || !episodeSeconds.Valid || episodeSeconds.Int64 <= 0 {
		return 0
	}
	diff := float64(*fileSeconds - episodeSeconds.Int64)
	if diff < 0 {
		diff = -diff
	}
	ratio := diff / float64(episodeSeconds.Int64)
	switch {
	case ratio <= 0.05:
		return 0.3
	case ratio <= 0.15:
		return 0.15
	case ratio <= 0.3:
		return 0.05
	default:
		return 0
	}
}

// fileURLFilename mirrors imports._file_url_filename.
func fileURLFilename(ep sqlc.Episode) string {
	if ep.Filename.Valid && ep.Filename.String != "" {
		return ep.Filename.String
	}
	if ep.FileUrl.Valid && ep.FileUrl.String != "" {
		if u, err := url.Parse(ep.FileUrl.String); err == nil {
			base := strings.TrimRight(u.Path, "/")
			if idx := strings.LastIndex(base, "/"); idx >= 0 {
				base = base[idx+1:]
			}
			if unq, err := url.PathUnescape(base); err == nil {
				return unq
			}
			return base
		}
	}
	return ""
}

// importSuggestions mirrors imports._suggestions / _movie_suggestions.
// trailingEpisodeNumber extracts a bare episode-like number from a
// messy filename ("Show - 12.mkv", "Show E12.mkv", "show.12.1080p"):
// the last integer token that is neither a year nor a resolution.
var importNumberRe = regexp.MustCompile(`\d+`)

func trailingEpisodeNumber(path string) int {
	stem := strings.TrimSuffix(filepath.Base(path), filepath.Ext(path))
	nums := importNumberRe.FindAllString(stem, -1)
	for i := len(nums) - 1; i >= 0; i-- {
		n, err := strconv.Atoi(nums[i])
		if err != nil || n < 1 || n > 999 {
			continue
		}
		switch n {
		case 480, 540, 720, 1080:
			continue
		}
		return n
	}
	return 0
}

func capFraction(f float64) float64 {
	if f > 1 {
		return 1
	}
	return f
}

// importSuggestions scores library candidates for one scanned file.
// All scores are percents (0-100) mixing title-token fraction, year
// agreement, and probed-duration agreement with the episode runtime.
// Parsed S/E tags take the episode-exact path first; when that finds
// nothing (renamed files, absolute numbering past the stored
// seasons), title-level movie/TV matching takes over.
func (s *Server) importSuggestions(ctx context.Context, path string, season, number int, matched bool, durationSeconds *int64) ([]ImportSuggestionOut, error) {
	parent := filepath.Base(filepath.Dir(path))
	grand := filepath.Base(filepath.Dir(filepath.Dir(path)))
	fileTokens := tokensOf(filepath.Base(path) + " " + parent + " " + grand)
	type scoredSuggestion struct {
		primary    float64
		name       string
		episodeID  int64
		suggestion ImportSuggestionOut
	}
	var scored []scoredSuggestion
	push := func(fraction float64, episode sqlc.Episode, title sqlc.Title) {
		capped := capFraction(fraction)
		scored = append(scored, scoredSuggestion{
			primary:   -fraction,
			name:      strings.ToLower(title.Name),
			episodeID: episode.ID,
			suggestion: ImportSuggestionOut{
				EpisodeID: episode.ID, TitleID: title.ID, TitleName: title.Name,
				SeasonNumber:    int64PtrOrNil(episode.SeasonNumber),
				Number:          int64PtrOrNil(episode.Number),
				FileURLFilename: fileURLFilename(episode),
				Score:           fmtFractionToPercent(capped),
			},
		})
	}
	yearBonus := func(title sqlc.Title) float64 {
		if title.Year.Valid && fileTokens[fmt.Sprintf("%d", title.Year.Int64)] {
			return 0.1
		}
		return 0
	}
	titleFraction := func(title sqlc.Title) (float64, bool) {
		tt := tokensOf(title.Name)
		if len(tt) == 0 {
			return 0, false
		}
		return float64(tokensIntersection(tt, fileTokens)) / float64(len(tt)), true
	}

	addMovies := func() error {
		titles, err := s.deps.Queries.ListTitles(ctx)
		if err != nil {
			return err
		}
		for _, title := range titles {
			if title.Kind != "movie" {
				continue
			}
			fraction, ok := titleFraction(title)
			if !ok || fraction < 0.34 {
				continue
			}
			fraction += yearBonus(title)
			episode, err := s.deps.Queries.GetFirstEpisodeByTitle(ctx, title.ID)
			if errors.Is(err, sql.ErrNoRows) {
				continue
			}
			if err != nil {
				return err
			}
			fraction += durationBonus(durationSeconds, episode.RuntimeSeconds)
			if fraction < 0.5 {
				continue
			}
			push(fraction, episode, title)
		}
		return nil
	}

	// TV by title: for renamed/unparsed files. Attaches the episode
	// matching a bare trailing number when present, else the first
	// episode in season/number order.
	addTVByTitle := func() error {
		titles, err := s.deps.Queries.ListTitles(ctx)
		if err != nil {
			return err
		}
		wantNumber := trailingEpisodeNumber(path)
		for _, title := range titles {
			if title.Kind != "tv" {
				continue
			}
			fraction, ok := titleFraction(title)
			if !ok || fraction < 0.34 {
				continue
			}
			fraction += yearBonus(title)
			episodes, err := s.deps.Queries.ListEpisodesByTitle(ctx, title.ID)
			if err != nil || len(episodes) == 0 {
				continue
			}
			sort.Slice(episodes, func(i, j int) bool {
				if episodes[i].SeasonNumber.Int64 != episodes[j].SeasonNumber.Int64 {
					return episodes[i].SeasonNumber.Int64 < episodes[j].SeasonNumber.Int64
				}
				return episodes[i].Number.Int64 < episodes[j].Number.Int64
			})
			picked := episodes[0]
			if wantNumber > 0 {
				for _, ep := range episodes {
					if ep.Number.Valid && ep.Number.Int64 == int64(wantNumber) {
						picked = ep
						break
					}
				}
			}
			fraction += durationBonus(durationSeconds, picked.RuntimeSeconds)
			if fraction < 0.5 {
				continue
			}
			push(fraction, picked, title)
		}
		return nil
	}

	addTVByEpisode := func() error {
		episodes, err := s.deps.Queries.ListEpisodesBySeasonNumber(ctx, sqlc.ListEpisodesBySeasonNumberParams{
			SeasonNumber: sql.NullInt64{Int64: int64(season), Valid: true},
			Number:       sql.NullInt64{Int64: int64(number), Valid: true},
		})
		if err != nil {
			return err
		}
		for _, episode := range episodes {
			title, err := s.deps.Queries.GetTitle(ctx, episode.TitleID)
			if err != nil {
				continue
			}
			fraction, ok := titleFraction(title)
			if !ok {
				continue
			}
			fraction += yearBonus(title) + durationBonus(durationSeconds, episode.RuntimeSeconds)
			if fraction <= 0 {
				continue
			}
			push(fraction, episode, title)
		}
		return nil
	}

	var err error
	if matched {
		if err = addTVByEpisode(); err != nil {
			return nil, err
		}
	}
	if len(scored) == 0 {
		if err = addMovies(); err != nil {
			return nil, err
		}
		if err = addTVByTitle(); err != nil {
			return nil, err
		}
	}
	sort.SliceStable(scored, func(i, j int) bool {
		a, b := scored[i], scored[j]
		if a.primary != b.primary {
			return a.primary < b.primary
		}
		if a.name != b.name {
			return a.name < b.name
		}
		return a.episodeID < b.episodeID
	})
	out := []ImportSuggestionOut{}
	for i, entry := range scored {
		if i >= 3 {
			break
		}
		out = append(out, entry.suggestion)
	}
	return out, nil
}

func fmtFractionToPercent(fraction float64) int64 {
	scaled := fraction * 100
	return int64(scaled + 0.5)
}

func int64PtrOrNil(v sql.NullInt64) *int64 {
	if !v.Valid {
		return nil
	}
	return &v.Int64
}

// commitOne mirrors imports._commit_one: move into the library layout
// and record a complete job; per-item errors never abort the batch.
type commitOutcome struct {
	pairs   []filemove.Pair
	titleID int64
}

func (s *Server) commitOne(ctx context.Context, item ImportCommitItem, dryRun bool) (ImportCommitResultOut, *commitOutcome) {
	home := resolvePath(importsHome())
	libraryRoot := resolvePath(s.deps.Config.LibraryPath)
	result := func(errText string) (ImportCommitResultOut, *commitOutcome) {
		return ImportCommitResultOut{SrcPath: item.SrcPath, Error: &errText}, nil
	}
	src := resolvePath(pathFromUser(item.SrcPath, home))
	if s.deps.Config != nil && importPathDenied(src, s.deps.Config) {
		return result("Source path is in a location imports must not touch")
	}
	srcInfo, err := os.Stat(src)
	if err != nil || srcInfo.IsDir() {
		return result("Source file not found")
	}
	size := srcInfo.Size()

	var episode *sqlc.Episode
	var title sqlc.Title
	hasTitle := false
	var dest string
	// Creation variables for new_tv/new_movie items.
	var createName, createKind string
	var createYear *int64
	var createSeason, createNumber int64 = 1, 1
	var reuseTitle *sqlc.Title
	if item.EpisodeID != nil {
		ep, err := s.deps.Queries.GetEpisode(ctx, *item.EpisodeID)
		if errors.Is(err, sql.ErrNoRows) {
			return result("Episode not found")
		}
		if err != nil {
			return result(err.Error())
		}
		episode = &ep
		tt, err := s.deps.Queries.GetTitle(ctx, ep.TitleID)
		if errors.Is(err, sql.ErrNoRows) {
			return result("Title not found for episode")
		}
		if err != nil {
			return result(err.Error())
		}
		title, hasTitle = tt, true
		dest = downloads.DestPathFor(s.deps.Config.LibraryPath, title.Name, int64PtrOrNil(title.Year), title.Kind,
			ep.ID, strPtrOrNil(ep.Filename), strPtrOrNil(ep.Name), strPtrOrNil(ep.FileUrl), int64PtrOrNil(ep.SeasonNumber))
	} else if item.NewTV != nil {
		name := strings.TrimSpace(item.NewTV.Name)
		if name == "" {
			return result("New series name is required")
		}
		createName, createKind, createYear = name, "tv", item.NewTV.Year
		if item.SeasonNumber != nil {
			createSeason = *item.SeasonNumber
		}
		if item.EpisodeNumber != nil {
			createNumber = *item.EpisodeNumber
		}
		// Reuse an existing series with the same name+year (also
		// covers earlier items in the same batch, committed
		// sequentially by the handler loop).
		if all, err := s.deps.Queries.ListTitles(ctx); err == nil {
			for i := range all {
				t := all[i]
				if t.Kind != "tv" || !strings.EqualFold(t.Name, name) {
					continue
				}
				if (t.Year.Valid && createYear != nil && t.Year.Int64 == *createYear) ||
					(!t.Year.Valid && createYear == nil) {
					reuseTitle = &t
					break
				}
			}
		}
		titleDir := downloads.SanitizeComponent(name)
		if createYear != nil {
			titleDir = fmt.Sprintf("%s (%d)", titleDir, *createYear)
		}
		dest = filepath.Join(s.deps.Config.LibraryPath, "TV", titleDir,
			fmt.Sprintf("Season %02d", createSeason), downloads.SanitizeComponent(filepath.Base(src)))
	} else if item.NewMovie != nil {
		createName, createKind, createYear = strings.TrimSpace(item.NewMovie.Name), "movie", item.NewMovie.Year
		titleDir := downloads.SanitizeComponent(item.NewMovie.Name)
		if item.NewMovie.Year != nil {
			titleDir = fmt.Sprintf("%s (%d)", titleDir, *item.NewMovie.Year)
		}
		dest = filepath.Join(s.deps.Config.LibraryPath, "Movies", titleDir, downloads.SanitizeComponent(filepath.Base(src)))
	} else {
		return result("One of episode_id, new_tv, or new_movie is required")
	}

	if !pathWithin(resolvePath(dest), libraryRoot) {
		return result("Destination is outside the library")
	}
	if _, err := os.Stat(dest); err == nil {
		return result(fmt.Sprintf("Destination already exists: %s", dest))
	}
	if dryRun {
		// Validation passed; report the planned destination without
		// moving the file or writing any rows.
		destCopy := dest
		return ImportCommitResultOut{SrcPath: item.SrcPath, OK: true, DestPath: &destCopy}, nil
	}

	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return result(err.Error())
	}
	movedPairs, moveErr := filemove.MoveWithSidecars(src, dest)
	if moveErr != nil && len(movedPairs) == 0 {
		cleanupPartialDest(dest, s)
		return result(moveErr.Error())
	}
	if moveErr != nil {
		// Video moved but a sidecar failed: keep the video (the
		// import itself can still succeed) and warn.
		s.deps.Logger.Warn("import: sidecar move failed", "src", src, "error", moveErr)
	}

	err = s.withTxQueries(ctx, func(q *sqlc.Queries) error {
		if episode == nil {
			if reuseTitle != nil {
				title = *reuseTitle
			} else {
				createdTitle, err := q.InsertTitle(ctx, sqlc.InsertTitleParams{
					Kind: createKind, Name: createName,
					Year: sqlNullInt64(createYear), Genres: "[]",
				})
				if err != nil {
					return err
				}
				title = createdTitle
			}
			hasTitle = true
			if _, err := q.GetSeasonByTitleNumber(ctx, sqlc.GetSeasonByTitleNumberParams{TitleID: title.ID, Number: createSeason}); errors.Is(err, sql.ErrNoRows) {
				if _, err := q.InsertSeason(ctx, sqlc.InsertSeasonParams{TitleID: title.ID, Number: createSeason}); err != nil {
					return err
				}
			} else if err != nil {
				return err
			}
			stem := strings.TrimSuffix(filepath.Base(src), filepath.Ext(src))
			created, err := q.InsertEpisode(ctx, sqlc.InsertEpisodeParams{
				TitleID: title.ID, SeasonNumber: sql.NullInt64{Int64: createSeason, Valid: true},
				Number:    sql.NullInt64{Int64: createNumber, Valid: true},
				Name:      sql.NullString{String: stem, Valid: true},
				Filename:  sql.NullString{String: filepath.Base(src), Valid: true},
				SizeBytes: sql.NullInt64{Int64: size, Valid: true},
				Status:    "downloaded",
			})
			if err != nil {
				return err
			}
			episode = &created
		}
		jobURL := "imported-local-file"
		if episode.FileUrl.Valid && episode.FileUrl.String != "" {
			jobURL = episode.FileUrl.String
		}
		_, err := q.InsertDownloadJob(ctx, sqlc.InsertDownloadJobParams{
			EpisodeID:       sql.NullInt64{Int64: episode.ID, Valid: true},
			TitleID:         episode.TitleID,
			Url:             jobURL,
			DestPath:        dest,
			Status:          "complete",
			BytesDownloaded: size,
			TotalBytes:      sql.NullInt64{Int64: size, Valid: true},
		})
		if err != nil {
			return err
		}
		return q.SetEpisodeStatus(ctx, sqlc.SetEpisodeStatusParams{Status: "downloaded", ID: episode.ID})
	})
	_ = hasTitle
	if err != nil {
		for i := len(movedPairs) - 1; i >= 0; i-- {
			if rbErr := filemove.MoveOne(movedPairs[i].To, movedPairs[i].From); rbErr != nil {
				s.deps.Logger.Warn("failed to roll back import move", "src", src, "error", rbErr)
			}
		}
		return result(err.Error())
	}
	destCopy := dest
	return ImportCommitResultOut{SrcPath: item.SrcPath, OK: true, DestPath: &destCopy},
		&commitOutcome{pairs: movedPairs, titleID: title.ID}
}

func cleanupPartialDest(dest string, s *Server) {
	info, err := os.Lstat(dest)
	if err != nil {
		return
	}
	if info.IsDir() {
		if err := os.Remove(dest); err != nil {
			s.deps.Logger.Warn("failed to clean partial import dest", "dest", dest, "error", err)
		}
		return
	}
	if err := os.Remove(dest); err != nil {
		s.deps.Logger.Warn("failed to clean partial import dest", "dest", dest, "error", err)
	}
}

// moveFile is rename with a cross-device copy+remove fallback.
