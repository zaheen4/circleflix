package scraper

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"
)

// APIPostBase is the CircleFTP posts API root (new.circleftp.net:5000).
const APIPostBase = "http://new.circleftp.net:5000/api"

// IndexLinksURL is the live index-tree endpoint.
const IndexLinksURL = APIPostBase + "/index-links"

// UserAgentHeader is sent on every CircleFTP fetch (politeness pack).
const UserAgentHeader = "CircleFlix/0.2 (personal local media organizer - bounded listing fetches)"

const folderGuidance = "Please paste a direct CircleFTP folder URL instead " +
	"(an ftp*/index* folder link, e.g. " +
	"http://ftp6.circleftp.net/FILE/English%20%26%20Foreign%20TV%20Series/)."

// MaxRedirects bounds manual redirect following per fetch.
const MaxRedirects = 5

// UnsafeRedirectError mirrors resolver.UnsafeRedirectError.
type UnsafeRedirectError struct{ msg string }

func (e *UnsafeRedirectError) Error() string { return e.msg }

// TooManyRedirectsError mirrors resolver.TooManyRedirectsError.
type TooManyRedirectsError struct{ msg string }

func (e *TooManyRedirectsError) Error() string { return e.msg }

// UnresolvableSourceError mirrors resolver.UnresolvableSourceError.
type UnresolvableSourceError struct{ msg string }

func (e *UnresolvableSourceError) Error() string { return e.msg }

// URLValidationErrorDetail mirrors resolver.circleftp_url_error.
func URLValidationErrorDetail(rawurl string) string {
	u, err := url.Parse(rawurl)
	if err != nil {
		return fmt.Sprintf("Unsupported host '%s': only circleftp.net hosts can be fetched", rawurl)
	}
	host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		shown := scheme
		if shown == "" {
			shown = "(none)"
		}
		return fmt.Sprintf("Unsupported scheme '%s': only http/https CircleFTP URLs can be fetched", shown)
	}
	if host != "circleftp.net" && !strings.HasSuffix(host, ".circleftp.net") {
		shown := host
		if shown == "" {
			shown = rawurl
		}
		return fmt.Sprintf("Unsupported host '%s': only circleftp.net hosts can be fetched", shown)
	}
	return ""
}

// ValidateURL mirrors resolver.validate_circleftp_url.
func ValidateURL(rawurl string) error {
	if detail := URLValidationErrorDetail(rawurl); detail != "" {
		return &UnsafeRedirectError{msg: detail}
	}
	return nil
}

// Client is the CircleFTP resolver client. HTTP must not follow redirects
// itself when constructed via NewClient; injected clients in tests use a
// canned RoundTripper. Callers may fetch concurrently through a
// small bounded pool (folder child counts cap in-flight requests
// at 4); per-request state is local and cache access is
// mutex-guarded.
type Client struct {
	HTTP       *http.Client
	RetryDelay time.Duration
	PostsAPI   string
	IndexURL   string

	mu          sync.Mutex
	indexCache  *indexCacheEntry
	indexFlight bool
	indexCond   *sync.Cond
	now         func() time.Time

	searchMu    sync.Mutex
	searchCache map[string]searchCacheEntry
}

type searchCacheEntry struct {
	at      time.Time
	results []PostSummary
}

type indexCacheEntry struct {
	at      time.Time
	payload []byte
}

const indexCacheTTL = 3600 * time.Second

// NewClient builds a resolver client with manual-redirect semantics.
func NewClient() *Client {
	return &Client{
		HTTP: &http.Client{
			Timeout:       30 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
		RetryDelay: 2 * time.Second,
		PostsAPI:   APIPostBase,
		IndexURL:   IndexLinksURL,
	}
}

func (c *Client) httpClient() *http.Client {
	if c != nil && c.HTTP != nil {
		return c.HTTP
	}
	return NewClient().HTTP
}

func (c *Client) retryDelay() time.Duration {
	if c != nil && c.RetryDelay != 0 {
		return c.RetryDelay
	}
	return 2 * time.Second
}

func (c *Client) postsAPI() string {
	if c != nil && c.PostsAPI != "" {
		return strings.TrimSuffix(c.PostsAPI, "/")
	}
	return APIPostBase
}

func (c *Client) clock() time.Time {
	if c != nil && c.now != nil {
		return c.now()
	}
	return time.Now()
}

var redirectStatuses = map[int]bool{301: true, 302: true, 303: true, 307: true, 308: true}

func sleepCtx(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
			return nil
		}
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// GuardedGet mirrors resolver.get_with_guarded_redirects: the initial URL
// and every redirect hop are re-validated against the circleftp allowlist
// before being requested; 429/5xx retry once per hop after RetryDelay.
// The caller owns closing the returned body.
func (c *Client) GuardedGet(ctx context.Context, rawurl string) (*http.Response, error) {
	current := rawurl
	redirects := 0
	for {
		if err := ValidateURL(current); err != nil {
			return nil, err
		}
		resp, err := c.doOnce(ctx, current)
		if err != nil {
			return nil, err
		}
		if resp.StatusCode == 429 || resp.StatusCode >= 500 {
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
			if err := sleepCtx(ctx, c.retryDelay()); err != nil {
				return nil, err
			}
			if err := ValidateURL(current); err != nil {
				return nil, err
			}
			resp, err = c.doOnce(ctx, current)
			if err != nil {
				return nil, err
			}
		}
		if !redirectStatuses[resp.StatusCode] {
			return resp, nil
		}
		location := resp.Header.Get("Location")
		if location == "" {
			return resp, nil
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		redirects++
		if redirects > MaxRedirects {
			return nil, &TooManyRedirectsError{msg: fmt.Sprintf("Too many redirects (>%d) fetching %s", MaxRedirects, rawurl)}
		}
		base, err := url.Parse(current)
		if err != nil {
			return nil, err
		}
		ref, err := url.Parse(location)
		if err != nil {
			return nil, &UnsafeRedirectError{msg: fmt.Sprintf("Unsupported URL '%s': only circleftp.net hosts can be fetched", location)}
		}
		next := base.ResolveReference(ref).String()
		if err := ValidateURL(next); err != nil {
			return nil, err
		}
		current = next
	}
}

func (c *Client) doOnce(ctx context.Context, rawurl string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawurl, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", UserAgentHeader)
	return c.httpClient().Do(req)
}

// SourceFolder mirrors resolver.SourceFolder.
type SourceFolder struct {
	BaseURL   string
	Host      string
	KindGuess string
	// SeasonName, when set from a post's content grouping, is the
	// authoritative season context for episode-tag parsing.
	SeasonName string
	Entries    []DirEntry
}

// IndexRoot mirrors resolver.IndexRoot.
type IndexRoot struct {
	Name string
	URL  string
}

// IndexGroup mirrors resolver.IndexGroup.
type IndexGroup struct {
	Name  string
	Roots []IndexRoot
}

// EmbeddedIndexRoots mirrors resolver.INDEX_ROOTS (captured 2026-12-11).
var EmbeddedIndexRoots = []IndexRoot{
	{Name: "Animation Movies", URL: "http://ftp5.circleftp.net/FILE/Animation%20Movies/"},
	{Name: "Animation Dubbed Movies", URL: "http://ftp5.circleftp.net/FILE/Animation%20Dubbed%20Movies/"},
	{Name: "English Movies 1 (1995-2015)", URL: "http://index.circleftp.net/FILE/English%20Movies/"},
	{Name: "English Movies 2 (2016-2024)", URL: "http://index2.circleftp.net/FILE/English%20Movies/"},
	{Name: "English & Foreign Dubbed 1  (1995-2015)", URL: "http://index.circleftp.net/FILE/English%20%26%20Foreign%20Dubbed%20Movies/"},
	{Name: "English & Foreign Dubbed 2 (2016-2024)", URL: "http://index2.circleftp.net/FILE/English%20%26%20Foreign%20Dubbed%20Movies/"},
	{Name: "Foreign Language Movies ", URL: "http://ftp5.circleftp.net/FILE/Foreign%20Language%20Movies/"},
	{Name: "Hindi Movies", URL: "http://index1.circleftp.net/FILE/Hindi%20Movies/"},
	{Name: "Tamil Telugu & Others (2000-2023)", URL: "http://ftp17.circleftp.net/FILE/Tamil%20Telugu%20%26%20Others/"},
	{Name: "Tamil Telugu & Others (2024-)", URL: "http://ftp13.circleftp.net/FILE/Tamil%20Telugu%20%26%20Others/"},
	{Name: "Tamil Telugu & Others Hindi Dubbed (2000-2023)", URL: "http://ftp17.circleftp.net/FILE/Tamil%20Telugu%20%26%20Others%20Hindi%20Dubbed/"},
	{Name: "Tamil Telugu & Others Hindi Dubbed (2024-)", URL: "http://ftp13.circleftp.net/FILE/Tamil%20Telugu%20%26%20Others%20Hindi%20Dubbed/"},
	{Name: "English & Foreign TV Series FTP 4", URL: "http://ftp4.circleftp.net/FILE/English%20%26%20Foreign%20TV%20Series/"},
	{Name: "English & Foreign TV Series FTP 6", URL: "http://ftp6.circleftp.net/FILE/English%20%26%20Foreign%20TV%20Series/"},
	{Name: "English & Foreign TV Series FTP 9", URL: "http://ftp9.circleftp.net/FILE/English%20%26%20Foreign%20TV%20Series/"},
	{Name: "English & Foreign TV Series FTP 10", URL: "http://ftp10.circleftp.net/FILE/File/English%20%26%20Foreign%20TV%20Series/"},
	{Name: "English & Foreign TV Series FTP 12", URL: "http://ftp12.circleftp.net/FILE/English%20%26%20Foreign%20TV%20Series/"},
	{Name: "English & Foreign TV Series FTP 11", URL: "http://ftp11.circleftp.net/FILE/English%20%26%20Foreign%20TV%20Series/"},
	{Name: "English & Foreign TV Series FTP 7", URL: "http://ftp7.circleftp.net/FILE/English%20%26%20Foreign%20TV%20Series/"},
	{Name: "English & Foreign Anime TV Series 1", URL: "http://ftp15.circleftp.net/FILE/English%20%26%20Foreign%20Anime%20Series/"},
	{Name: "English & Foreign Anime TV Series 2", URL: "http://ftp17.circleftp.net/FILE/English%20%26%20Foreign%20Anime%20Series/"},
	{Name: "Hindi TV Series", URL: "http://ftp8.circleftp.net/FILE/Hindi%20TV%20Series/"},
	{Name: "Dubbed TV Series & Shows", URL: "http://ftp16.circleftp.net/FILE/Dubbed%20TV%20Series%20%26%20Shows/"},
	{Name: "Indian TV Shows", URL: "http://ftp8.circleftp.net/FILE/Indian%20TV%20Shows/"},
	{Name: "English Awards", URL: "http://ftp5.circleftp.net/FILE/English%20Awards%20Show/"},
	{Name: "Hindi Awards", URL: "http://ftp8.circleftp.net/FILE/Hindi%20Awards%20Shows/"},
	{Name: "Mobile Apps & Games", URL: "http://ftp3.circleftp.net/FILE/Android%20Apps%20%26%20Games/"},
	{Name: "Software", URL: "http://ftp3.circleftp.net/FILE/Software/"},
	{Name: "Games 1", URL: "http://ftp2.circleftp.net/FILE/GAMES%20-%20PC/"},
	{Name: "Games 2", URL: "http://ftp14.circleftp.net/FILE/GAMES%20-%20PC%202/"},
	{Name: "Games 3", URL: "http://ftp18.circleftp.net/FILE/GAMES%20-%20PC%203/"},
	{Name: "PC Games Backup", URL: "http://ftp14.circleftp.net/FILE/PC%20Game%20Backup/"},
	{Name: "Console Games", URL: "http://ftp14.circleftp.net/FILE/Consoles%20Game/"},
	{Name: "WWE", URL: "http://ftp5.circleftp.net/FILE/WWE%20Wrestling/"},
	{Name: "Tutorial & Courses", URL: "http://ftp3.circleftp.net/FILE/Tutorials%20%26%20Training/"},
	{Name: "Documentary", URL: "http://ftp5.circleftp.net/FILE/Documentary/"},
}

func fallbackGroupName(name string) string {
	lower := strings.ToLower(name)
	switch {
	case strings.Contains(lower, "award"):
		return "Award Shows"
	case strings.Contains(lower, "movie"):
		return "Movies"
	case strings.Contains(lower, "tv") || strings.Contains(lower, "series") || strings.Contains(lower, "shows"):
		return "TV Series"
	case strings.Contains(lower, "game") || strings.Contains(lower, "software") || strings.Contains(lower, "apps"):
		return "Apps & Games"
	default:
		return "Other"
	}
}

func fallbackIndexTree() []IndexGroup {
	order := []string{}
	groups := map[string][]IndexRoot{}
	for _, root := range EmbeddedIndexRoots {
		g := fallbackGroupName(root.Name)
		if _, ok := groups[g]; !ok {
			order = append(order, g)
		}
		groups[g] = append(groups[g], root)
	}
	out := []IndexGroup{}
	for _, name := range order {
		out = append(out, IndexGroup{Name: name, Roots: groups[name]})
	}
	return out
}

type indexNode struct {
	Name     string      `json:"name"`
	Link     string      `json:"link"`
	Children []indexNode `json:"children"`
}

func flattenIndexLinks(payload []byte) []IndexRoot {
	nodes := parseIndexNodes(payload)
	roots := []IndexRoot{}
	seen := map[string]bool{}
	var walk func(list []indexNode)
	walk = func(list []indexNode) {
		for _, node := range list {
			link := strings.TrimSpace(node.Link)
			if strings.HasPrefix(link, "http") && !seen[link] {
				seen[link] = true
				roots = append(roots, IndexRoot{Name: strings.TrimSpace(node.Name), URL: link})
			}
			walk(node.Children)
		}
	}
	walk(nodes)
	return roots
}

func parseIndexNodes(payload []byte) []indexNode {
	var obj struct {
		IndexLinks []indexNode `json:"indexLinks"`
	}
	if err := json.Unmarshal(payload, &obj); err == nil && obj.IndexLinks != nil {
		return obj.IndexLinks
	}
	var list []indexNode
	if err := json.Unmarshal(payload, &list); err == nil {
		return list
	}
	return nil
}

// ParseIndexTree mirrors resolver.parse_index_tree.
func ParseIndexTree(payload []byte) []IndexGroup {
	nodes := parseIndexNodes(payload)
	groups := []IndexGroup{}
	var other []IndexRoot
	seen := map[string]bool{}
	var collect func(list []indexNode) []IndexRoot
	collect = func(list []indexNode) []IndexRoot {
		roots := []IndexRoot{}
		for _, node := range list {
			link := strings.TrimSpace(node.Link)
			if strings.HasPrefix(link, "http") && !seen[link] {
				seen[link] = true
				roots = append(roots, IndexRoot{Name: strings.TrimSpace(node.Name), URL: link})
			}
			roots = append(roots, collect(node.Children)...)
		}
		return roots
	}
	for _, node := range nodes {
		link := strings.TrimSpace(node.Link)
		if len(node.Children) > 0 {
			roots := collect(node.Children)
			if len(roots) > 0 {
				name := strings.TrimSpace(node.Name)
				if name == "" {
					name = "Other"
				}
				groups = append(groups, IndexGroup{Name: name, Roots: roots})
			}
		} else if strings.HasPrefix(link, "http") {
			other = append(other, collect([]indexNode{node})...)
		}
	}
	if len(other) > 0 {
		groups = append(groups, IndexGroup{Name: "Other", Roots: other})
	}
	return groups
}

// FetchIndexTree mirrors resolver.fetch_index_tree (live with 3600s
// success-only cache; embedded grouped fallback otherwise).
func (c *Client) FetchIndexTree(ctx context.Context) []IndexGroup {
	payload := c.fetchIndexLinksPayload(ctx)
	if payload == nil {
		return fallbackIndexTree()
	}
	groups := ParseIndexTree(payload)
	if len(groups) == 0 {
		return fallbackIndexTree()
	}
	return groups
}

func (c *Client) fetchIndexLinksPayload(ctx context.Context) []byte {
	c.mu.Lock()
	if c.indexCond == nil {
		c.indexCond = sync.NewCond(&c.mu)
	}
	for {
		if c.indexCache != nil && c.clock().Sub(c.indexCache.at) < indexCacheTTL {
			payload := c.indexCache.payload
			c.mu.Unlock()
			return payload
		}
		if !c.indexFlight {
			break
		}
		c.indexCond.Wait()
	}
	c.indexFlight = true
	c.mu.Unlock()

	defer func() {
		c.mu.Lock()
		c.indexFlight = false
		c.indexCond.Broadcast()
		c.mu.Unlock()
	}()

	indexURL := IndexLinksURL
	if c != nil && c.IndexURL != "" {
		indexURL = c.IndexURL
	}
	resp, err := c.GuardedGet(ctx, indexURL)
	if err != nil {
		return nil
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil || len(flattenIndexLinks(body)) == 0 {
		return nil
	}
	c.mu.Lock()
	c.indexCache = &indexCacheEntry{at: c.clock(), payload: body}
	c.mu.Unlock()
	return body
}

func guessKind(baseURL string, entries []DirEntry, payloadType string) string {
	if kind := KindFromPayloadType(payloadType); kind != "" {
		return kind
	}
	for _, e := range entries {
		if !e.IsDir && IsVideoFile(e.Name) {
			if _, _, ok := ParseEpisodeTag(e.Name); ok {
				return "tv"
			}
		}
	}
	for _, e := range entries {
		if e.IsDir && ParseSeasonNumber(e.Name) != nil {
			return "tv"
		}
	}
	if u, err := url.Parse(baseURL); err == nil {
		p := strings.ToLower(unquote(u.Path))
		if strings.Contains(p, "tv series") || strings.Contains(p, "tv shows") {
			return "tv"
		}
	}
	for _, e := range entries {
		if !e.IsDir && IsVideoFile(e.Name) {
			return "movie"
		}
	}
	return "unknown"
}

// splitRawURLSuffix splits rawurl at the first '?' or '#'. Operating
// on the raw string (instead of rebuilding from the decoded path)
// preserves the original percent-escaping exactly: rebuilding via
// url.URL{Path: ...}.String() turns %26 into &, %2B into +, and raw
// parentheses into %28, which some CircleFTP roots reject with 404.
func splitRawURLSuffix(rawurl string) (base, suffix string) {
	if i := strings.IndexAny(rawurl, "?#"); i >= 0 {
		return rawurl[:i], rawurl[i:]
	}
	return rawurl, ""
}

func ensureTrailingSlash(rawurl string) string {
	base, suffix := splitRawURLSuffix(rawurl)
	if !strings.HasSuffix(base, "/") {
		base += "/"
	}
	return base + suffix
}

func parentFolderURL(fileURL string) string {
	base, _ := splitRawURLSuffix(fileURL)
	idx := strings.LastIndex(base, "/")
	if idx < 0 {
		return fileURL
	}
	return base[:idx+1]
}

func entryName(rawurl string) string {
	u, err := url.Parse(rawurl)
	if err != nil {
		return rawurl
	}
	p := strings.TrimRight(u.Path, "/")
	return unquote(p[strings.LastIndex(p, "/")+1:])
}

var contentPathRe = regexp.MustCompile(`^/content/(\d+)/?$`)

func (c *Client) fetchListing(ctx context.Context, rawurl string) ([]DirEntry, error) {
	resp, err := c.GuardedGet(ctx, rawurl)
	if err != nil {
		return nil, &UnresolvableSourceError{msg: err.Error() + ". " + folderGuidance}
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, &UnresolvableSourceError{msg: fmt.Sprintf("Could not fetch folder %s (HTTP %d). %s", rawurl, resp.StatusCode, folderGuidance)}
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return nil, &UnresolvableSourceError{msg: fmt.Sprintf("Could not fetch folder %s (%v). %s", rawurl, err, folderGuidance)}
	}
	return ParseListing(string(body), rawurl), nil
}

// FetchFolderListing mirrors sources.fetch_folder_listing: guarded fetch
// of one folder listing. Unsafe redirect targets surface as
// *UnsafeRedirectError (API maps to 400); other failures as plain errors
// carrying the Python FolderFetchError messages (API maps to 502).
// FolderFetchError mirrors sources.FolderFetchError (message text is
// user-facing Python parity; the type keeps it out of formatted errors).
type FolderFetchError struct{ msg string }

func (e *FolderFetchError) Error() string { return e.msg }

func (c *Client) FetchFolderListing(ctx context.Context, rawurl string) ([]DirEntry, error) {
	resp, err := c.GuardedGet(ctx, rawurl)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, &FolderFetchError{msg: fmt.Sprintf("Could not fetch folder %s (HTTP %d)", rawurl, resp.StatusCode)}
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return nil, &FolderFetchError{msg: fmt.Sprintf("Could not fetch folder %s: %v", rawurl, err)}
	}
	return ParseListing(string(body), rawurl), nil
}

const maxEnrichFolders = 12

// enrichWorkers bounds concurrent folder-listing fetches during
// post enrichment (independent HTTP GETs; each worker writes only
// its own folder index, so results stay order-stable).
const enrichWorkers = 4

func (c *Client) enrichPostFolderSizes(ctx context.Context, folders []SourceFolder) []SourceFolder {
	limit := len(folders)
	if limit > maxEnrichFolders {
		limit = maxEnrichFolders
	}
	if limit == 0 {
		return folders
	}
	enrichOne := func(i int) {
		listing, err := c.fetchListing(ctx, folders[i].BaseURL)
		if err != nil {
			return
		}
		sizes := map[string]*int64{}
		for _, e := range listing {
			if e.SizeBytes != nil {
				sizes[unquote(e.Name)] = e.SizeBytes
			}
		}
		if len(sizes) == 0 {
			return
		}
		for j := range folders[i].Entries {
			if s, ok := sizes[folders[i].Entries[j].Name]; ok {
				folders[i].Entries[j].SizeBytes = s
			}
		}
	}
	workers := enrichWorkers
	if workers > limit {
		workers = limit
	}
	jobs := make(chan int, limit)
	for i := 0; i < limit; i++ {
		jobs <- i
	}
	close(jobs)
	var wg sync.WaitGroup
	wg.Add(workers)
	for w := 0; w < workers; w++ {
		go func() {
			defer wg.Done()
			for i := range jobs {
				if ctx.Err() != nil {
					return
				}
				enrichOne(i)
			}
		}()
	}
	wg.Wait()
	return folders
}

// applyPostSeasonNames fills SeasonName on folders produced by
// SourceFoldersFromPost, which groups episode links by parent folder
// and content[].seasonName but leaves the folder's SeasonName empty.
// Matching on the folder's own entry links keeps distinct seasons
// that share a parent folder correctly separated.
func applyPostSeasonNames(payload map[string]any, folders []SourceFolder) []SourceFolder {
	if payload == nil || len(folders) == 0 {
		return folders
	}
	content, ok := payload["content"].([]any)
	if !ok {
		return folders
	}
	byLink := map[string]string{}
	byParent := map[string]string{}
	conflictParent := map[string]bool{}
	for _, item := range content {
		v, ok := item.(map[string]any)
		if !ok {
			continue
		}
		seasonName, _ := v["seasonName"].(string)
		eps, ok := v["episodes"].([]any)
		if !ok {
			continue
		}
		for _, epAny := range eps {
			ep, ok := epAny.(map[string]any)
			if !ok {
				continue
			}
			link, _ := ep["link"].(string)
			link = strings.TrimSpace(link)
			if !strings.HasPrefix(link, "http") {
				continue
			}
			parent := parentFolderURL(link)
			byLink[link] = seasonName
			if prev, exists := byParent[parent]; exists && prev != seasonName {
				conflictParent[parent] = true
			} else {
				byParent[parent] = seasonName
			}
		}
	}
	for i := range folders {
		if folders[i].SeasonName != "" {
			continue
		}
		season := ""
		matched := false
		consistent := true
		for _, entry := range folders[i].Entries {
			if s, ok := byLink[strings.TrimSpace(entry.URL)]; ok {
				matched = true
				if season != "" && s != season {
					consistent = false
					break
				}
				season = s
			}
		}
		if matched && consistent && season != "" {
			folders[i].SeasonName = season
			continue
		}
		if !conflictParent[folders[i].BaseURL] {
			if s, ok := byParent[folders[i].BaseURL]; ok && s != "" {
				folders[i].SeasonName = s
			}
		}
	}
	return folders
}

func (c *Client) resolveContent(ctx context.Context, contentID string) ([]SourceFolder, error) {
	payload, err := c.FetchPostDetail(ctx, contentID)
	if err != nil {
		return nil, &UnresolvableSourceError{msg: fmt.Sprintf("Could not resolve this content link (%v). %s", err, folderGuidance)}
	}
	folders := applyPostSeasonNames(payload, SourceFoldersFromPost(payload))
	if len(folders) == 0 {
		return nil, &UnresolvableSourceError{msg: "This content link contains no downloadable folder links. " + folderGuidance}
	}
	return c.enrichPostFolderSizes(ctx, folders), nil
}

// ResolveSourceURL mirrors resolver.resolve_source_url.
func (c *Client) ResolveSourceURL(ctx context.Context, rawurl string) ([]SourceFolder, error) {
	cleaned := strings.TrimSpace(rawurl)
	if cleaned == "" {
		return nil, &UnresolvableSourceError{msg: "Empty URL. " + folderGuidance}
	}
	u, err := url.Parse(cleaned)
	if err != nil {
		return nil, &UnresolvableSourceError{msg: "Empty URL. " + folderGuidance}
	}
	host := strings.ToLower(u.Hostname())
	if m := contentPathRe.FindStringSubmatch(u.Path); m != nil && host == "new.circleftp.net" {
		return c.resolveContent(ctx, m[1])
	}
	isCircleFTP := host == "circleftp.net" || strings.HasSuffix(host, ".circleftp.net")
	if !isCircleFTP || host == "new.circleftp.net" {
		shown := host
		if shown == "" {
			shown = cleaned
		}
		return nil, &UnresolvableSourceError{msg: fmt.Sprintf("Unsupported URL host '%s'. %s", shown, folderGuidance)}
	}

	if IsVideoFile(u.Path) && !strings.HasSuffix(u.Path, "/") {
		entryURL := (&url.URL{Scheme: u.Scheme, Host: u.Host, Path: u.Path, RawQuery: u.RawQuery}).String()
		entry := DirEntry{Name: entryName(cleaned), URL: entryURL, IsDir: false}
		return []SourceFolder{{
			BaseURL:   parentFolderURL(cleaned),
			Host:      host,
			KindGuess: guessKind(cleaned, []DirEntry{entry}, ""),
			Entries:   []DirEntry{entry},
		}}, nil
	}

	folderURL := ensureTrailingSlash(cleaned)
	entries, err := c.fetchListing(ctx, folderURL)
	if err != nil {
		return nil, err
	}
	if len(entries) == 0 {
		return nil, &UnresolvableSourceError{msg: fmt.Sprintf("No entries found in folder %s. %s", folderURL, folderGuidance)}
	}

	seasons := ParseSeasonFolders(entries)
	if len(seasons) > 0 {
		folders := []SourceFolder{}
		for _, s := range seasons {
			seasonURL := ensureTrailingSlash(s.Entry.URL)
			seasonEntries, err := c.fetchListing(ctx, seasonURL)
			if err != nil || len(seasonEntries) == 0 {
				continue
			}
			shost := host
			if su, err := url.Parse(seasonURL); err == nil && su.Hostname() != "" {
				shost = strings.ToLower(su.Hostname())
			}
			folders = append(folders, SourceFolder{
				BaseURL:   seasonURL,
				Host:      shost,
				KindGuess: "tv",
				Entries:   seasonEntries,
			})
		}
		if len(folders) > 0 {
			return folders, nil
		}
		return nil, &UnresolvableSourceError{msg: fmt.Sprintf("Could not fetch any season folder under %s. %s", folderURL, folderGuidance)}
	}

	return []SourceFolder{{
		BaseURL:   folderURL,
		Host:      host,
		KindGuess: guessKind(folderURL, entries, ""),
		Entries:   entries,
	}}, nil
}
