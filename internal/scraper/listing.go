package scraper

import (
	"html"
	"math"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// DirEntry mirrors listing.DirEntry. Modified is parsed for parity with
// the Python dataclass but not exposed by the API shapes in scope.
type DirEntry struct {
	Name      string
	URL       string
	SizeBytes *int64
	IsDir     bool
	Modified  *time.Time
}

var (
	sizeRe       = regexp.MustCompile(`(?i)^\s*(\d+(?:\.\d+)?)\s*([KMGTPE]B?)?\s*$`)
	anchorRe     = regexp.MustCompile(`(?is)<a\b[^>]*\bhref\s*=\s*(?:"([^"]*)"|'([^']*)')[^>]*>(.*?)</a>`)
	tdRe         = regexp.MustCompile(`(?is)<t[dh]\b[^>]*>(.*?)</t[dh]>`)
	tagStripRe   = regexp.MustCompile(`(?s)<[^>]+>`)
	trSplitRe    = regexp.MustCompile(`(?i)<tr\b`)
	nbspReplacer = strings.NewReplacer("\xa0", " ")
)

var sizeMultipliers = map[string]float64{
	"K": 1024, "M": 1024 * 1024, "G": 1024 * 1024 * 1024,
	"T": 1024 * 1024 * 1024 * 1024, "P": 1024 * 1024 * 1024 * 1024 * 1024,
	"E": 1024 * 1024 * 1024 * 1024 * 1024 * 1024,
}

var dateFormats = []string{
	"2006-01-02 15:04",
	"2006-01-02 15:04:05",
	"02-Jan-2006 15:04",
	"2006-01-02",
}

// ParseSize mirrors listing.parse_size.
func ParseSize(text string) *int64 {
	cleaned := strings.TrimSpace(nbspReplacer.Replace(text))
	if cleaned == "" || cleaned == "-" {
		return nil
	}
	m := sizeRe.FindStringSubmatch(cleaned)
	if m == nil {
		return nil
	}
	value, err := strconv.ParseFloat(m[1], 64)
	if err != nil {
		return nil
	}
	unit := strings.TrimSuffix(strings.ToUpper(m[2]), "B")
	multiplier := 1.0
	if unit != "" {
		multiplier = sizeMultipliers[unit]
	}
	n := int64(math.Round(value * multiplier))
	return &n
}

func parseModified(text string) *time.Time {
	cleaned := strings.Join(strings.Fields(nbspReplacer.Replace(text)), " ")
	for _, layout := range dateFormats {
		if t, err := time.Parse(layout, cleaned); err == nil {
			return &t
		}
	}
	return nil
}

func cellText(raw string) string {
	return strings.TrimSpace(html.UnescapeString(tagStripRe.ReplaceAllString(raw, " ")))
}

func rowMetadata(rowHTML string) (*int64, *time.Time) {
	var size *int64
	var modified *time.Time
	for _, cell := range tdRe.FindAllStringSubmatch(rowHTML, -1) {
		text := cellText(cell[1])
		if text == "" || text == "-" {
			continue
		}
		if modified == nil {
			if parsed := parseModified(text); parsed != nil {
				modified = parsed
				continue
			}
		}
		if size == nil && sizeRe.MatchString(text) {
			size = ParseSize(text)
		}
	}
	return size, modified
}

// ParseListing mirrors listing.parse_listing (Apache autoindex + h5ai).
func ParseListing(pageHTML, baseURL string) []DirEntry {
	base, err := url.Parse(baseURL)
	if err != nil {
		return nil
	}
	baseHost := strings.ToLower(base.Hostname())
	entries := []DirEntry{}
	seen := map[string]bool{}

	// Split into table rows so size/date cells stay attached to anchors.
	rows := trSplitRe.Split(pageHTML, -1)
	consider := func(chunk string) {
		for _, m := range anchorRe.FindAllStringSubmatch(chunk, -1) {
			href := strings.TrimSpace(m[1])
			if href == "" {
				href = strings.TrimSpace(m[2])
			}
			if href == "" || strings.HasPrefix(href, "?") || strings.HasPrefix(href, "#") ||
				strings.HasPrefix(strings.ToLower(href), "javascript:") {
				continue
			}
			if strings.Contains(href, "_h5ai") {
				continue
			}
			text := cellText(m[3])
			if strings.EqualFold(text, "parent directory") || href == ".." || href == "../" || href == "/" {
				continue
			}
			ref, err := base.Parse(href)
			if err != nil {
				continue
			}
			if baseHost != "" && !strings.EqualFold(ref.Hostname(), baseHost) {
				continue
			}
			u := ref.String()
			if seen[u] {
				continue
			}
			name := unquote(strings.TrimRight(ref.Path, "/"))
			if idx := strings.LastIndex(name, "/"); idx >= 0 {
				name = name[idx+1:]
			}
			if name == "" || name == "." || name == ".." {
				continue
			}
			size, modified := rowMetadata(chunk)
			seen[u] = true
			entries = append(entries, DirEntry{
				Name:      name,
				URL:       u,
				SizeBytes: size,
				IsDir:     strings.HasSuffix(ref.Path, "/"),
				Modified:  modified,
			})
		}
	}
	if len(rows) > 1 {
		for _, row := range rows[1:] {
			consider(row)
		}
	} else {
		consider(pageHTML)
	}
	return entries
}

// ParseSeasonFolders mirrors naming.parse_season_folders.
func ParseSeasonFolders(entries []DirEntry) [](struct {
	Season int64
	Entry  DirEntry
}) {
	type seasonEntry = struct {
		Season int64
		Entry  DirEntry
	}
	var seasons []seasonEntry
	seen := map[string]bool{}
	for _, e := range entries {
		if !e.IsDir || seen[e.URL] {
			continue
		}
		seen[e.URL] = true
		if n := ParseSeasonNumber(e.Name); n != nil {
			seasons = append(seasons, seasonEntry{Season: *n, Entry: e})
		}
	}
	// Stable sort by season number (listing order kept within a season).
	for i := 1; i < len(seasons); i++ {
		for j := i; j > 0 && seasons[j].Season < seasons[j-1].Season; j-- {
			seasons[j], seasons[j-1] = seasons[j-1], seasons[j]
		}
	}
	return seasons
}
