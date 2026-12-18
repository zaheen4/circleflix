package metadata

import (
	"context"
	"fmt"
	"html"
	"regexp"
	"strconv"
	"strings"
	"sync"
)

// Candidate mirrors matcher.py MetadataCandidate.
type Candidate struct {
	ExternalSource string   `json:"external_source"`
	ExternalID     int64    `json:"external_id"`
	Name           string   `json:"name"`
	Year           *int64   `json:"year"`
	PosterURL      *string  `json:"poster_url"`
	Overview       *string  `json:"overview"`
	BackdropURL    *string  `json:"backdrop_url"`
	Genres         []string `json:"genres"`
	Rating         *float64 `json:"rating"`
	// IMDbID is TVmaze externals.imdb; not part of the API candidate shape.
	IMDbID *string `json:"-"`
}

// EpisodeMeta mirrors matcher.py EpisodeMeta.
type EpisodeMeta struct {
	Season         *int64
	Number         *int64
	Name           *string
	Airdate        *string
	RuntimeSeconds *int64
	ImageURL       *string
	ExternalID     *int64
}

// MetadataUnavailable mirrors matcher.py MetadataUnavailable.
type MetadataUnavailable struct{ msg string }

func (e *MetadataUnavailable) Error() string { return e.msg }

func unavailable(format string, args ...any) error {
	return &MetadataUnavailable{msg: fmt.Sprintf(format, args...)}
}

var (
	htmlTagRe    = regexp.MustCompile(`(?i)</?(p|br)[^>]*>`)
	anyTagRe     = regexp.MustCompile(`<[^>]+>`)
	spaceRe      = regexp.MustCompile(`\s+`)
	yearRe       = regexp.MustCompile(`^(\d{4})`)
	nonAlnumRe   = regexp.MustCompile(`[^a-z0-9]+`)
	multiSpaceRe = regexp.MustCompile(`\s+`)
)

// StripHTML mirrors matcher.strip_html.
func StripHTML(text *string) *string {
	if text == nil || *text == "" {
		return nil
	}
	cleaned := htmlTagRe.ReplaceAllString(*text, " ")
	cleaned = anyTagRe.ReplaceAllString(cleaned, "")
	cleaned = html.UnescapeString(cleaned)
	cleaned = strings.TrimSpace(spaceRe.ReplaceAllString(cleaned, " "))
	if cleaned == "" {
		return nil
	}
	return &cleaned
}

// ParseYear mirrors matcher.parse_year.
func ParseYear(value any) *int64 {
	switch v := value.(type) {
	case nil:
		return nil
	case int:
		n := int64(v)
		return &n
	case int64:
		return &v
	case float64:
		n := int64(v)
		return &n
	case string:
		m := yearRe.FindStringSubmatch(strings.TrimSpace(v))
		if m == nil {
			return nil
		}
		n, err := strconv.ParseInt(m[1], 10, 64)
		if err != nil {
			return nil
		}
		return &n
	default:
		m := yearRe.FindStringSubmatch(strings.TrimSpace(fmt.Sprint(v)))
		if m == nil {
			return nil
		}
		n, err := strconv.ParseInt(m[1], 10, 64)
		if err != nil {
			return nil
		}
		return &n
	}
}

// NormalizeKind mirrors matcher.normalize_kind; unknown kinds error.
func NormalizeKind(kind string) (string, error) {
	text := strings.ToLower(strings.TrimSpace(kind))
	if strings.HasSuffix(text, ".tv") {
		text = "tv"
	} else if strings.HasSuffix(text, ".movie") {
		text = "movie"
	}
	switch text {
	case "tv", "series", "show", "television":
		return "tv", nil
	case "movie", "film":
		return "movie", nil
	default:
		return "", fmt.Errorf("unknown metadata kind %q; expected 'tv' or 'movie'", kind)
	}
}

// NormalizeName mirrors matcher._normalize_name.
func NormalizeName(name string) string {
	text := nonAlnumRe.ReplaceAllString(strings.ToLower(name), " ")
	text = strings.TrimSpace(multiSpaceRe.ReplaceAllString(text, " "))
	text = strings.TrimPrefix(text, "the ")
	return text
}

func isDuplicate(left, right Candidate) bool {
	if left.ExternalSource == right.ExternalSource && left.ExternalID == right.ExternalID {
		return true
	}
	leftName := NormalizeName(left.Name)
	if leftName == "" || leftName != NormalizeName(right.Name) {
		return false
	}
	if left.Year == nil || right.Year == nil {
		return true
	}
	return *left.Year == *right.Year
}

func dedupe(candidates []Candidate) []Candidate {
	var kept []Candidate
	for _, c := range candidates {
		dup := false
		for _, k := range kept {
			if isDuplicate(c, k) {
				dup = true
				break
			}
		}
		if !dup {
			kept = append(kept, c)
		}
	}
	return kept
}

// FindCandidates mirrors matcher.find_candidates: TVmaze searched for TV
// concurrently with TMDB (independent providers), TMDB appended, deduped
// by normalized name/year, exact-year matches ranked first (stable). A
// TVmaze failure re-raises MetadataUnavailable only when nothing was
// found at all.
func FindCandidates(ctx context.Context, name string, year *int64, kind string, tv *TVmazeClient, tm *TMDBClient) ([]Candidate, error) {
	normalized, err := NormalizeKind(kind)
	if err != nil {
		return nil, err
	}
	// Each goroutine writes only its own result slot; wg.Wait establishes
	// the happens-before edge before the slots are read. Both clients honor
	// ctx, so a cancelled context still terminates both goroutines.
	var (
		wg             sync.WaitGroup
		primary        []Candidate
		tvErr          error
		tmdbCandidates []Candidate
	)
	if normalized == "tv" && tv != nil {
		wg.Add(1)
		go func() {
			defer wg.Done()
			primary, tvErr = tv.Search(ctx, name)
			if tvErr != nil {
				primary = nil
			}
		}()
	}
	if tm != nil {
		wg.Add(1)
		go func() {
			defer wg.Done()
			tmdbCandidates = tm.Search(ctx, name, normalized)
		}()
	}
	wg.Wait()
	merged := dedupe(append(primary, tmdbCandidates...))
	if year != nil {
		// Stable partition: exact-year matches first.
		var first, rest []Candidate
		for _, c := range merged {
			if c.Year != nil && *c.Year == *year {
				first = append(first, c)
			} else {
				rest = append(rest, c)
			}
		}
		merged = append(first, rest...)
	}
	if tvErr != nil && len(merged) == 0 {
		return nil, tvErr
	}
	return merged, nil
}

// PickConfidentMatch returns the single candidate whose normalized
// name equals the derived name and whose year agrees: when the
// derived year is known the candidate year must equal it; when it is
// nil any candidate year agrees. Exactly one agreement picks it;
// zero or multiple agreements — including cross-provider pairs,
// which cannot be proven to be the same work here — yield nil and
// the caller leaves the title for manual matching.
func PickConfidentMatch(candidates []Candidate, name string, year *int64) *Candidate {
	normalized := NormalizeName(name)
	if normalized == "" {
		return nil
	}
	var pick *Candidate
	count := 0
	for i := range candidates {
		c := &candidates[i]
		if NormalizeName(c.Name) != normalized {
			continue
		}
		if year != nil && (c.Year == nil || *c.Year != *year) {
			continue
		}
		count++
		pick = c
	}
	if count != 1 {
		return nil
	}
	return pick
}

func strPtr(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}
