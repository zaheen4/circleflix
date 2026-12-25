package api

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/danielgtaylor/huma/v2"

	"github.com/zaheen4/circleflix/internal/db/sqlc"
	"github.com/zaheen4/circleflix/internal/metadata"
	"github.com/zaheen4/circleflix/internal/scraper"
)

// ---- output shapes (schemas.py parity) ----------------------------------

// PreviewEpisodeOut mirrors schemas.PreviewEpisodeOut.
type PreviewEpisodeOut struct {
	Filename     string  `json:"filename"`
	FileURL      string  `json:"file_url"`
	SizeBytes    *int64  `json:"size_bytes"`
	Quality      *string `json:"quality"`
	SeasonNumber *int64  `json:"season_number"`
	Number       *int64  `json:"number"`
	Matched      bool    `json:"matched"`
}

// PreviewFolderOut mirrors schemas.PreviewFolderOut.
type PreviewFolderOut struct {
	BaseURL            string              `json:"base_url"`
	Host               string              `json:"host"`
	KindGuess          string              `json:"kind_guess"`
	SeasonNumber       *int64              `json:"season_number"`
	Episodes           []PreviewEpisodeOut `json:"episodes"`
	Subfolders         []string            `json:"subfolders"`
	UnmatchedFilenames []string            `json:"unmatched_filenames"`
	TotalBytes         *int64              `json:"total_bytes"`
}

// QualityTotalOut mirrors schemas.QualityTotalOut.
type QualityTotalOut struct {
	Quality      *string `json:"quality"`
	EpisodeCount int64   `json:"episode_count"`
	TotalBytes   *int64  `json:"total_bytes"`
}

// PossibleDuplicateOut mirrors schemas.PossibleDuplicateOut.
type PossibleDuplicateOut struct {
	TitleID      int64    `json:"title_id"`
	Name         string   `json:"name"`
	Year         *int64   `json:"year"`
	Hosts        []string `json:"hosts"`
	EpisodeCount int64    `json:"episode_count"`
}

// ResolveOut mirrors schemas.ResolveOut.
type ResolveOut struct {
	URL                string                `json:"url"`
	KindGuess          string                `json:"kind_guess"`
	EpisodeCount       int64                 `json:"episode_count"`
	TotalBytes         *int64                `json:"total_bytes"`
	Folders            []PreviewFolderOut    `json:"folders"`
	Qualities          []QualityTotalOut     `json:"qualities"`
	UnmatchedFilenames []string              `json:"unmatched_filenames"`
	PossibleDuplicate  *PossibleDuplicateOut `json:"possible_duplicate"`
}

// PostSummaryOut mirrors schemas.PostSummaryOut.
type PostSummaryOut struct {
	PostID        int64    `json:"post_id"`
	Name          string   `json:"name"`
	Year          *string  `json:"year"`
	Quality       *string  `json:"quality"`
	Type          string   `json:"type"`
	ImageURL      *string  `json:"image_url"`
	ImageFilename *string  `json:"image_filename"`
	Categories    []string `json:"categories"`
	Tags          []string `json:"tags"`
}

// PostSearchOut mirrors schemas.PostSearchOut.
type PostSearchOut struct {
	Results []PostSummaryOut `json:"results"`
}

// EpisodeSearchOut is one unified-search episode hit: enough to
// render the palette row and deep-link playback (playPath needs
// id/season/number/name + the title's name/year).
type EpisodeSearchOut struct {
	ID            int64   `json:"id"`
	TitleID       int64   `json:"title_id"`
	TitleName     string  `json:"title_name"`
	TitleKind     string  `json:"title_kind"`
	TitleYear     *int64  `json:"title_year"`
	PosterRelpath *string `json:"poster_relpath"`
	SeasonNumber  *int64  `json:"season_number"`
	Number        *int64  `json:"number"`
	Name          *string `json:"name"`
	Filename      *string `json:"filename"`
}

// UnifiedSearchOut mirrors schemas.UnifiedSearchOut.
type UnifiedSearchOut struct {
	Library     []TitleOut         `json:"library"`
	Episodes    []EpisodeSearchOut `json:"episodes"`
	Remote      []PostSummaryOut   `json:"remote"`
	RemoteError *string            `json:"remote_error"`
	DidYouMean  *string            `json:"did_you_mean"`
}

// IndexRootOut mirrors schemas.IndexRootOut.
type IndexRootOut struct {
	Group string `json:"group"`
	Name  string `json:"name"`
	URL   string `json:"url"`
}

// SourceRootsOut mirrors schemas.SourceRootsOut.
type SourceRootsOut struct {
	Roots []IndexRootOut `json:"roots"`
}

// FolderEntryOut mirrors schemas.FolderEntryOut.
type FolderEntryOut struct {
	Name       string `json:"name"`
	URL        string `json:"url"`
	SizeBytes  *int64 `json:"size_bytes"`
	IsDir      bool   `json:"is_dir"`
	ChildCount *int64 `json:"child_count"`
}

// FolderListOut mirrors schemas.FolderListOut.
type FolderListOut struct {
	URL     string           `json:"url"`
	Entries []FolderEntryOut `json:"entries"`
}

func postSummaryOut(p scraper.PostSummary) PostSummaryOut {
	cats := p.Categories
	if cats == nil {
		cats = []string{}
	}
	tags := p.Tags
	if tags == nil {
		tags = []string{}
	}
	return PostSummaryOut{
		PostID: p.PostID, Name: p.Name, Year: p.Year, Quality: p.Quality,
		Type: p.Type, ImageURL: p.ImageURL, ImageFilename: p.ImageFilename, Categories: cats, Tags: tags,
	}
}

// ---- preview building (api/sources.build_preview) -----------------------

// folderPathSegment is the last path segment of a folder BaseURL
// (its display name), used as the parent context for episode tags.
func folderPathSegment(baseURL string) string {
	u, err := url.Parse(baseURL)
	if err != nil {
		return ""
	}
	last := strings.TrimRight(unquotePath(u.Path), "/")
	if idx := strings.LastIndex(last, "/"); idx >= 0 {
		last = last[idx+1:]
	}
	return last
}

func folderSeasonNumber(f scraper.SourceFolder) *int64 {
	if f.SeasonName != "" {
		// An explicit but non-numeric season name ("Specials") must
		// not fall back to the URL segment: parentContext already
		// parses bare tags against SeasonName exclusively.
		return scraper.ParseSeasonNumber(f.SeasonName)
	}
	u, err := url.Parse(f.BaseURL)
	if err != nil {
		return nil
	}
	last := strings.TrimRight(unquotePath(u.Path), "/")
	if idx := strings.LastIndex(last, "/"); idx >= 0 {
		last = last[idx+1:]
	}
	if last == "" {
		return nil
	}
	return scraper.ParseSeasonNumber(last)
}

func unquotePath(p string) string {
	if u, err := url.PathUnescape(p); err == nil {
		return u
	}
	return p
}

func videoEntries(f scraper.SourceFolder) []scraper.DirEntry {
	out := []scraper.DirEntry{}
	for _, e := range f.Entries {
		if !e.IsDir && scraper.IsVideoFile(e.Name) {
			out = append(out, e)
		}
	}
	return out
}

func aggregateKind(folders []scraper.SourceFolder) string {
	guesses := map[string]bool{}
	for _, f := range folders {
		guesses[strings.ToLower(strings.TrimSpace(f.KindGuess))] = true
	}
	hasVideos := false
	for _, f := range folders {
		for _, e := range videoEntries(f) {
			hasVideos = true
			if _, _, ok := scraper.ParseEpisodeTag(e.Name); ok {
				return "tv"
			}
		}
	}
	if guesses["tv"] {
		return "tv"
	}
	if guesses["movie"] {
		return "movie"
	}
	if hasVideos {
		return "movie"
	}
	return "unknown"
}

// totalOrNone mirrors sources.total_or_none.
func totalOrNone(sizes []*int64) *int64 {
	if len(sizes) == 0 {
		return nil
	}
	var total int64
	for _, s := range sizes {
		if s == nil {
			return nil
		}
		total += *s
	}
	return &total
}

func sizesOf(eps []PreviewEpisodeOut) []*int64 {
	out := make([]*int64, len(eps))
	for i, e := range eps {
		out[i] = e.SizeBytes
	}
	return out
}

func qualitySortKey(q *string) (int, int) {
	if q == nil {
		return 1, 0
	}
	n, err := strconv.Atoi(strings.TrimRight(*q, "pP"))
	if err != nil {
		return 0, 0
	}
	return 0, -n
}

func buildPreview(folders []scraper.SourceFolder, rawURL string) ResolveOut {
	kind := aggregateKind(folders)
	out := ResolveOut{
		URL:                rawURL,
		KindGuess:          kind,
		Folders:            []PreviewFolderOut{},
		Qualities:          []QualityTotalOut{},
		UnmatchedFilenames: []string{},
	}
	sizesByQuality := map[string]*string{} // key -> quality ("" key encodes nil)
	qualitySizes := map[string][]*int64{}
	var allSizes []*int64
	for _, folder := range folders {
		folderSeason := folderSeasonNumber(folder)
		episodes := []PreviewEpisodeOut{}
		for _, entry := range videoEntries(folder) {
			var season, number *int64
			matched := true
			parentContext := folder.SeasonName
			if parentContext == "" {
				parentContext = folderPathSegment(folder.BaseURL)
			}
			if s, n, ok := scraper.ParseEpisodeTagInContext(entry.Name, parentContext); ok {
				si, ni := int64(s), int64(n)
				season, number = &si, &ni
			} else if kind == "tv" {
				season, number = folderSeason, nil
				matched = false
			}
			quality := scraper.ParseQuality(entry.Name)
			episodes = append(episodes, PreviewEpisodeOut{
				Filename: entry.Name, FileURL: entry.URL, SizeBytes: entry.SizeBytes,
				Quality: quality, SeasonNumber: season, Number: number, Matched: matched,
			})
			key := ""
			if quality != nil {
				key = *quality
				sizesByQuality[key] = quality
			}
			qualitySizes[key] = append(qualitySizes[key], entry.SizeBytes)
			allSizes = append(allSizes, entry.SizeBytes)
		}
		out.EpisodeCount += int64(len(episodes))
		unmatched := []string{}
		for _, e := range episodes {
			if !e.Matched {
				unmatched = append(unmatched, e.Filename)
			}
		}
		out.UnmatchedFilenames = append(out.UnmatchedFilenames, unmatched...)
		subfolders := []string{}
		for _, e := range folder.Entries {
			if e.IsDir {
				subfolders = append(subfolders, e.Name)
			}
		}
		out.Folders = append(out.Folders, PreviewFolderOut{
			BaseURL: folder.BaseURL, Host: folder.Host, KindGuess: folder.KindGuess,
			SeasonNumber: folderSeason, Episodes: episodes, Subfolders: subfolders,
			UnmatchedFilenames: unmatched, TotalBytes: totalOrNone(sizesOf(episodes)),
		})
	}
	for key, sizes := range qualitySizes {
		out.Qualities = append(out.Qualities, QualityTotalOut{
			Quality: sizesByQuality[key], EpisodeCount: int64(len(sizes)), TotalBytes: totalOrNone(sizes),
		})
	}
	sort.SliceStable(out.Qualities, func(i, j int) bool {
		ai, bi := qualitySortKey(out.Qualities[i].Quality)
		aj, bj := qualitySortKey(out.Qualities[j].Quality)
		if ai != aj {
			return ai < aj
		}
		return bi < bj
	})
	out.TotalBytes = totalOrNone(allSizes)
	return out
}

// ---- identity derivation (api/sources.derive_identity) ------------------

var (
	qualityTokens = map[string]bool{
		"480p": true, "540p": true, "576p": true, "720p": true, "1080p": true,
		"1440p": true, "2160p": true, "4k": true, "uhd": true, "bluray": true,
		"blu-ray": true, "webdl": true, "web-dl": true, "webrip": true, "web": true,
		"hdrip": true, "dvdrip": true, "brrip": true, "bdrip": true, "x264": true,
		"x265": true, "h264": true, "h265": true, "hevc": true, "xvid": true,
		"aac": true, "ac3": true, "dts": true, "hdr": true, "remux": true,
		"proper": true, "repack": true, "internal": true, "limited": true,
	}
	episodeTagLooseRe = regexp.MustCompile(`(?i)s\d{1,2}[.\-_ ]*e\d{1,3}|\d{1,2}x\d{1,3}`)
	parenYearRe       = regexp.MustCompile(`\(\s*((?:19|20)\d{2})\b[^)]*\)`)
	tokenSplitRe      = regexp.MustCompile(`[._\-]+`)
	bareYearRe        = regexp.MustCompile(`^(?:19|20)\d{2}$`)
	seasonTokRe       = regexp.MustCompile(`(?i)^s\d{1,2}$`)
)

func humanizeFilename(filename string) (string, *int64) {
	stem := filepath.Base(strings.TrimRight(filename, "/"))
	if idx := strings.LastIndex(stem, "."); idx > 0 {
		stem = stem[:idx]
	}
	var year *int64
	if m := parenYearRe.FindStringSubmatchIndex(stem); m != nil {
		n, _ := strconv.ParseInt(stem[m[2]:m[3]], 10, 64)
		year = &n
		stem = stem[:m[0]]
	}
	if loc := episodeTagLooseRe.FindStringIndex(stem); loc != nil {
		stem = stem[:loc[0]]
	}
	tokens := []string{}
	for _, token := range tokenSplitRe.Split(stem, -1) {
		if token == "" {
			continue
		}
		low := strings.ToLower(strings.Trim(token, "()[]"))
		if bareYearRe.MatchString(low) {
			if year == nil {
				n, _ := strconv.ParseInt(low, 10, 64)
				year = &n
			}
			break
		}
		if qualityTokens[low] || low == "season" || seasonTokRe.MatchString(low) {
			break
		}
		tokens = append(tokens, strings.Trim(token, "()[]"))
	}
	name := strings.Join(tokens, " ")
	name = strings.TrimSpace(name)
	if name != "" && name == strings.ToLower(name) {
		name = titleCase(name)
	}
	return name, year
}

func titleCase(s string) string {
	words := strings.Fields(s)
	for i, w := range words {
		if w == "" {
			continue
		}
		words[i] = strings.ToUpper(w[:1]) + w[1:]
	}
	return strings.Join(words, " ")
}

func deriveIdentity(folders []scraper.SourceFolder, preview ResolveOut) (string, *int64) {
	// Common ancestor segment with a parenthesised year.
	var segmentLists [][]string
	for _, f := range folders {
		segs := []string{}
		if u, err := url.Parse(f.BaseURL); err == nil {
			for _, seg := range strings.Split(unquotePath(u.Path), "/") {
				if seg != "" {
					segs = append(segs, seg)
				}
			}
		}
		segmentLists = append(segmentLists, segs)
	}
	if len(segmentLists) > 0 {
		common := []string{}
		minLen := len(segmentLists[0])
		for _, l := range segmentLists {
			if len(l) < minLen {
				minLen = len(l)
			}
		}
		for i := 0; i < minLen; i++ {
			first := segmentLists[0][i]
			same := true
			for _, l := range segmentLists[1:] {
				if l[i] != first {
					same = false
					break
				}
			}
			if !same {
				break
			}
			common = append(common, first)
		}
		if len(common) > 0 {
			name, year := scraper.ParseShowFolder(common[len(common)-1])
			if year != nil {
				return name, year
			}
		}
	}
	for _, fp := range preview.Folders {
		for _, ep := range fp.Episodes {
			if name, year := humanizeFilename(ep.Filename); name != "" {
				return name, year
			}
		}
	}
	for _, f := range folders {
		u, err := url.Parse(f.BaseURL)
		if err != nil {
			continue
		}
		last := strings.TrimRight(unquotePath(u.Path), "/")
		if idx := strings.LastIndex(last, "/"); idx >= 0 {
			last = last[idx+1:]
		}
		if name, year := humanizeFilename(last); name != "" {
			return name, year
		}
	}
	return "Unknown title", nil
}

func absDiff(a, b int64) int64 {
	if a < b {
		return b - a
	}
	return a - b
}

// findDuplicateTitle returns the first title (id order) whose
// normalized name matches, whose kind equals kind (tv/movie only;
// unknown kind never matches), and whose year matches within one
// year — a nil year on either side acts as a wildcard. The ±1
// tolerance covers folder-derived years drifting from a previously
// auto-applied candidate year (festival vs release year).
func (s *Server) findDuplicateTitle(ctx context.Context, normalized string, year *int64, kind string) (*sqlc.Title, error) {
	if s.deps.Queries == nil || normalized == "" {
		return nil, nil
	}
	if kind != "tv" && kind != "movie" {
		return nil, nil
	}
	// ListTitles is id-ordered enough for a first-match scan; fetch all and
	// scan in id order to mirror Python's ORDER BY id.
	titles, err := s.deps.Queries.ListTitles(ctx)
	if err != nil {
		return nil, err
	}
	sort.Slice(titles, func(i, j int) bool { return titles[i].ID < titles[j].ID })
	for i := range titles {
		t := &titles[i]
		if t.Kind != kind || metadata.NormalizeName(t.Name) != normalized {
			continue
		}
		if year == nil || !t.Year.Valid || absDiff(t.Year.Int64, *year) <= 1 {
			return t, nil
		}
	}
	return nil, nil
}

func (s *Server) findPossibleDuplicate(ctx context.Context, folders []scraper.SourceFolder, preview ResolveOut) (*PossibleDuplicateOut, error) {
	if s.deps.Queries == nil {
		return nil, nil
	}
	suggestedName, suggestedYear := deriveIdentity(folders, preview)
	normalized := metadata.NormalizeName(suggestedName)
	t, err := s.findDuplicateTitle(ctx, normalized, suggestedYear, preview.KindGuess)
	if err != nil || t == nil {
		return nil, err
	}
	out := &PossibleDuplicateOut{TitleID: t.ID, Name: t.Name}
	if t.Year.Valid {
		year := t.Year.Int64
		out.Year = &year
	}
	episodes, err := s.deps.Queries.ListEpisodesByTitle(ctx, t.ID)
	if err != nil {
		return nil, err
	}
	out.EpisodeCount = int64(len(episodes))
	sources, err := s.deps.Queries.ListSourcesByTitle(ctx, t.ID)
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	for _, src := range sources {
		if src.Host.Valid && src.Host.String != "" && !seen[src.Host.String] {
			seen[src.Host.String] = true
			out.Hosts = append(out.Hosts, src.Host.String)
		}
	}
	if len(out.Hosts) == 0 {
		for _, ep := range episodes {
			if ep.Host.Valid && ep.Host.String != "" && !seen[ep.Host.String] {
				seen[ep.Host.String] = true
				out.Hosts = append(out.Hosts, ep.Host.String)
			}
		}
	}
	if out.Hosts == nil {
		out.Hosts = []string{}
	}
	return out, nil
}

func postSummaryOuts(results []scraper.PostSummary, limit int) []PostSummaryOut {
	if limit >= 0 && len(results) > limit {
		results = results[:limit]
	}
	out := make([]PostSummaryOut, 0, len(results))
	for _, r := range results {
		out = append(out, postSummaryOut(r))
	}
	return out
}

// ---- registration --------------------------------------------------------

type resolveInput struct {
	Body struct {
		URL string `json:"url" doc:"CircleFTP URL to resolve" minLength:"1"`
	}
}

type resolveOutput struct {
	Body ResolveOut
}

type searchInput struct {
	Q string `query:"q" doc:"Search text (min 2 chars)"`
}

type searchOutput struct {
	Body PostSearchOut
}

type unifiedSearchOutput struct {
	Body UnifiedSearchOut
}

type rootsOutput struct {
	Body SourceRootsOut
}

type listInput struct {
	URL string `query:"url" doc:"CircleFTP folder URL"`
}

type listOutput struct {
	Body FolderListOut
}

const (
	maxCountedDirs    = 25
	childCountWorkers = 4
)

// countFolderChildren fetches each directory entry's listing on a bounded
// worker pool and returns child counts keyed by entry URL. A failed fetch
// omits that entry's count without failing the caller. Results are indexed
// by entry position (each worker writes its own slot), so the output keeps
// the listing order and needs no shared map during the fetches.
func countFolderChildren(ctx context.Context, client *scraper.Client, dirs []scraper.DirEntry) map[string]*int64 {
	counts := make([]*int64, len(dirs))
	if len(dirs) > 0 {
		workers := childCountWorkers
		if workers > len(dirs) {
			workers = len(dirs)
		}
		// Buffer every job: the producer never blocks, so workers can
		// abandon the remaining queue on cancellation without a leak.
		jobs := make(chan int, len(dirs))
		for i := range dirs {
			jobs <- i
		}
		close(jobs)
		var wg sync.WaitGroup
		wg.Add(workers)
		for w := 0; w < workers; w++ {
			go func() {
				defer wg.Done()
				for idx := range jobs {
					if ctx.Err() != nil {
						return
					}
					sub, err := client.FetchFolderListing(ctx, dirs[idx].URL)
					if err != nil {
						continue
					}
					n := int64(len(sub))
					counts[idx] = &n
				}
			}()
		}
		wg.Wait()
	}
	out := make(map[string]*int64, len(dirs))
	for i, e := range dirs {
		if counts[i] != nil {
			out[e.URL] = counts[i]
		}
	}
	return out
}

// HomeFeedOut mirrors the site homepage discovery payload.
type HomeFeedOut struct {
	Latest      []PostSummaryOut `json:"latest"`
	MostVisited []PostSummaryOut `json:"most_visited"`
}

type homeFeedOutput struct{ Body HomeFeedOut }

// CategoryOut is one editorial category node.
type CategoryOut struct {
	ID       int64         `json:"id"`
	Name     string        `json:"name"`
	Type     string        `json:"type"`
	ParentID *int64        `json:"parent_id"`
	Children []CategoryOut `json:"children"`
}

// CategoriesOut wraps the category tree.
type CategoriesOut struct {
	Categories []CategoryOut `json:"categories"`
}

type categoriesOutput struct{ Body CategoriesOut }

type categoryPostsInput struct {
	CategoryID int64 `query:"category_id"`
}

func categoryOut(c scraper.Category) CategoryOut {
	children := []CategoryOut{}
	for _, sub := range c.Children {
		children = append(children, categoryOut(sub))
	}
	return CategoryOut{ID: c.ID, Name: c.Name, Type: c.Type, ParentID: c.ParentID, Children: children}
}

func registerSources(api huma.API, s *Server) {
	huma.Register(api, huma.Operation{
		OperationID: "resolve_source_api_sources_resolve_post",
		Method:      http.MethodPost,
		Path:        "/api/sources/resolve",
		Summary:     "Resolve Source",
		Tags:        []string{"sources"},
	}, func(ctx context.Context, in *resolveInput) (*resolveOutput, error) {
		folders, err := s.deps.Scraper.ResolveSourceURL(ctx, in.Body.URL)
		if err != nil {
			return nil, errUnprocessable(err.Error())
		}
		preview := buildPreview(folders, in.Body.URL)
		dup, err := s.findPossibleDuplicate(ctx, folders, preview)
		if err != nil {
			return nil, internalErr(s, "find possible duplicate", err)
		}
		preview.PossibleDuplicate = dup
		return &resolveOutput{Body: preview}, nil
	})

	huma.Register(api, huma.Operation{
		OperationID: "search_circleftp_posts_api_sources_search_get",
		Method:      http.MethodGet,
		Path:        "/api/sources/search",
		Summary:     "Search CircleFTP Posts",
		Tags:        []string{"sources"},
	}, func(ctx context.Context, in *searchInput) (*searchOutput, error) {
		cleaned := strings.TrimSpace(in.Q)
		if len(cleaned) < 2 {
			return nil, errBadRequest("Type at least 2 characters")
		}
		results, err := s.deps.Scraper.SearchPosts(ctx, cleaned)
		if err != nil {
			return nil, httpErr(http.StatusBadGateway, fmt.Sprintf("CircleFTP search failed: %v", err))
		}
		return &searchOutput{Body: PostSearchOut{Results: postSummaryOuts(results, -1)}}, nil
	})

	huma.Register(api, huma.Operation{
		OperationID: "get_source_roots_api_sources_roots_get",
		Method:      http.MethodGet,
		Path:        "/api/sources/roots",
		Summary:     "Get Source Roots",
		Tags:        []string{"sources"},
	}, func(ctx context.Context, _ *struct{}) (*rootsOutput, error) {
		groups := s.deps.Scraper.FetchIndexTree(ctx)
		out := SourceRootsOut{Roots: []IndexRootOut{}}
		for _, g := range groups {
			for _, r := range g.Roots {
				out.Roots = append(out.Roots, IndexRootOut{Group: g.Name, Name: r.Name, URL: r.URL})
			}
		}
		return &rootsOutput{Body: out}, nil
	})

	huma.Register(api, huma.Operation{
		OperationID: "list_folder_api_sources_list_get",
		Method:      http.MethodGet,
		Path:        "/api/sources/list",
		Summary:     "List Folder",
		Tags:        []string{"sources"},
	}, func(ctx context.Context, in *listInput) (*listOutput, error) {
		if detail := scraper.URLValidationErrorDetail(in.URL); detail != "" {
			detail = strings.ReplaceAll(detail, "can be fetched", "can be browsed")
			return nil, errBadRequest(detail)
		}
		folderURL := in.URL
		if !strings.HasSuffix(folderURL, "/") {
			folderURL += "/"
		}
		entries, err := s.deps.Scraper.FetchFolderListing(ctx, folderURL)
		if err != nil {
			var unsafe *scraper.UnsafeRedirectError
			if errors.As(err, &unsafe) {
				return nil, errBadRequest(err.Error())
			}
			return nil, httpErr(http.StatusBadGateway, err.Error())
		}
		childCounts := map[string]*int64{}
		dirEntries := []scraper.DirEntry{}
		for _, e := range entries {
			if e.IsDir {
				dirEntries = append(dirEntries, e)
			}
		}
		if len(dirEntries) <= maxCountedDirs {
			childCounts = countFolderChildren(ctx, s.deps.Scraper, dirEntries)
		}
		out := FolderListOut{URL: folderURL, Entries: []FolderEntryOut{}}
		for _, e := range entries {
			var child *int64
			if e.IsDir {
				child = childCounts[e.URL]
			}
			out.Entries = append(out.Entries, FolderEntryOut{
				Name: e.Name, URL: e.URL, SizeBytes: e.SizeBytes, IsDir: e.IsDir, ChildCount: child,
			})
		}
		return &listOutput{Body: out}, nil
	})

	huma.Register(api, huma.Operation{
		OperationID: "home_feed_api_sources_home_feed_get",
		Method:      http.MethodGet,
		Path:        "/api/sources/home-feed",
		Summary:     "CircleFTP Home Feed",
		Tags:        []string{"sources"},
	}, func(ctx context.Context, _ *struct{}) (*homeFeedOutput, error) {
		feed, err := s.deps.Scraper.FetchHomeFeed(ctx)
		if err != nil {
			return nil, httpErr(http.StatusBadGateway, fmt.Sprintf("CircleFTP home feed failed: %v", err))
		}
		return &homeFeedOutput{Body: HomeFeedOut{
			Latest:      postSummaryOuts(feed.Latest, -1),
			MostVisited: postSummaryOuts(feed.MostVisited, -1),
		}}, nil
	})

	huma.Register(api, huma.Operation{
		OperationID: "categories_api_sources_categories_get",
		Method:      http.MethodGet,
		Path:        "/api/sources/categories",
		Summary:     "CircleFTP Categories",
		Tags:        []string{"sources"},
	}, func(ctx context.Context, _ *struct{}) (*categoriesOutput, error) {
		cats, err := s.deps.Scraper.FetchCategories(ctx)
		if err != nil {
			return nil, httpErr(http.StatusBadGateway, fmt.Sprintf("CircleFTP categories failed: %v", err))
		}
		out := CategoriesOut{Categories: []CategoryOut{}}
		for _, c := range cats {
			out.Categories = append(out.Categories, categoryOut(c))
		}
		return &categoriesOutput{Body: out}, nil
	})

	huma.Register(api, huma.Operation{
		OperationID: "category_posts_api_sources_category_posts_get",
		Method:      http.MethodGet,
		Path:        "/api/sources/category-posts",
		Summary:     "CircleFTP Category Posts",
		Tags:        []string{"sources"},
	}, func(ctx context.Context, in *categoryPostsInput) (*searchOutput, error) {
		results, err := s.deps.Scraper.CategoryPosts(ctx, in.CategoryID)
		if err != nil {
			return nil, httpErr(http.StatusBadGateway, fmt.Sprintf("CircleFTP category posts failed: %v", err))
		}
		return &searchOutput{Body: PostSearchOut{Results: postSummaryOuts(results, -1)}}, nil
	})
}

func registerUnifiedSearch(api huma.API, s *Server) {
	huma.Register(api, huma.Operation{
		OperationID: "unified_search_api_search_get",
		Method:      http.MethodGet,
		Path:        "/api/search",
		Summary:     "Unified Search",
		Tags:        []string{"search"},
	}, func(ctx context.Context, in *searchInput) (*unifiedSearchOutput, error) {
		cleaned := strings.TrimSpace(in.Q)
		if len(cleaned) < 2 {
			return nil, errBadRequest("Type at least 2 characters")
		}
		return s.unifiedSearch(ctx, cleaned)
	})
}

var episodeCodeRe = regexp.MustCompile(`(?i)^s?(\d{1,2})[xe](\d{1,3})$`)

// parseEpisodeCode extracts (season, episode) from queries like
// "S01E02" or "1x02"; returns (-1, -1) when the query is not a
// bare episode code (the SQL sentinel that never matches).
func parseEpisodeCode(cleaned string) (int64, int64) {
	m := episodeCodeRe.FindStringSubmatch(strings.TrimSpace(cleaned))
	if m == nil {
		return -1, -1
	}
	season, err1 := strconv.ParseInt(m[1], 10, 64)
	episode, err2 := strconv.ParseInt(m[2], 10, 64)
	if err1 != nil || err2 != nil {
		return -1, -1
	}
	return season, episode
}

func (s *Server) unifiedSearch(ctx context.Context, cleaned string) (*unifiedSearchOutput, error) {
	queryNorm := normalizeSearchText(cleaned)
	queryYear, queryToks, hasYear := splitQueryYear(searchTokens(queryNorm))
	queryToks = dropStopwords(queryToks)

	aggRows, err := s.deps.Queries.TitleEpisodeAggregates(ctx)
	if err != nil {
		return nil, internalErr(s, "unified search aggregates", err)
	}
	aggByTitle := map[int64]aggregates{}
	for _, row := range aggRows {
		aggByTitle[row.TitleID] = aggregatesFromRow(row)
	}

	allTitles, err := s.deps.Queries.ListTitlesForSearch(ctx)
	if err != nil {
		return nil, internalErr(s, "unified search titles", err)
	}
	type scoredTitle struct {
		t     sqlc.Title
		score nameMatchScore
	}
	var matched []scoredTitle
	for _, t := range allTitles {
		if sc, ok := scoreNameMatch(queryNorm, queryToks, normalizeSearchText(t.Name), t.Name, int64Ptr(t.Year), queryYear, hasYear); ok {
			matched = append(matched, scoredTitle{t, sc})
		}
	}
	sort.SliceStable(matched, func(i, j int) bool {
		if c := compareScores(matched[i].score, matched[j].score); c != 0 {
			return c < 0
		}
		li, lj := strings.ToLower(matched[i].t.Name), strings.ToLower(matched[j].t.Name)
		if li != lj {
			return li < lj
		}
		return matched[i].t.ID < matched[j].t.ID
	})
	library := []TitleOut{}
	for i, m := range matched {
		if i >= 8 {
			break
		}
		library = append(library, titleOutFrom(m.t, aggByTitle[m.t.ID]))
	}

	episodes := []EpisodeSearchOut{}
	seasonNum, epNum := parseEpisodeCode(cleaned)
	codeFound := episodeCodeRe.MatchString(strings.TrimSpace(cleaned))
	epRows, err := s.deps.Queries.ListEpisodesForSearch(ctx)
	if err != nil {
		return nil, internalErr(s, "unified search episodes", err)
	}
	type scoredEpisode struct {
		r     sqlc.ListEpisodesForSearchRow
		score nameMatchScore
	}
	var epMatched []scoredEpisode
	for _, r := range epRows {
		var sc nameMatchScore
		var ok bool
		if codeFound && r.SeasonNumber.Valid && r.Number.Valid &&
			r.SeasonNumber.Int64 == seasonNum && r.Number.Int64 == epNum {
			sc, ok = nameMatchScore{tier: 0}, true
		} else {
			epName := ""
			if r.Name.Valid {
				epName = r.Name.String
			}
			sc, ok = scoreNameMatch(queryNorm, queryToks, normalizeSearchText(epName), epName, int64Ptr(r.TitleYear), queryYear, hasYear)
		}
		if ok {
			epMatched = append(epMatched, scoredEpisode{r, sc})
		}
	}
	sort.SliceStable(epMatched, func(i, j int) bool {
		if c := compareScores(epMatched[i].score, epMatched[j].score); c != 0 {
			return c < 0
		}
		li, lj := strings.ToLower(epMatched[i].r.TitleName), strings.ToLower(epMatched[j].r.TitleName)
		if li != lj {
			return li < lj
		}
		return epMatched[i].r.ID < epMatched[j].r.ID
	})
	for i, m := range epMatched {
		if i >= 8 {
			break
		}
		r := m.r
		episodes = append(episodes, EpisodeSearchOut{
			ID:            r.ID,
			TitleID:       r.TitleID,
			TitleName:     r.TitleName,
			TitleKind:     r.TitleKind,
			TitleYear:     int64Ptr(r.TitleYear),
			PosterRelpath: strPtr(r.TitlePosterRelpath),
			SeasonNumber:  int64Ptr(r.SeasonNumber),
			Number:        int64Ptr(r.Number),
			Name:          strPtr(r.Name),
			Filename:      strPtr(r.Filename),
		})
	}

	out := UnifiedSearchOut{Library: library, Episodes: episodes, Remote: []PostSummaryOut{}}
	results, err := s.deps.Scraper.SearchPosts(ctx, cleaned)
	if err != nil {
		msg := err.Error()
		out.RemoteError = &msg
		return &unifiedSearchOutput{Body: out}, nil
	}
	out.Remote = postSummaryOuts(results, 8)
	if len(library) == 0 && len(episodes) == 0 && len(out.Remote) == 0 {
		names := make([]string, 0, len(allTitles))
		for _, t := range allTitles {
			names = append(names, t.Name)
		}
		out.DidYouMean = bestDidYouMean(queryToks, names)
	}
	return &unifiedSearchOutput{Body: out}, nil
}

// thumbHandler proxies CircleFTP poster thumbnails with a disk cache
// under <state>/thumb-cache. Hand-rolled (binary response, not Huma).
func (s *Server) thumbHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		notFoundStdlib(w, r)
		return
	}
	image := scraper.ValidImageFilename(r.URL.Query().Get("file"))
	if image == nil {
		writeJSON(w, http.StatusBadRequest, notFoundBody{Detail: "Invalid image filename"})
		return
	}
	cacheFile := filepath.Join(s.deps.Config.StateDir, "thumb-cache", *image)
	var data []byte
	cacheDir := filepath.Dir(cacheFile)
	cachedOK := false
	if withinResolvedDir(cacheDir, cacheFile) {
		if cached, err := os.ReadFile(cacheFile); err == nil {
			// Downscale-on-hit: cache entries written before the
			// ingest bound existed are shrunk (and the cache
			// rewritten) instead of served at source size forever.
			data = metadata.DownscaleImageBytes(cached)
			if !bytes.Equal(data, cached) {
				writeThumbCache(cacheFile, data)
			}
			cachedOK = true
		}
	}
	if !cachedOK {
		fetched, ok := s.deps.Scraper.FetchPosterBytes(r.Context(), *image)
		if !ok {
			writeJSON(w, http.StatusNotFound, notFoundBody{Detail: "Thumbnail not found"})
			return
		}
		data = metadata.DownscaleImageBytes(fetched)
		writeThumbCache(cacheFile, data)
	}
	// Downscaled WebP/GIF bytes are JPEG under the source filename;
	// sniff the magic rather than trusting the extension (nosniff).
	contentType := thumbMediaType(*image)
	switch {
	case len(data) >= 3 && data[0] == 0xff && data[1] == 0xd8 && data[2] == 0xff:
		contentType = "image/jpeg"
	case len(data) >= 4 && data[0] == 0x89 && data[1] == 0x50 && data[2] == 0x4e && data[3] == 0x47:
		contentType = "image/png"
	}
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Cache-Control", "public, max-age=86400")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)
}

func writeThumbCache(cacheFile string, data []byte) {
	dir := filepath.Dir(cacheFile)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return
	}
	tmp, err := os.CreateTemp(dir, ".thumb-*.tmp")
	if err != nil {
		return
	}
	tmpName := tmp.Name()
	defer func() { _ = os.Remove(tmpName) }()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return
	}
	if err := tmp.Close(); err != nil {
		return
	}
	_ = os.Rename(tmpName, cacheFile)
}

func thumbMediaType(filename string) string {
	switch strings.ToLower(filepath.Ext(filename)) {
	case ".png":
		return "image/png"
	case ".webp":
		return "image/webp"
	default:
		return "image/jpeg"
	}
}
