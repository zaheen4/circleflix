package api

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"sync"

	"github.com/danielgtaylor/huma/v2"

	"github.com/zaheen4/circleflix/internal/config"
	"github.com/zaheen4/circleflix/internal/db/sqlc"
	"github.com/zaheen4/circleflix/internal/downloads"
	"github.com/zaheen4/circleflix/internal/scraper"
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
	Path          string                `json:"path"`
	SizeBytes     int64                 `json:"size_bytes"`
	ParsedEpisode *ParsedEpisodeOut     `json:"parsed_episode"`
	ParentName    string                `json:"parent_name"`
	Suggestions   []ImportSuggestionOut `json:"suggestions"`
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
	Results []ImportCommitResultOut `json:"results"`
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
		Items []ImportCommitItem `json:"items" doc:"Items to import"`
	}
}

func registerImports(api huma.API, s *Server) {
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
		items := []ImportScanItemOut{}
		for _, path := range walkVideoFiles(root, depth) {
			season, number, matched := scraper.ParseEpisodeTagInContext(filepath.Base(path), filepath.Base(filepath.Dir(path)))
			info, statErr := os.Stat(path)
			if statErr != nil {
				continue
			}
			var parsed *ParsedEpisodeOut
			if matched {
				parsed = &ParsedEpisodeOut{Season: season, Episode: number}
			}
			suggestions, err := s.importSuggestions(ctx, path, season, number, matched)
			if err != nil {
				return nil, internalErr(s, "import suggestions", err)
			}
			items = append(items, ImportScanItemOut{
				Path: path, SizeBytes: info.Size(), ParsedEpisode: parsed,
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
		results := make([]ImportCommitResultOut, 0, len(in.Body.Items))
		for _, item := range in.Body.Items {
			results = append(results, s.commitOne(ctx, item))
		}
		return &commitOutput{Body: ImportCommitOut{Results: results}}, nil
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
func (s *Server) importSuggestions(ctx context.Context, path string, season, number int, matched bool) ([]ImportSuggestionOut, error) {
	fileTokens := tokensOf(filepath.Base(path) + " " + filepath.Base(filepath.Dir(path)))
	// Typed sort key: primary is the negated score (float for movie
	// fractions, int for TV token counts) normalized to float64 at the
	// source, so the comparator never asserts on interface values.
	type scoredSuggestion struct {
		primary    float64
		name       string
		episodeID  int64
		suggestion ImportSuggestionOut
	}
	var scored []scoredSuggestion
	if !matched {
		titles, err := s.deps.Queries.ListTitles(ctx)
		if err != nil {
			return nil, err
		}
		for _, title := range titles {
			if title.Kind != "movie" {
				continue
			}
			titleTokens := tokensOf(title.Name)
			if len(titleTokens) == 0 {
				continue
			}
			fraction := float64(tokensIntersection(titleTokens, fileTokens)) / float64(len(titleTokens))
			if title.Year.Valid && fileTokens[fmt.Sprintf("%d", title.Year.Int64)] {
				fraction += 0.1
			}
			if fraction < 0.5 {
				continue
			}
			episode, err := s.deps.Queries.GetFirstEpisodeByTitle(ctx, title.ID)
			if errors.Is(err, sql.ErrNoRows) {
				continue
			}
			if err != nil {
				return nil, err
			}
			capped := fraction
			if capped > 1 {
				capped = 1
			}
			scored = append(scored, scoredSuggestion{
				primary:   -fraction,
				name:      strings.ToLower(title.Name),
				episodeID: episode.ID,
				suggestion: ImportSuggestionOut{
					EpisodeID: episode.ID, TitleID: title.ID, TitleName: title.Name,
					FileURLFilename: fileURLFilename(episode),
					Score:           int64(fmtFractionToPercent(capped)),
				},
			})
		}
	} else {
		episodes, err := s.deps.Queries.ListEpisodesBySeasonNumber(ctx, sqlc.ListEpisodesBySeasonNumberParams{
			SeasonNumber: sql.NullInt64{Int64: int64(season), Valid: true},
			Number:       sql.NullInt64{Int64: int64(number), Valid: true},
		})
		if err != nil {
			return nil, err
		}
		for _, episode := range episodes {
			title, err := s.deps.Queries.GetTitle(ctx, episode.TitleID)
			if err != nil {
				continue
			}
			score := tokensIntersection(tokensOf(title.Name), fileTokens)
			if title.Year.Valid && fileTokens[fmt.Sprintf("%d", title.Year.Int64)] {
				score++
			}
			if score <= 0 {
				continue
			}
			scored = append(scored, scoredSuggestion{
				primary:   -float64(score),
				name:      strings.ToLower(title.Name),
				episodeID: episode.ID,
				suggestion: ImportSuggestionOut{
					EpisodeID: episode.ID, TitleID: title.ID, TitleName: title.Name,
					SeasonNumber:    int64PtrOrNil(episode.SeasonNumber),
					Number:          int64PtrOrNil(episode.Number),
					FileURLFilename: fileURLFilename(episode),
					Score:           int64(score),
				},
			})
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
func (s *Server) commitOne(ctx context.Context, item ImportCommitItem) ImportCommitResultOut {
	home := resolvePath(importsHome())
	libraryRoot := resolvePath(s.deps.Config.LibraryPath)
	result := func(errText string) ImportCommitResultOut {
		return ImportCommitResultOut{SrcPath: item.SrcPath, Error: &errText}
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

	moved := false
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return result(err.Error())
	}
	if err := moveFile(src, dest); err != nil {
		cleanupPartialDest(dest, s)
		return result(err.Error())
	}
	moved = true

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
		if moved {
			if _, statErr := os.Stat(dest); statErr == nil {
				if _, srcStatErr := os.Stat(src); os.IsNotExist(srcStatErr) {
					if moveErr := moveFile(dest, src); moveErr != nil {
						s.deps.Logger.Warn("failed to roll back import move", "src", src, "error", moveErr)
					}
				}
			}
		}
		return result(err.Error())
	}
	destCopy := dest
	return ImportCommitResultOut{SrcPath: item.SrcPath, OK: true, DestPath: &destCopy}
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
func moveFile(src, dest string) error {
	if err := os.Rename(src, dest); err == nil {
		return nil
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()
	out, err := os.Create(dest)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		return err
	}
	if err := out.Close(); err != nil {
		return err
	}
	return os.Remove(src)
}
