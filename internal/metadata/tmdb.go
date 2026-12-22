package metadata

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// DefaultTMDBBaseURL is the TMDB API root.
const DefaultTMDBBaseURL = "https://api.themoviedb.org/3"

const genreCacheTTL = 24 * time.Hour

// TMDBClient is the TMDB metadata client. Without an API key every method
// degrades to empty results without touching the network, mirroring
// tmdb.py. All failures degrade to empty results (never error), so TMDB
// cannot break the TVmaze-primary flow. Genre maps and /find results are
// cached in-process for 24h (successful responses only).
type TMDBClient struct {
	BaseURL string
	HTTP    *http.Client
	APIKey  string
	Logger  *slog.Logger

	mu        sync.Mutex
	genreMaps map[string]genreCacheEntry
	findCache map[string]findCacheEntry
	now       func() time.Time
}

type genreCacheEntry struct {
	at    time.Time
	names map[int64]string
}

type findCacheEntry struct {
	at     time.Time
	result map[string]any
}

func (c *TMDBClient) baseURL() string {
	if c != nil && c.BaseURL != "" {
		return strings.TrimSuffix(c.BaseURL, "/")
	}
	return DefaultTMDBBaseURL
}

func (c *TMDBClient) httpClient() *http.Client {
	if c != nil && c.HTTP != nil {
		return c.HTTP
	}
	return &http.Client{Timeout: 10 * time.Second}
}

func (c *TMDBClient) logger() *slog.Logger {
	if c != nil && c.Logger != nil {
		return c.Logger
	}
	return slog.Default()
}

func (c *TMDBClient) clock() time.Time {
	if c != nil && c.now != nil {
		return c.now()
	}
	return time.Now()
}

// ImageURL mirrors tmdb.tmdb_image_url.
func ImageURL(path *string, size string) *string {
	if path == nil {
		return nil
	}
	cleaned := strings.TrimSpace(*path)
	if cleaned == "" {
		return nil
	}
	if strings.HasPrefix(cleaned, "http://") || strings.HasPrefix(cleaned, "https://") {
		return &cleaned
	}
	if !strings.HasPrefix(cleaned, "/") {
		cleaned = "/" + cleaned
	}
	if size == "" {
		size = "w500"
	}
	u := fmt.Sprintf("https://image.tmdb.org/t/p/%s%s", size, cleaned)
	return &u
}

func (c *TMDBClient) getJSON(ctx context.Context, url string, logLabel string) (any, bool) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		c.logger().Warn("TMDB request failed", "url", url, "error", err)
		return nil, false
	}
	req.Header.Set("Authorization", "Bearer "+c.APIKey)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", UserAgentHeader)
	resp, err := c.httpClient().Do(req)
	if err != nil {
		c.logger().Warn("TMDB request failed", "context", logLabel, "error", err)
		return nil, false
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		c.logger().Warn("TMDB request failed", "context", logLabel, "error", err)
		return nil, false
	}
	if resp.StatusCode != http.StatusOK {
		c.logger().Warn("TMDB request failed", "context", logLabel, "status", resp.StatusCode)
		return nil, false
	}
	var payload any
	if err := json.Unmarshal(body, &payload); err != nil {
		c.logger().Warn("TMDB request returned invalid JSON", "context", logLabel)
		return nil, false
	}
	return payload, true
}

func (c *TMDBClient) genreMap(ctx context.Context, kind string) map[int64]string {
	c.mu.Lock()
	if c.genreMaps != nil {
		if e, ok := c.genreMaps[kind]; ok && c.clock().Sub(e.at) < genreCacheTTL {
			c.mu.Unlock()
			return e.names
		}
	}
	c.mu.Unlock()

	url := fmt.Sprintf("%s/genre/%s/list", c.baseURL(), kind)
	payload, ok := c.getJSON(ctx, url, "genre list ("+kind+")")
	if !ok {
		return nil
	}
	m, ok := payload.(map[string]any)
	if !ok {
		return nil
	}
	list, ok := m["genres"].([]any)
	if !ok {
		return nil
	}
	mapping := map[int64]string{}
	for _, entryAny := range list {
		entry, ok := entryAny.(map[string]any)
		if !ok {
			continue
		}
		id := intOrNil(entry["id"])
		name := strOrNil(entry["name"])
		if id != nil && name != nil && strings.TrimSpace(*name) != "" {
			mapping[*id] = strings.TrimSpace(*name)
		}
	}
	if len(mapping) > 0 {
		c.mu.Lock()
		if c.genreMaps == nil {
			c.genreMaps = map[string]genreCacheEntry{}
		}
		c.genreMaps[kind] = genreCacheEntry{at: c.clock(), names: mapping}
		c.mu.Unlock()
	}
	return mapping
}

type tmdbResult struct {
	ID           any   `json:"id"`
	Name         any   `json:"name"`
	Title        any   `json:"title"`
	FirstAirDate any   `json:"first_air_date"`
	ReleaseDate  any   `json:"release_date"`
	Overview     any   `json:"overview"`
	VoteAverage  any   `json:"vote_average"`
	PosterPath   any   `json:"poster_path"`
	BackdropPath any   `json:"backdrop_path"`
	GenreIDs     []any `json:"genre_ids"`
}

func candidateFromResult(item tmdbResult, kind string, genreMap map[int64]string) *Candidate {
	id := intOrNil(item.ID)
	if id == nil {
		return nil
	}
	var nameRaw, dateRaw any
	if kind == "tv" {
		nameRaw, dateRaw = item.Name, item.FirstAirDate
		if strOrNil(nameRaw) == nil {
			nameRaw = item.Title
		}
		if strOrNil(dateRaw) == nil {
			dateRaw = item.ReleaseDate
		}
	} else {
		nameRaw, dateRaw = item.Title, item.ReleaseDate
		if strOrNil(nameRaw) == nil {
			nameRaw = item.Name
		}
		if strOrNil(dateRaw) == nil {
			dateRaw = item.FirstAirDate
		}
	}
	name := strOrNil(nameRaw)
	if name == nil {
		return nil
	}
	var overview *string
	if s, ok := item.Overview.(string); ok {
		overview = strPtr(strings.TrimSpace(s))
	}
	genres := []string{}
	if genreMap != nil {
		for _, raw := range item.GenreIDs {
			if gid := intOrNil(raw); gid != nil {
				if n, ok := genreMap[*gid]; ok {
					genres = append(genres, n)
				}
			}
		}
	}
	return &Candidate{
		ExternalSource: "tmdb",
		ExternalID:     *id,
		Name:           *name,
		Year:           ParseYear(dateRaw),
		PosterURL:      ImageURL(strOrNil(item.PosterPath), "w500"),
		Overview:       overview,
		BackdropURL:    ImageURL(strOrNil(item.BackdropPath), "w500"),
		Genres:         genres,
		Rating:         floatOrNil(item.VoteAverage),
	}
}

// Search mirrors tmdb_search: no key -> [], any failure -> [].
func (c *TMDBClient) Search(ctx context.Context, query, kind string) []Candidate {
	if c == nil || c.APIKey == "" {
		return []Candidate{}
	}
	normalized, err := NormalizeKind(kind)
	if err != nil {
		return []Candidate{}
	}
	u := fmt.Sprintf("%s/search/%s?query=%s", c.baseURL(), normalized, url.QueryEscape(query))
	payload, ok := c.getJSON(ctx, u, "search for "+query)
	if !ok {
		return []Candidate{}
	}
	var results []any
	switch p := payload.(type) {
	case map[string]any:
		results, _ = p["results"].([]any)
	case []any:
		results = p
	default:
		return []Candidate{}
	}
	if results == nil {
		return []Candidate{}
	}
	// Genre names are fetched once per kind when any result carries ids.
	needGenres := false
	for _, r := range results {
		if m, ok := r.(map[string]any); ok {
			if ids, ok := m["genre_ids"].([]any); ok && len(ids) > 0 {
				needGenres = true
				break
			}
		}
	}
	var gm map[int64]string
	if needGenres {
		gm = c.genreMap(ctx, normalized)
	}
	candidates := []Candidate{}
	data, _ := json.Marshal(results)
	var items []tmdbResult
	if err := json.Unmarshal(data, &items); err != nil {
		return []Candidate{}
	}
	for _, item := range items {
		if cand := candidateFromResult(item, normalized, gm); cand != nil {
			candidates = append(candidates, *cand)
		}
	}
	return candidates
}

// FindResult mirrors find_tmdb_result (cached 24h, hits only).
func (c *TMDBClient) FindResult(ctx context.Context, kind, imdbID string) map[string]any {
	if c == nil || c.APIKey == "" || strings.TrimSpace(imdbID) == "" {
		return nil
	}
	normalized, err := NormalizeKind(kind)
	if err != nil {
		return nil
	}
	cacheKey := normalized + "|" + strings.TrimSpace(imdbID)
	c.mu.Lock()
	if c.findCache != nil {
		if e, ok := c.findCache[cacheKey]; ok && c.clock().Sub(e.at) < genreCacheTTL {
			c.mu.Unlock()
			return e.result
		}
	}
	c.mu.Unlock()

	u := fmt.Sprintf("%s/find/%s?external_source=imdb_id", c.baseURL(), url.PathEscape(strings.TrimSpace(imdbID)))
	payload, ok := c.getJSON(ctx, u, "find")
	if !ok {
		return nil
	}
	m, ok := payload.(map[string]any)
	if !ok {
		return nil
	}
	keys := []string{"tv_results", "movie_results", "results"}
	if normalized == "movie" {
		keys = []string{"movie_results", "tv_results", "results"}
	}
	for _, key := range keys {
		list, ok := m[key].([]any)
		if !ok {
			continue
		}
		for _, itemAny := range list {
			item, ok := itemAny.(map[string]any)
			if !ok || item["id"] == nil {
				continue
			}
			c.mu.Lock()
			if c.findCache == nil {
				c.findCache = map[string]findCacheEntry{}
			}
			c.findCache[cacheKey] = findCacheEntry{at: c.clock(), result: item}
			c.mu.Unlock()
			return item
		}
	}
	return nil
}

// FindIDByExternal mirrors find_tmdb_id_by_external.
func (c *TMDBClient) FindIDByExternal(ctx context.Context, kind, imdbID string) *int64 {
	result := c.FindResult(ctx, kind, imdbID)
	if result == nil {
		return nil
	}
	return intOrNil(result["id"])
}

// FetchBackdropPath mirrors fetch_backdrop_path.
func (c *TMDBClient) FetchBackdropPath(ctx context.Context, kind string, tmdbID int64) *string {
	if c == nil || c.APIKey == "" {
		return nil
	}
	normalized, err := NormalizeKind(kind)
	if err != nil {
		return nil
	}
	u := fmt.Sprintf("%s/%s/%d", c.baseURL(), normalized, tmdbID)
	payload, ok := c.getJSON(ctx, u, "backdrop path")
	if !ok {
		return nil
	}
	m, ok := payload.(map[string]any)
	if !ok {
		return nil
	}
	return strOrNil(m["backdrop_path"])
}
