package api

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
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

// importCommitMu serializes commit handlers so title/episode reuse
// inside the transaction cannot race between concurrent imports.
var importCommitMu sync.Mutex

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

// ImportGroupSuggestionOut is a title-level match candidate for a
// whole scan group (folder-scoped assignment: one title per group).
type ImportGroupSuggestionOut struct {
	TitleID   int64  `json:"title_id"`
	TitleName string `json:"title_name"`
	Kind      string `json:"kind"`
	Year      *int64 `json:"year,omitempty" nullable:"true"`
	Score     int64  `json:"score"`
	// Preselect is true only on an exact normalized title match
	// (with year agreement when both sides carry a year), and only
	// when exactly one candidate qualifies.
	Preselect bool `json:"preselect"`
}

// ImportScanItemOut mirrors schemas.ImportScanItemOut.
type ImportScanItemOut struct {
	Path            string            `json:"path"`
	SizeBytes       int64             `json:"size_bytes"`
	DurationSeconds *int64            `json:"duration_seconds,omitempty" nullable:"true" doc:"Probed runtime when ffprobe is available; null when probing is unavailable or fails"`
	ParsedEpisode   *ParsedEpisodeOut `json:"parsed_episode"`
	SeasonHint      *int64            `json:"season_hint,omitempty" nullable:"true" doc:"Season from tag or season folder, when determinable"`
	NumberHint      *int64            `json:"number_hint,omitempty" nullable:"true" doc:"Episode number from tag or trailing bare number, when determinable"`
	ParentName      string            `json:"parent_name"`
}

// ImportGroupOut is one assignment unit from a scan: files under one
// series folder (season subfolders rolled up), one movie folder, or
// a single loose file directly under the scan root.
type ImportGroupOut struct {
	ID          string                     `json:"id"`
	Kind        string                     `json:"kind" doc:"series, movie, or file (loose single file)"`
	FolderName  string                     `json:"folder_name"`
	FolderPath  string                     `json:"folder_path"`
	Items       []ImportScanItemOut        `json:"items"`
	Suggestions []ImportGroupSuggestionOut `json:"suggestions"`
}

// ImportScanOut mirrors schemas.ImportScanOut.
type ImportScanOut struct {
	Path   string           `json:"path"`
	Groups []ImportGroupOut `json:"groups"`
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
	TitleID       *int64      `json:"title_id,omitempty" nullable:"true" doc:"Existing title to attach to (folder-scoped assignment); episode resolved server-side for TV, first episode for movies"`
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
		groups, err := s.buildImportGroups(ctx, root, paths, durations)
		if err != nil {
			return nil, internalErr(s, "import suggestions", err)
		}
		return &scanOutput{Body: ImportScanOut{Path: root, Groups: groups}}, nil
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
		importCommitMu.Lock()
		defer importCommitMu.Unlock()
		dryRun := in.Body.DryRun != nil && *in.Body.DryRun
		results := make([]ImportCommitResultOut, 0, len(in.Body.Items))
		var journalMoves []filemove.Pair
		var created moveJournalCreation
		for _, item := range in.Body.Items {
			res, outcome := s.commitOne(ctx, item, dryRun)
			results = append(results, res)
			if outcome != nil {
				journalMoves = append(journalMoves, outcome.pairs...)
				created.CreatedTitleIDs = append(created.CreatedTitleIDs, outcome.createdTitleIDs...)
				created.CreatedEpisodeIDs = append(created.CreatedEpisodeIDs, outcome.createdEpisodeIDs...)
				created.CreatedSeasonIDs = append(created.CreatedSeasonIDs, outcome.createdSeasonIDs...)
			}
		}
		out := ImportCommitOut{Results: results}
		if !dryRun && len(journalMoves) > 0 {
			id, err := s.recordMoveJournal(ctx, "import", journalMoves, created, "")
			if err != nil {
				id, err = s.recordMoveJournal(ctx, "import", journalMoves, created, "")
			}
			if err != nil {
				// Files are already in the library and rows committed:
				// surface the missing journal visibly instead of
				// silently pretending undo is available.
				s.deps.Logger.Error("import: record move journal failed", "error", err)
				errText := "Files were moved, but the undo journal could not be recorded; this batch cannot be undone."
				out.Results = append(out.Results, ImportCommitResultOut{Error: &errText})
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
						if importPathDenied(resolvedTarget, nil) {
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

// seasonFolderRe matches a season directory name ("Season 01",
// "Season 1", "S01"). Season identity comes from the folder when
// present; SxxExx filename tags win over it at commit resolution.
var seasonFolderRe = regexp.MustCompile(`(?i)^season[ _-]?(\d{1,3})$|^s(\d{1,2})$`)

func seasonFolderNumber(dirName string) (int, bool) {
	m := seasonFolderRe.FindStringSubmatch(strings.TrimSpace(dirName))
	if m == nil {
		return 0, false
	}
	for _, g := range m[1:] {
		if g == "" {
			continue
		}
		n, err := strconv.Atoi(g)
		if err == nil && n >= 0 && n <= 999 {
			return n, true
		}
	}
	return 0, false
}

// normalizeTitleKey reduces a name for exact-match comparison:
// lowercase alnum tokens joined by single spaces.
func normalizeTitleKey(text string) string {
	return strings.Join(importTokenRe.FindAllString(strings.ToLower(text), -1), " ")
}

var yearTokenRe = regexp.MustCompile(`\b(19|20)\d{2}\b`)

// normalizeTitleKeyNoYear is normalizeTitleKey with standalone year
// tokens removed, for folder names like "Some Show (2024)".
func normalizeTitleKeyNoYear(text string) string {
	return normalizeTitleKey(yearTokenRe.ReplaceAllString(text, " "))
}

// groupSuggestions scores library titles against one group's match
// name (the series/movie folder name, or a loose file's stem).
// Folder-scoped assignment: suggestions are title-level only —
// episode choice happens inside the assigned title at commit time,
// never preselected per file.
func (s *Server) groupSuggestions(ctx context.Context, matchName string) ([]ImportGroupSuggestionOut, error) {
	titles, err := s.deps.Queries.ListTitles(ctx)
	if err != nil {
		return nil, err
	}
	nameTokens := tokensOf(matchName)
	matchKey := normalizeTitleKey(matchName)
	matchKeyNoYear := normalizeTitleKeyNoYear(matchName)
	type cand struct {
		out       ImportGroupSuggestionOut
		frac      float64
		nameLower string
		keyMatch  bool
	}
	var cands []cand
	for _, title := range titles {
		tt := tokensOf(title.Name)
		if len(tt) == 0 {
			continue
		}
		frac := float64(tokensIntersection(tt, nameTokens)) / float64(len(tt))
		if frac < 0.34 {
			continue
		}
		yearInName := false
		if title.Year.Valid {
			yearInName = nameTokens[fmt.Sprintf("%d", title.Year.Int64)]
			if yearInName {
				frac += 0.1
			}
		}
		tKey := normalizeTitleKey(title.Name)
		keyMatch := matchKey == tKey || (yearInName && matchKeyNoYear == tKey)
		cands = append(cands, cand{
			frac:      frac,
			nameLower: strings.ToLower(title.Name),
			keyMatch:  keyMatch,
			out: ImportGroupSuggestionOut{
				TitleID: title.ID, TitleName: title.Name, Kind: title.Kind,
				Year:  int64PtrOrNil(title.Year),
				Score: fmtFractionToPercent(capFraction(frac)),
			},
		})
	}
	sort.SliceStable(cands, func(i, j int) bool {
		if cands[i].frac != cands[j].frac {
			return cands[i].frac > cands[j].frac
		}
		if cands[i].nameLower != cands[j].nameLower {
			return cands[i].nameLower < cands[j].nameLower
		}
		return cands[i].out.TitleID < cands[j].out.TitleID
	})
	// Preselect only a lone exact match; ambiguity means the user picks.
	// If the lone exact match ranks below the top 3, promote it into
	// the returned slice so preselect is not silently lost.
	exact := 0
	exactIdx := -1
	for i, c := range cands {
		if c.keyMatch {
			exact++
			exactIdx = i
		}
	}
	if exact == 1 && exactIdx >= 3 {
		c := cands[exactIdx]
		copy(cands[2:exactIdx], cands[3:exactIdx+1])
		cands[2] = c
	}
	out := []ImportGroupSuggestionOut{}
	for i, c := range cands {
		if i >= 3 {
			break
		}
		c.out.Preselect = c.keyMatch && exact == 1
		out = append(out, c.out)
	}
	return out, nil
}

// buildImportGroups groups scanned files into assignment units:
// series folders (season subfolders rolled up), single-video movie
// folders, and loose files directly under the scan root (each its
// own unit). Group order follows first-seen scan order.
func (s *Server) buildImportGroups(ctx context.Context, root string, paths []string, durations []*int64) ([]ImportGroupOut, error) {
	type groupAcc struct {
		root      string
		kind      string // "" until finalised by item count
		items     []ImportScanItemOut
		matchName string
	}
	var order []string
	byKey := map[string]*groupAcc{}
	cleanRoot := filepath.Clean(root)
	for i, path := range paths {
		info, statErr := os.Stat(path)
		if statErr != nil {
			continue
		}
		parent := filepath.Dir(path)
		parentName := filepath.Base(parent)
		season, number, matched := scraper.ParseEpisodeTagInContext(filepath.Base(path), parentName)
		var parsed *ParsedEpisodeOut
		if matched {
			parsed = &ParsedEpisodeOut{Season: season, Episode: number}
		}
		var seasonHint, numberHint *int64
		if matched {
			seasonHint = int64ValuePtr(int64(season))
			numberHint = int64ValuePtr(int64(number))
		} else {
			if sn, ok := seasonFolderNumber(parentName); ok {
				seasonHint = int64ValuePtr(int64(sn))
			}
			if tn := trailingEpisodeNumber(path); tn > 0 {
				numberHint = int64ValuePtr(int64(tn))
			}
		}
		item := ImportScanItemOut{
			Path: path, SizeBytes: info.Size(), DurationSeconds: durations[i], ParsedEpisode: parsed,
			SeasonHint: seasonHint, NumberHint: numberHint, ParentName: parentName,
		}
		var key, kind, matchName string
		if _, isSeason := seasonFolderNumber(parentName); isSeason {
			seriesRoot := filepath.Clean(filepath.Dir(parent))
			if seriesRoot == cleanRoot || !pathWithin(seriesRoot, cleanRoot) {
				seriesRoot = cleanRoot
			}
			key, kind, matchName = seriesRoot, "series", filepath.Base(seriesRoot)
		} else if filepath.Clean(parent) == cleanRoot {
			key, kind = path, "file"
			matchName = strings.TrimSuffix(filepath.Base(path), filepath.Ext(path))
		} else {
			key, matchName = parent, parentName
		}
		g, ok := byKey[key]
		if !ok {
			g = &groupAcc{root: key, kind: kind, matchName: matchName}
			byKey[key] = g
			order = append(order, key)
		}
		g.items = append(g.items, item)
	}
	groups := []ImportGroupOut{}
	for _, key := range order {
		g := byKey[key]
		kind := g.kind
		folderName := g.matchName
		folderPath := g.root
		if kind == "" {
			if len(g.items) == 1 {
				kind = "movie"
			} else {
				kind = "series"
			}
		}
		if kind == "file" {
			folderPath = filepath.Dir(g.root)
		}
		suggestions, err := s.groupSuggestions(ctx, g.matchName)
		if err != nil {
			return nil, err
		}
		groups = append(groups, ImportGroupOut{
			ID: g.root, Kind: kind, FolderName: folderName, FolderPath: folderPath,
			Items: g.items, Suggestions: suggestions,
		})
	}
	return groups, nil
}

func int64ValuePtr(v int64) *int64 { return &v }

// resolveEpisodeNumbers determines (season, number) for a TV commit
// item: explicit item overrides win, then the parsed SxxExx tag,
// then the season folder (season) or trailing bare number (number).
func resolveEpisodeNumbers(src string, item ImportCommitItem) (int64, int64, string) {
	parent := filepath.Dir(src)
	pSeason, pNumber, matched := scraper.ParseEpisodeTagInContext(filepath.Base(src), filepath.Base(parent))
	season := int64(1)
	if sn, ok := seasonFolderNumber(filepath.Base(parent)); ok {
		season = int64(sn)
	}
	if matched {
		season = int64(pSeason)
	}
	if item.SeasonNumber != nil {
		season = *item.SeasonNumber
	}
	number := int64(0)
	if matched {
		number = int64(pNumber)
	} else if tn := trailingEpisodeNumber(src); tn > 0 {
		number = int64(tn)
	}
	if item.EpisodeNumber != nil {
		number = *item.EpisodeNumber
	}
	if number < 1 {
		return 0, 0, "Episode number needed for this file"
	}
	if season < 0 {
		season = 1
	}
	return season, number, ""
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
	pairs             []filemove.Pair
	createdTitleIDs   []int64
	createdEpisodeIDs []int64
	createdSeasonIDs  []int64
}

func (s *Server) findReusableTitle(ctx context.Context, kind, name string, year *int64) (*sqlc.Title, error) {
	all, err := s.deps.Queries.ListTitles(ctx)
	if err != nil {
		return nil, err
	}
	for i := range all {
		t := all[i]
		if t.Kind != kind || !strings.EqualFold(t.Name, name) {
			continue
		}
		if (t.Year.Valid && year != nil && t.Year.Int64 == *year) ||
			(!t.Year.Valid && year == nil) {
			return &t, nil
		}
	}
	return nil, nil
}

func episodeBySeasonNumber(eps []sqlc.Episode, season, number int64) *sqlc.Episode {
	for i := range eps {
		if eps[i].SeasonNumber.Valid && eps[i].SeasonNumber.Int64 == season &&
			eps[i].Number.Valid && eps[i].Number.Int64 == number {
			return &eps[i]
		}
	}
	return nil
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
		title = tt
		dest = downloads.DestPathFor(s.deps.Config.LibraryPath, title.Name, int64PtrOrNil(title.Year), title.Kind,
			ep.ID, strPtrOrNil(ep.Filename), strPtrOrNil(ep.Name), strPtrOrNil(ep.FileUrl), int64PtrOrNil(ep.SeasonNumber))
	} else if item.TitleID != nil {
		tt, err := s.deps.Queries.GetTitle(ctx, *item.TitleID)
		if errors.Is(err, sql.ErrNoRows) {
			return result("Title not found")
		}
		if err != nil {
			return result(err.Error())
		}
		title = tt
		if tt.Kind == "movie" {
			ep, err := s.deps.Queries.GetFirstEpisodeByTitle(ctx, tt.ID)
			if err == nil {
				episode = &ep
				dest = downloads.DestPathFor(s.deps.Config.LibraryPath, title.Name, int64PtrOrNil(title.Year), title.Kind,
					ep.ID, strPtrOrNil(ep.Filename), strPtrOrNil(ep.Name), strPtrOrNil(ep.FileUrl), int64PtrOrNil(ep.SeasonNumber))
			} else if errors.Is(err, sql.ErrNoRows) {
				createName, createKind, createYear = tt.Name, "movie", int64PtrOrNil(tt.Year)
				reuseTitle = &tt
				dest = filepath.Join(s.deps.Config.LibraryPath, "Movies", titleDirName(tt.Name, int64PtrOrNil(tt.Year)),
					downloads.SanitizeComponent(filepath.Base(src)))
			} else {
				return result(err.Error())
			}
		} else {
			season, number, errText := resolveEpisodeNumbers(src, item)
			if errText != "" {
				return result(errText)
			}
			eps, err := s.deps.Queries.ListEpisodesByTitle(ctx, tt.ID)
			if err != nil {
				return result(err.Error())
			}
			if found := episodeBySeasonNumber(eps, season, number); found != nil {
				episode = found
				dest = downloads.DestPathFor(s.deps.Config.LibraryPath, tt.Name, int64PtrOrNil(tt.Year), tt.Kind,
					found.ID, strPtrOrNil(found.Filename), strPtrOrNil(found.Name), strPtrOrNil(found.FileUrl), int64PtrOrNil(found.SeasonNumber))
			} else {
				createName, createKind, createYear = tt.Name, "tv", int64PtrOrNil(tt.Year)
				createSeason, createNumber = season, number
				reuseTitle = &tt
				dest = filepath.Join(s.deps.Config.LibraryPath, "TV", titleDirName(tt.Name, int64PtrOrNil(tt.Year)),
					fmt.Sprintf("Season %02d", season), downloads.SanitizeComponent(filepath.Base(src)))
			}
		}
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
		if createSeason < 0 || createNumber < 1 {
			return result("Season must be >= 0 and episode must be >= 1")
		}
		// Reuse an existing series with the same name+year (also
		// covers earlier items in the same batch).
		var err error
		reuseTitle, err = s.findReusableTitle(ctx, "tv", name, createYear)
		if err != nil {
			return result(err.Error())
		}
		if reuseTitle != nil {
			title = *reuseTitle
			eps, err := s.deps.Queries.ListEpisodesByTitle(ctx, title.ID)
			if err != nil {
				return result(err.Error())
			}
			if found := episodeBySeasonNumber(eps, createSeason, createNumber); found != nil {
				episode = found
				dest = downloads.DestPathFor(s.deps.Config.LibraryPath, title.Name, int64PtrOrNil(title.Year), title.Kind,
					found.ID, strPtrOrNil(found.Filename), strPtrOrNil(found.Name), strPtrOrNil(found.FileUrl), int64PtrOrNil(found.SeasonNumber))
			}
		}
		if episode == nil {
			dest = filepath.Join(s.deps.Config.LibraryPath, "TV", titleDirName(createName, createYear),
				fmt.Sprintf("Season %02d", createSeason), downloads.SanitizeComponent(filepath.Base(src)))
		}
	} else if item.NewMovie != nil {
		name := strings.TrimSpace(item.NewMovie.Name)
		if name == "" {
			return result("New movie name is required")
		}
		createName, createKind, createYear = name, "movie", item.NewMovie.Year
		var err error
		reuseTitle, err = s.findReusableTitle(ctx, "movie", name, createYear)
		if err != nil {
			return result(err.Error())
		}
		if reuseTitle != nil {
			title = *reuseTitle
			ep, err := s.deps.Queries.GetFirstEpisodeByTitle(ctx, title.ID)
			if err == nil {
				episode = &ep
				dest = downloads.DestPathFor(s.deps.Config.LibraryPath, title.Name, int64PtrOrNil(title.Year), title.Kind,
					ep.ID, strPtrOrNil(ep.Filename), strPtrOrNil(ep.Name), strPtrOrNil(ep.FileUrl), int64PtrOrNil(ep.SeasonNumber))
			} else if !errors.Is(err, sql.ErrNoRows) {
				return result(err.Error())
			}
		}
		if episode == nil {
			dest = filepath.Join(s.deps.Config.LibraryPath, "Movies", titleDirName(createName, createYear),
				downloads.SanitizeComponent(filepath.Base(src)))
		}
	} else {
		return result("One of episode_id, title_id, new_tv, or new_movie is required")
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

	outcome := &commitOutcome{pairs: movedPairs}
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
				outcome.createdTitleIDs = append(outcome.createdTitleIDs, title.ID)
			}
			season, err := q.GetSeasonByTitleNumber(ctx, sqlc.GetSeasonByTitleNumberParams{TitleID: title.ID, Number: createSeason})
			if errors.Is(err, sql.ErrNoRows) {
				season, err = q.InsertSeason(ctx, sqlc.InsertSeasonParams{TitleID: title.ID, Number: createSeason})
				if err != nil {
					return err
				}
				outcome.createdSeasonIDs = append(outcome.createdSeasonIDs, season.ID)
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
			outcome.createdEpisodeIDs = append(outcome.createdEpisodeIDs, created.ID)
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
	if err != nil {
		for i := len(movedPairs) - 1; i >= 0; i-- {
			if rbErr := filemove.MoveOne(movedPairs[i].To, movedPairs[i].From); rbErr != nil {
				s.deps.Logger.Warn("failed to roll back import move", "src", src, "error", rbErr)
			} else if s.deps.Config != nil {
				pruneEmptyDirs(resolvePath(s.deps.Config.LibraryPath), filepath.Dir(movedPairs[i].To))
			}
		}
		return result(err.Error())
	}
	destCopy := dest
	return ImportCommitResultOut{SrcPath: item.SrcPath, OK: true, DestPath: &destCopy}, outcome
}

func titleDirName(name string, year *int64) string {
	dir := downloads.SanitizeComponent(name)
	if year != nil {
		dir = fmt.Sprintf("%s (%d)", dir, *year)
	}
	return dir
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
		return
	}
	if s != nil && s.deps.Config != nil {
		pruneEmptyDirs(resolvePath(s.deps.Config.LibraryPath), filepath.Dir(dest))
	}
}

// moveFile is rename with a cross-device copy+remove fallback.
