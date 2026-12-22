package metadata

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

// DefaultTVmazeBaseURL is the TVmaze API root (no key required).
const DefaultTVmazeBaseURL = "https://api.tvmaze.com"

// UserAgentHeader identifies CircleFlix on upstream metadata fetches.
const UserAgentHeader = "CircleFlix/0.2 (personal local media organizer)"

// TVmazeClient is the TVmaze metadata client. HTTP is injectable
// (httptest servers or custom transports in tests); nil means a default
// client with a 10s timeout. RetryDelay is the 429 backoff (default 1s).
type TVmazeClient struct {
	BaseURL    string
	HTTP       *http.Client
	RetryDelay time.Duration
}

func (c *TVmazeClient) baseURL() string {
	if c != nil && c.BaseURL != "" {
		return strings.TrimSuffix(c.BaseURL, "/")
	}
	return DefaultTVmazeBaseURL
}

func (c *TVmazeClient) httpClient() *http.Client {
	if c != nil && c.HTTP != nil {
		return c.HTTP
	}
	return &http.Client{Timeout: 10 * time.Second}
}

func (c *TVmazeClient) retryDelay() time.Duration {
	if c != nil && c.RetryDelay != 0 {
		return c.RetryDelay
	}
	return time.Second
}

// getWithRetry mirrors tvmaze._get_with_retry: one retry on 429
// (honouring Retry-After, capped 30s), MetadataUnavailable otherwise on
// transport failure. Non-429 responses are returned to the caller.
func (c *TVmazeClient) getWithRetry(ctx context.Context, url string) (int, []byte, error) {
	for attempt := 0; attempt < 2; attempt++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		if err != nil {
			return 0, nil, unavailable("TVmaze request to %s failed: %v", url, err)
		}
		req.Header.Set("User-Agent", UserAgentHeader)
		resp, err := c.httpClient().Do(req)
		if err != nil {
			return 0, nil, unavailable("TVmaze request to %s failed: %v", url, err)
		}
		body, readErr := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
		retryAfter := resp.Header.Get("Retry-After")
		status := resp.StatusCode
		_ = resp.Body.Close()
		if readErr != nil {
			return 0, nil, unavailable("TVmaze request to %s failed: %v", url, readErr)
		}
		if status == http.StatusTooManyRequests {
			if attempt == 0 {
				delay := retryDelayFromHeader(retryAfter, c.retryDelay())
				if err := sleepContext(ctx, delay); err != nil {
					return 0, nil, err
				}
				continue
			}
			return 0, nil, unavailable("TVmaze rate limited (429) for %s after one retry", url)
		}
		return status, body, nil
	}
	return 0, nil, unavailable("TVmaze request to %s failed", url)
}

func retryDelayFromHeader(header string, fallback time.Duration) time.Duration {
	if header != "" {
		if secs, err := strconv.ParseFloat(strings.TrimSpace(header), 64); err == nil {
			d := time.Duration(secs * float64(time.Second))
			if d < 0 {
				d = 0
			}
			if d > 30*time.Second {
				d = 30 * time.Second
			}
			return d
		}
	}
	if fallback < 0 {
		return 0
	}
	return fallback
}

func sleepContext(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		select {
		case <-ctx.Done():
			return fmt.Errorf("wait retry backoff: %w", ctx.Err())
		default:
			return nil
		}
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return fmt.Errorf("wait retry backoff: %w", ctx.Err())
	case <-timer.C:
		return nil
	}
}

func intOrNil(v any) *int64 {
	switch t := v.(type) {
	case float64:
		n := int64(t)
		return &n
	case json.Number:
		n, err := t.Int64()
		if err != nil {
			return nil
		}
		return &n
	case string:
		n, err := strconv.ParseInt(strings.TrimSpace(t), 10, 64)
		if err != nil {
			return nil
		}
		return &n
	default:
		return nil
	}
}

func floatOrNil(v any) *float64 {
	switch t := v.(type) {
	case float64:
		return &t
	case string:
		f, err := strconv.ParseFloat(strings.TrimSpace(t), 64)
		if err != nil {
			return nil
		}
		return &f
	default:
		return nil
	}
}

func strOrNil(v any) *string {
	if s, ok := v.(string); ok && s != "" {
		return &s
	}
	return nil
}

type tvmazeShow struct {
	ID        any            `json:"id"`
	Name      any            `json:"name"`
	Premiered any            `json:"premiered"`
	Summary   any            `json:"summary"`
	Genres    any            `json:"genres"`
	Rating    any            `json:"rating"`
	Image     map[string]any `json:"image"`
	Externals any            `json:"externals"`
}

func genresFromShow(show tvmazeShow) []string {
	genres := []string{}
	list, ok := show.Genres.([]any)
	if !ok {
		return genres
	}
	for _, item := range list {
		if item == nil {
			continue
		}
		text := strings.TrimSpace(fmt.Sprint(item))
		if text != "" && !containsString(genres, text) {
			genres = append(genres, text)
		}
	}
	return genres
}

func containsString(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

func ratingFromShow(show tvmazeShow) *float64 {
	if m, ok := show.Rating.(map[string]any); ok {
		return floatOrNil(m["average"])
	}
	return floatOrNil(show.Rating)
}

func imageURLFrom(image map[string]any) *string {
	if s := strOrNil(image["medium"]); s != nil {
		return s
	}
	return strOrNil(image["original"])
}

func candidateFromShow(show tvmazeShow) *Candidate {
	id := intOrNil(show.ID)
	if id == nil {
		return nil
	}
	name := strOrNil(fmt.Sprint(show.Name))
	if name == nil || fmt.Sprint(show.Name) == "<nil>" {
		return nil
	}
	var imdb *string
	if ext, ok := show.Externals.(map[string]any); ok {
		if raw, ok := ext["imdb"].(string); ok {
			imdb = strPtr(strings.TrimSpace(raw))
		}
	}
	var overview *string
	if s, ok := show.Summary.(string); ok {
		overview = StripHTML(&s)
	}
	return &Candidate{
		ExternalSource: "tvmaze",
		ExternalID:     *id,
		Name:           *name,
		Year:           ParseYear(show.Premiered),
		PosterURL:      imageURLFrom(show.Image),
		Overview:       overview,
		Genres:         genresFromShow(show),
		Rating:         ratingFromShow(show),
		IMDbID:         imdb,
	}
}

// Search mirrors tvmaze_search.
func (c *TVmazeClient) Search(ctx context.Context, query string) ([]Candidate, error) {
	url := c.baseURL() + "/search/shows?q=" + url.QueryEscape(query)
	status, body, err := c.getWithRetry(ctx, url)
	if err != nil {
		return nil, err
	}
	if status == http.StatusNotFound {
		return []Candidate{}, nil
	}
	if status != http.StatusOK {
		return nil, unavailable("TVmaze search failed with HTTP %d for %s", status, url)
	}
	var payload []any
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil, unavailable("TVmaze search returned invalid JSON")
	}
	candidates := []Candidate{}
	for _, item := range payload {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		showRaw := m["show"]
		if showRaw == nil {
			if _, hasName := m["name"]; hasName {
				showRaw = m
			}
		}
		showMap, ok := showRaw.(map[string]any)
		if !ok {
			continue
		}
		data, _ := json.Marshal(showMap)
		var show tvmazeShow
		if err := json.Unmarshal(data, &show); err != nil {
			continue
		}
		if cand := candidateFromShow(show); cand != nil {
			candidates = append(candidates, *cand)
		}
	}
	return candidates, nil
}

// Show mirrors tvmaze_show.
func (c *TVmazeClient) Show(ctx context.Context, showID int64) (*Candidate, error) {
	url := fmt.Sprintf("%s/shows/%d", c.baseURL(), showID)
	status, body, err := c.getWithRetry(ctx, url)
	if err != nil {
		return nil, err
	}
	if status == http.StatusNotFound {
		return nil, nil
	}
	if status != http.StatusOK {
		return nil, unavailable("TVmaze show failed with HTTP %d for %s", status, url)
	}
	var show tvmazeShow
	if err := json.Unmarshal(body, &show); err != nil {
		return nil, unavailable("TVmaze show returned invalid JSON")
	}
	return candidateFromShow(show), nil
}

type tvmazeEpisode struct {
	ID             any            `json:"id"`
	Season         any            `json:"season"`
	Number         any            `json:"number"`
	Name           any            `json:"name"`
	Airdate        any            `json:"airdate"`
	Runtime        any            `json:"runtime"`
	AverageRuntime any            `json:"averageRuntime"`
	Image          map[string]any `json:"image"`
}

// Episodes mirrors tvmaze_episodes.
func (c *TVmazeClient) Episodes(ctx context.Context, showID int64) ([]EpisodeMeta, error) {
	url := fmt.Sprintf("%s/shows/%d/episodes", c.baseURL(), showID)
	status, body, err := c.getWithRetry(ctx, url)
	if err != nil {
		return nil, err
	}
	if status != http.StatusOK {
		return nil, unavailable("TVmaze episodes failed with HTTP %d for %s", status, url)
	}
	var items []tvmazeEpisode
	if err := json.Unmarshal(body, &items); err != nil {
		return nil, unavailable("TVmaze episodes returned invalid JSON")
	}
	episodes := []EpisodeMeta{}
	for _, item := range items {
		var runtime *int64
		minutes := intOrNil(item.Runtime)
		if minutes == nil {
			minutes = intOrNil(item.AverageRuntime)
		}
		if minutes != nil {
			secs := *minutes * 60
			runtime = &secs
		}
		var name *string
		if s, ok := item.Name.(string); ok && s != "" {
			name = &s
		}
		var airdate *string
		if item.Airdate != nil {
			if s := fmt.Sprint(item.Airdate); s != "" {
				airdate = &s
			}
		}
		episodes = append(episodes, EpisodeMeta{
			Season:         intOrNil(item.Season),
			Number:         intOrNil(item.Number),
			Name:           name,
			Airdate:        airdate,
			RuntimeSeconds: runtime,
			ImageURL:       imageURLFrom(item.Image),
			ExternalID:     intOrNil(item.ID),
		})
	}
	return episodes, nil
}
