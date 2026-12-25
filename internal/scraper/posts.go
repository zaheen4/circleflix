package scraper

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// UploadsBaseURL is the CircleFTP uploads root for post posters.
const UploadsBaseURL = "http://new.circleftp.net:5000/uploads"

const (
	searchCacheTTL = 300 * time.Second
	searchCacheMax = 256
	maxPosterBytes = 5_000_000
)

// PostsAPIError mirrors posts.PostsApiError.
type PostsAPIError struct{ msg string }

func (e *PostsAPIError) Error() string { return e.msg }

// PostSummary mirrors posts.PostSummary.
type PostSummary struct {
	PostID        int64
	Name          string
	Year          *string
	Quality       *string
	Type          string
	ImageURL      *string
	ImageFilename *string
	Categories    []string
	// Synopsis is the post's metaData description text (may contain
	// HTML; callers strip it). WatchTime is the post's runtime label
	// for movies (e.g. "2h 49m"), empty for series.
	Synopsis  *string
	WatchTime *string
	// Tags are the post's comma-string aliases (title variants),
	// split and trimmed; empty for posts without a tags field.
	Tags []string
}

// ValidImageFilename mirrors posts.valid_image_filename.
func ValidImageFilename(image string) *string {
	name := strings.TrimSpace(image)
	if name == "" || strings.Contains(name, "/") || strings.Contains(name, "\\") || strings.Contains(name, "..") {
		return nil
	}
	return &name
}

func cleanOptional(v any) *string {
	if v == nil {
		return nil
	}
	text := strings.TrimSpace(fmt.Sprint(v))
	if text == "" {
		return nil
	}
	return &text
}

func summaryFromPost(post map[string]any) *PostSummary {
	idFloat, ok := post["id"].(float64)
	var postID int64
	if ok {
		postID = int64(idFloat)
	} else if s, ok := post["id"].(string); ok {
		var n int64
		if _, err := fmt.Sscanf(s, "%d", &n); err != nil {
			return nil
		}
		postID = n
	} else {
		return nil
	}
	name := strings.TrimSpace(fmt.Sprint(post["name"]))
	if post["name"] == nil {
		name = strings.TrimSpace(fmt.Sprint(post["title"]))
	}
	if name == "<nil>" {
		name = ""
	}
	image := ValidImageFilename(fmt.Sprint(post["image"]))
	if post["image"] == nil {
		image = nil
	}
	categories := []string{}
	if list, ok := post["categories"].([]any); ok {
		for _, item := range list {
			switch v := item.(type) {
			case map[string]any:
				if n := strings.TrimSpace(fmt.Sprint(v["name"])); n != "" && n != "<nil>" {
					categories = append(categories, n)
				}
			case string:
				if strings.TrimSpace(v) != "" {
					categories = append(categories, strings.TrimSpace(v))
				}
			}
		}
	}
	typ := ""
	if post["type"] != nil {
		typ = strings.TrimSpace(fmt.Sprint(post["type"]))
	}
	var imageURL *string
	if image != nil {
		u := UploadsBaseURL + "/" + *image
		imageURL = &u
	}
	return &PostSummary{
		PostID:        postID,
		Name:          name,
		Year:          cleanOptional(post["year"]),
		Quality:       cleanOptional(post["quality"]),
		Type:          typ,
		ImageURL:      imageURL,
		ImageFilename: image,
		Categories:    categories,
		Synopsis:      cleanOptional(post["metaData"]),
		WatchTime:     cleanOptional(post["watchTime"]),
		Tags:          parsePostTags(post["tags"]),
	}
}

func (c *Client) cachedSearch(key string) []PostSummary {
	c.searchMu.Lock()
	defer c.searchMu.Unlock()
	if c.searchCache == nil {
		return nil
	}
	e, ok := c.searchCache[key]
	if !ok {
		return nil
	}
	if c.clock().Sub(e.at) < searchCacheTTL {
		out := make([]PostSummary, len(e.results))
		copy(out, e.results)
		return out
	}
	delete(c.searchCache, key)
	return nil
}

func (c *Client) storeSearch(key string, results []PostSummary) {
	c.searchMu.Lock()
	defer c.searchMu.Unlock()
	if c.searchCache == nil {
		c.searchCache = map[string]searchCacheEntry{}
	}
	c.searchCache[key] = searchCacheEntry{at: c.clock(), results: results}
	for len(c.searchCache) > searchCacheMax {
		oldestKey := ""
		var oldest time.Time
		for k, e := range c.searchCache {
			if oldestKey == "" || e.at.Before(oldest) {
				oldestKey, oldest = k, e.at
			}
		}
		delete(c.searchCache, oldestKey)
	}
}

// SearchPosts mirrors posts.search_posts: cached 300s (successes only,
// including empty lists), guarded fetch, PostsAPIError on failure.
// An empty multi-token result retries once with the first token
// only: users type word order and extra words unreliably, and the
// index is substring-oriented.
func (c *Client) SearchPosts(ctx context.Context, query string) ([]PostSummary, error) {
	cleaned := strings.TrimSpace(query)
	key := strings.ToLower(cleaned)
	if cached := c.cachedSearch(key); cached != nil {
		return cached, nil
	}
	results, err := c.fetchPosts(ctx, cleaned)
	if err == nil && len(results) == 0 {
		if toks := strings.Fields(cleaned); len(toks) > 1 {
			if relaxed, rerr := c.fetchPosts(ctx, toks[0]); rerr == nil && len(relaxed) > 0 {
				results = relaxed
			}
		}
	}
	if err == nil {
		c.storeSearch(key, results)
	}
	return results, err
}

// parsePostTags splits a post's tags field (comma string, or list
// of strings/maps) into trimmed alias strings.
func parsePostTags(v any) []string {
	out := []string{}
	add := func(s string) {
		if s = strings.TrimSpace(s); s != "" {
			out = append(out, s)
		}
	}
	switch t := v.(type) {
	case string:
		for _, part := range strings.Split(t, ",") {
			add(part)
		}
	case []any:
		for _, item := range t {
			switch e := item.(type) {
			case string:
				add(e)
			case map[string]any:
				if n, ok := e["name"].(string); ok {
					add(n)
				}
			}
		}
	}
	return out
}

func (c *Client) fetchPosts(ctx context.Context, cleaned string) ([]PostSummary, error) {
	q := url.Values{"searchTerm": {cleaned}, "order": {"desc"}}
	return c.fetchPostList(ctx, q)
}

// fetchPostList GETs a posts-API list endpoint with the given query
// values and parses the {posts:[...]} envelope (or a bare array).
func (c *Client) fetchPostList(ctx context.Context, q url.Values) ([]PostSummary, error) {
	reqURL := c.postsAPI() + "/posts?" + q.Encode()
	resp, err := c.GuardedGet(ctx, reqURL)
	if err != nil {
		return nil, &PostsAPIError{msg: fmt.Sprintf("search failed: %v", err)}
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, &PostsAPIError{msg: fmt.Sprintf("search failed (HTTP %d from %s)", resp.StatusCode, reqURL)}
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return nil, &PostsAPIError{msg: "search failed (unexpected response)"}
	}
	var rawPosts []any
	var payloadAny any
	if err := json.Unmarshal(body, &payloadAny); err != nil {
		return nil, &PostsAPIError{msg: "search failed (unexpected response)"}
	}
	switch p := payloadAny.(type) {
	case map[string]any:
		rawPosts, _ = p["posts"].([]any)
	case []any:
		rawPosts = p
	default:
		rawPosts = []any{}
	}
	results := []PostSummary{}
	for _, item := range rawPosts {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		if s := summaryFromPost(m); s != nil {
			results = append(results, *s)
		}
	}
	return results, nil
}

// FetchPostDetail mirrors posts.fetch_post_detail.
func (c *Client) FetchPostDetail(ctx context.Context, postID string) (map[string]any, error) {
	reqURL := fmt.Sprintf("%s/posts/%s", c.postsAPI(), postID)
	resp, err := c.GuardedGet(ctx, reqURL)
	if err != nil {
		return nil, &PostsAPIError{msg: fmt.Sprintf("post %s fetch failed: %v", postID, err)}
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, &PostsAPIError{msg: fmt.Sprintf("post %s fetch failed (HTTP %d from %s)", postID, resp.StatusCode, reqURL)}
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return nil, &PostsAPIError{msg: fmt.Sprintf("post %s fetch failed (unexpected response)", postID)}
	}
	var payload map[string]any
	if err := json.Unmarshal(body, &payload); err != nil || payload == nil {
		return nil, &PostsAPIError{msg: fmt.Sprintf("post %s fetch failed (unexpected response)", postID)}
	}
	return payload, nil
}

// FetchPosterBytes mirrors posts.fetch_poster_bytes: guarded GET, 200 +
// image content-type gate, at most 5,000,000 bytes streamed.
func (c *Client) FetchPosterBytes(ctx context.Context, imageFilename string) ([]byte, bool) {
	image := ValidImageFilename(imageFilename)
	if image == nil {
		return nil, false
	}
	resp, err := c.GuardedGet(ctx, UploadsBaseURL+"/"+*image)
	if err != nil {
		return nil, false
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, false
	}
	contentType := strings.ToLower(strings.TrimSpace(resp.Header.Get("Content-Type")))
	if contentType != "" && !strings.HasPrefix(contentType, "image/") {
		return nil, false
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxPosterBytes+1))
	if err != nil || len(body) > maxPosterBytes {
		return nil, false
	}
	return body, true
}

// SourceFoldersFromPost mirrors resolver.source_folders_from_post.
func SourceFoldersFromPost(payload map[string]any) []SourceFolder {
	if payload == nil {
		return nil
	}
	payloadType := ""
	if s, ok := payload["type"].(string); ok {
		payloadType = s
	}
	type group struct {
		parent     string
		seasonName string
		entries    []DirEntry
	}
	groups := []group{}
	groupIndex := map[string]int{}
	seen := map[string]bool{}
	addLink := func(link string, seasonName string) {
		link = strings.TrimSpace(link)
		if !strings.HasPrefix(link, "http") || seen[link] {
			return
		}
		seen[link] = true
		parent := parentFolderURL(link)
		key := parent + "\x00" + seasonName
		idx, ok := groupIndex[key]
		if !ok {
			idx = len(groups)
			groupIndex[key] = idx
			groups = append(groups, group{parent: parent, seasonName: seasonName})
		}
		isDir := false
		if u, err := url.Parse(link); err == nil {
			isDir = strings.HasSuffix(u.Path, "/")
		}
		groups[idx].entries = append(groups[idx].entries, DirEntry{
			Name:  entryName(link),
			URL:   link,
			IsDir: isDir,
		})
	}
	switch content := payload["content"].(type) {
	case string:
		addLink(strings.TrimSpace(content), "")
	case []any:
		for _, item := range content {
			switch v := item.(type) {
			case string:
				addLink(strings.TrimSpace(v), "")
			case map[string]any:
				seasonName, _ := v["seasonName"].(string)
				if eps, ok := v["episodes"].([]any); ok {
					for _, epAny := range eps {
						if ep, ok := epAny.(map[string]any); ok {
							link, _ := ep["link"].(string)
							addLink(link, seasonName)
						}
					}
				}
			}
		}
	}
	if len(groups) == 0 {
		var walk func(node any)
		walk = func(node any) {
			switch t := node.(type) {
			case map[string]any:
				for key, value := range t {
					if key == "link" {
						if s, ok := value.(string); ok {
							addLink(s, "")
						} else {
							walk(value)
						}
					} else {
						walk(value)
					}
				}
			case []any:
				for _, v := range t {
					walk(v)
				}
			}
		}
		walk(payload)
	}
	folders := []SourceFolder{}
	for _, g := range groups {
		host := ""
		if u, err := url.Parse(g.parent); err == nil {
			host = strings.ToLower(u.Hostname())
		}
		folders = append(folders, SourceFolder{
			BaseURL:   g.parent,
			Host:      host,
			KindGuess: guessKind(g.parent, g.entries, payloadType),
			Entries:   g.entries,
		})
	}
	return folders
}

// HomeFeed is the site's homepage discovery payload (latest uploads
// and most-viewed posts) as summaries.
type HomeFeed struct {
	Latest      []PostSummary
	MostVisited []PostSummary
}

// Category is one node of the editorial categories tree.
type Category struct {
	ID       int64
	Name     string
	Type     string
	ParentID *int64
	Children []Category
}

// getPostsJSON GETs a posts-API URL and decodes the JSON body.
func (c *Client) getPostsJSON(ctx context.Context, reqURL string) (any, error) {
	resp, err := c.GuardedGet(ctx, reqURL)
	if err != nil {
		return nil, &PostsAPIError{msg: fmt.Sprintf("posts api fetch failed: %v", err)}
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, &PostsAPIError{msg: fmt.Sprintf("posts api fetch failed (HTTP %d from %s)", resp.StatusCode, reqURL)}
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return nil, &PostsAPIError{msg: "posts api fetch failed (unexpected response)"}
	}
	var payload any
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil, &PostsAPIError{msg: "posts api fetch failed (unexpected response)"}
	}
	return payload, nil
}

func summariesFromList(v any) []PostSummary {
	out := []PostSummary{}
	list, _ := v.([]any)
	for _, item := range list {
		if m, ok := item.(map[string]any); ok {
			if s := summaryFromPost(m); s != nil {
				out = append(out, *s)
			}
		}
	}
	return out
}

// discoverableType reports whether a post type unambiguously means
// a movie or a series. singleFile is a generic file post (software,
// game repacks, APKs share it with occasional single-file videos)
// and multiFile mixes multi-part movies with series packs, so the
// discovery rails skip both; search and direct post picks are
// unaffected and still resolve their real content.
func discoverableType(t string) bool {
	switch strings.ToLower(strings.TrimSpace(t)) {
	case "series", "tv", "show", "movie", "singlevideo", "multivideo":
		return true
	}
	return false
}

func filterDiscoverable(in []PostSummary) []PostSummary {
	out := make([]PostSummary, 0, len(in))
	for _, s := range in {
		if discoverableType(s.Type) {
			out = append(out, s)
		}
	}
	return out
}

// FetchHomeFeed returns the homepage discovery payload.
func (c *Client) FetchHomeFeed(ctx context.Context) (*HomeFeed, error) {
	payload, err := c.getPostsJSON(ctx, c.postsAPI()+"/home-page/getHomePagePosts")
	if err != nil {
		return nil, err
	}
	m, ok := payload.(map[string]any)
	if !ok {
		return nil, &PostsAPIError{msg: "home feed fetch failed (unexpected response)"}
	}
	return &HomeFeed{
		Latest:      filterDiscoverable(summariesFromList(m["latestPost"])),
		MostVisited: filterDiscoverable(summariesFromList(m["mostVisitedPosts"])),
	}, nil
}

// CategoryPosts returns one category's posts via the search
// endpoint's categoryId filter.
func (c *Client) CategoryPosts(ctx context.Context, categoryID int64) ([]PostSummary, error) {
	q := url.Values{"categoryId": {fmt.Sprintf("%d", categoryID)}, "order": {"desc"}}
	return c.fetchPostList(ctx, q)
}

func parseCategory(m map[string]any) Category {
	cat := Category{Type: strings.TrimSpace(fmt.Sprint(m["type"]))}
	if f, ok := m["id"].(float64); ok {
		cat.ID = int64(f)
	} else if s, ok := m["id"].(string); ok {
		if id, err := strconv.ParseInt(strings.TrimSpace(s), 10, 64); err == nil {
			cat.ID = id
		}
	}
	cat.Name = strings.TrimSpace(fmt.Sprint(m["name"]))
	if f, ok := m["parentId"].(float64); ok {
		id := int64(f)
		cat.ParentID = &id
	} else if s, ok := m["parentId"].(string); ok && s != "" && s != "<nil>" {
		var id int64
		if _, err := fmt.Sscanf(s, "%d", &id); err == nil {
			cat.ParentID = &id
		}
	}
	if subs, ok := m["subCategory"].([]any); ok {
		for _, sub := range subs {
			if sm, ok := sub.(map[string]any); ok {
				cat.Children = append(cat.Children, parseCategory(sm))
			}
		}
	}
	if cat.Children == nil {
		cat.Children = []Category{}
	}
	return cat
}

// FetchCategories returns the editorial categories tree.
func (c *Client) FetchCategories(ctx context.Context) ([]Category, error) {
	payload, err := c.getPostsJSON(ctx, c.postsAPI()+"/categories")
	if err != nil {
		return nil, err
	}
	out := []Category{}
	if list, ok := payload.([]any); ok {
		for _, item := range list {
			if m, ok := item.(map[string]any); ok {
				out = append(out, parseCategory(m))
			}
		}
	}
	return out, nil
}
