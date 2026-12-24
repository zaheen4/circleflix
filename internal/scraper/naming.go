package scraper

import (
	"net/url"
	"path"
	"regexp"
	"strconv"
	"strings"
)

// VideoExtensions mirrors naming.VIDEO_EXTENSIONS.
var VideoExtensions = map[string]bool{
	".mkv": true, ".mp4": true, ".avi": true, ".mov": true, ".wmv": true,
	".flv": true, ".webm": true, ".m4v": true, ".mpg": true, ".mpeg": true,
	".ts": true, ".m2ts": true, ".3gp": true,
}

// Go's RE2 has no lookahead/lookbehind, so patterns that Python spells
// with (?<![a-z0-9]) / (?!\d) guards are matched plainly here and the
// boundary checks are enforced in code at the match site.
var (
	episodeSXXEXXRe = regexp.MustCompile(`(?i)s[.\-_ ]?(\d{1,2})[.\-_ ]*e[.\-_ ]?(\d{1,3})`)
	absoluteEpRe    = regexp.MustCompile(`(?i)(?:^|[^a-z0-9])ep(?:isode)?[.\-_ ]*(\d{1,4})(?:[^0-9]|$)`)
	// Anime/fansub absolute numbering: "Show - 01 [1080p]", "[Group] Show - 157".
	animeAbsRe        = regexp.MustCompile(`(?i)(?:[\s\-_.\[]|^\[)[\[\(]?(\d{1,3})(?:v\d+)?(?:[\s\]\)\.\-_:\[]|$)`)
	bareERe           = regexp.MustCompile(`(?i)(?:^|[.\-_ ])e(\d{1,3})(?:[.\-_ ]|[^0-9a-z]|$)`)
	partRe            = regexp.MustCompile(`(?i)(?:^|[.\-_ ])part[.\-_ ]?(\d{1,3})(?:[.\-_ ]|[^0-9a-z]|$)`)
	specialsRe        = regexp.MustCompile(`(?i)(?:^|[.\-_ ])(?:sp|special|ova|ona)[.\-_ ]*(\d{1,3})(?:[^0-9]|$)`)
	seriesWordRe      = regexp.MustCompile(`(?i)\bseries\s*(\d{1,3})\b`)
	episodeNxNRe      = regexp.MustCompile(`(?i)(\d{1,2})x(\d{1,3})`)
	resolutionRe      = regexp.MustCompile(`(?i)\b(2160|1440|1080|720|576|480|540)p\b`)
	dimensionsRe      = regexp.MustCompile(`\b(\d{3,4})x(\d{3,4})\b`)
	fourKRe           = regexp.MustCompile(`(?i)\b4k\b|\buhd\b`)
	yearParenRe       = regexp.MustCompile(`\(\s*[^()]*?\b((?:19|20)\d{2})\b[^()]*\)`)
	seasonWordRe      = regexp.MustCompile(`(?i)\bseason\s*(\d{1,3})\b`)
	seasonSXXRe       = regexp.MustCompile(`(?i)s(\d{1,2})`)
	trailingBracketRe = regexp.MustCompile(`\s*\[.*\]\s*$`)
)

// IsVideoFile mirrors naming.is_video_file.
func IsVideoFile(name string) bool {
	ext := strings.ToLower(path.Ext(strings.TrimRight(name, "/")))
	return VideoExtensions[ext]
}

func unquote(s string) string {
	if u, err := url.PathUnescape(s); err == nil {
		return u
	}
	return s
}

func basenameOf(name string) string {
	b := unquote(strings.TrimRight(name, "/"))
	if idx := strings.LastIndex(b, "/"); idx >= 0 {
		return b[idx+1:]
	}
	return b
}

func isAlphaNum(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9')
}

// isResolutionToken rejects resolution labels (e.g. "1080p", "2160p")
// that otherwise look like plausible absolute episode numbers.
func isResolutionToken(n int) bool {
	switch n {
	case 480, 540, 576, 720, 1080, 1440, 2160:
		return true
	}
	return false
}

// ParseEpisodeTag mirrors naming.parse_episode_tag.
func ParseEpisodeTag(filename string) (int, int, bool) {
	return parseEpisodeTagBase(filename)
}

// ParseEpisodeTagInContext extends ParseEpisodeTag for import scans,
// where the parent folder name is available: multi-episode spans
// resolve to their first episode, specials (SP1/OVA) map to season 0,
// absolute episode numbers ("Ep 1187") map to season 1, and a bare
// "E05" inherits the season named by a parent folder ("Season 2"),
// defaulting to season 1 without one.
func ParseEpisodeTagInContext(filename, parentName string) (int, int, bool) {
	base := basenameOf(filename)
	if s, n, ok := parseEpisodeTagBase(filename); ok {
		return s, n, true
	}
	// Glued scene names ("...titles01e12-05.mkv") fail the base
	// parser's left-boundary guard; as a last resort accept a
	// plausible season range with no digit tail.
	if loc := episodeSXXEXXRe.FindStringIndex(base); loc != nil {
		if loc[1] >= len(base) || base[loc[1]] < '0' || base[loc[1]] > '9' {
			m := episodeSXXEXXRe.FindStringSubmatch(base)
			season, _ := strconv.Atoi(m[1])
			number, _ := strconv.Atoi(m[2])
			if season <= 20 && number >= 1 && number <= 999 {
				return season, number, true
			}
		}
	}
	if m := specialsRe.FindStringSubmatch(base); m != nil {
		n, _ := strconv.Atoi(m[1])
		if n >= 1 && !isResolutionToken(n) {
			return 0, n, true
		}
	}
	if m := absoluteEpRe.FindStringSubmatch(base); m != nil {
		n, _ := strconv.Atoi(m[1])
		if n >= 1 && !isResolutionToken(n) {
			return 1, n, true
		}
	}
	if m := partRe.FindStringSubmatch(base); m != nil {
		n, _ := strconv.Atoi(m[1])
		if n >= 1 && n <= 999 && !isResolutionToken(n) {
			return seasonFromParent(parentName), n, true
		}
	}
	if m := bareERe.FindStringSubmatch(base); m != nil {
		n, _ := strconv.Atoi(m[1])
		if n >= 1 && !isResolutionToken(n) {
			return seasonFromParent(parentName), n, true
		}
	}
	// Anime absolute numbering: take the LAST plausible match, so a
	// number inside the title itself ("Mob Psycho 100 - 01") does not
	// shadow the episode counter after it.
	matches := animeAbsRe.FindAllStringSubmatch(base, -1)
	for i := len(matches) - 1; i >= 0; i-- {
		n, _ := strconv.Atoi(matches[i][1])
		// Guard against resolutions masquerading as episodes.
		if n >= 1 && n <= 999 && !isResolutionToken(n) {
			return seasonFromParent(parentName), n, true
		}
	}
	return 0, 0, false
}

// seasonFromParent extracts the season implied by a "Season 2" /
// "Series 2" / standalone "S02" folder name, defaulting to 1.
func seasonFromParent(parentName string) int {
	if sm := seasonWordRe.FindStringSubmatch(parentName); sm != nil {
		n, _ := strconv.Atoi(sm[1])
		return n
	}
	if sm := seriesWordRe.FindStringSubmatch(parentName); sm != nil {
		n, _ := strconv.Atoi(sm[1])
		return n
	}
	if sm := seasonSXXRe.FindStringSubmatch(strings.TrimSpace(parentName)); sm != nil && isStandaloneSeasonFolder(parentName) {
		n, _ := strconv.Atoi(sm[1])
		return n
	}
	return 1
}

func isStandaloneSeasonFolder(parentName string) bool {
	p := strings.TrimSpace(strings.ToLower(parentName))
	if len(p) < 2 || p[0] != 's' {
		return false
	}
	for _, r := range p[1:] {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

func parseEpisodeTagBase(filename string) (int, int, bool) {
	base := basenameOf(filename)
	if loc := episodeSXXEXXRe.FindStringIndex(base); loc != nil {
		ok := true
		if loc[0] > 0 && isAlphaNum(base[loc[0]-1]) {
			ok = false
		}
		if loc[1] < len(base) && base[loc[1]] >= '0' && base[loc[1]] <= '9' {
			ok = false
		}
		if ok {
			m := episodeSXXEXXRe.FindStringSubmatch(base)
			season, _ := strconv.Atoi(m[1])
			number, _ := strconv.Atoi(m[2])
			return season, number, true
		}
	}
	if loc := episodeNxNRe.FindStringIndex(base); loc != nil {
		if loc[0] > 0 && isAlphaNum(base[loc[0]-1]) {
			return 0, 0, false
		}
		if loc[1] < len(base) && isAlphaNum(base[loc[1]]) {
			return 0, 0, false
		}
		m := episodeNxNRe.FindStringSubmatch(base)
		season, _ := strconv.Atoi(m[1])
		number, _ := strconv.Atoi(m[2])
		return season, number, true
	}
	return 0, 0, false
}

// ParseQuality mirrors naming.parse_quality.
func ParseQuality(filename string) *string {
	base := basenameOf(filename)
	if m := resolutionRe.FindStringSubmatch(base); m != nil {
		q := strings.ToLower(m[1]) + "p"
		return &q
	}
	if m := dimensionsRe.FindStringSubmatch(base); m != nil {
		a, _ := strconv.Atoi(m[1])
		b, _ := strconv.Atoi(m[2])
		min := a
		if b < a {
			min = b
		}
		q := strconv.Itoa(min) + "p"
		return &q
	}
	if fourKRe.MatchString(base) {
		q := "2160p"
		return &q
	}
	return nil
}

// ParseShowFolder mirrors naming.parse_show_folder.
func ParseShowFolder(name string) (string, *int64) {
	cleaned := strings.TrimRight(strings.TrimSpace(unquote(name)), "/")
	loc := yearParenRe.FindStringSubmatchIndex(cleaned)
	if loc == nil {
		return cleaned, nil
	}
	year, _ := strconv.ParseInt(cleaned[loc[2]:loc[3]], 10, 64)
	var title string
	if loc[0] > 0 {
		title = cleaned[:loc[0]]
	} else {
		title = cleaned[loc[1]:]
	}
	title = trailingBracketRe.ReplaceAllString(strings.TrimSpace(title), "")
	title = strings.Trim(title, " -–—")
	if title == "" {
		title = cleaned
	}
	return title, &year
}

// ParseSeasonNumber mirrors naming.parse_season_number.
func ParseSeasonNumber(name string) *int64 {
	cleaned := strings.TrimRight(unquote(name), "/")
	if m := seasonWordRe.FindStringSubmatch(cleaned); m != nil {
		n, _ := strconv.ParseInt(m[1], 10, 64)
		return &n
	}
	loc := seasonSXXRe.FindStringIndex(cleaned)
	if loc == nil {
		return nil
	}
	if loc[0] > 0 && isAlphaNum(cleaned[loc[0]-1]) {
		return nil
	}
	if loc[1] < len(cleaned) && isAlphaNum(cleaned[loc[1]]) {
		return nil
	}
	m := seasonSXXRe.FindStringSubmatch(cleaned)
	n, _ := strconv.ParseInt(m[1], 10, 64)
	return &n
}

// releaseYearRe extracts a plausible release year from a post or
// filename string.
var releaseYearRe = regexp.MustCompile(`\b((?:19|20)\d{2})\b`)

// qualityTokenRe matches release-quality tokens; everything from the
// first one onward in a release name is packaging, not title.
var qualityTokenRe = regexp.MustCompile(`(?i)\b(2160p|1440p|1080p|720p|576p|480p|540p|4k|uhd|bluray|blu-ray|web[-_. ]?dl|webrip|hdrip|bdrip|dvdrip|h\.?264|h\.?265|x264|x265|hevc|aac|ac3|eac3|ddp\d?|dts|hdr10?\+?|remux|proper|repack|10bit|dual[- ]audio|multi[- ]audio|eng|hindi)\b`)

// bracketSegRe matches one [bracketed] segment (release group tags,
// audio/codec notes, content hashes).
var bracketSegRe = regexp.MustCompile(`\[[^\]]*\]`)

var (
	trailingYearParenRe = regexp.MustCompile(`\s*\(\s*(?:19|20)\d{2}\s*\)$`)
	trailingDashNumRe   = regexp.MustCompile(`\s*-\s*\d{1,4}$`)
	trailingNumRe       = regexp.MustCompile(`\s+\d{1,4}$`)
)

// CleanReleaseName reduces a CircleFTP post name or release filename
// to a displayable title: leading release-group tags (including
// truncated ones like "Group] Name") are dropped, the name is cut at
// the first quality token or bracketed segment, separators collapse
// to spaces, and a trailing bare number left behind by the cut (an
// episode counter or the year) is dropped. A parenthesised year is
// preferred; otherwise the first plausible year anywhere in the raw
// string is returned alongside (0 if none).
func CleanReleaseName(raw string) (string, int) {
	s := strings.TrimSpace(raw)
	year := 0
	if m := yearParenRe.FindStringSubmatch(s); m != nil {
		year, _ = strconv.Atoi(m[1])
	} else if m := releaseYearRe.FindStringSubmatch(s); m != nil {
		year, _ = strconv.Atoi(m[1])
	}
	strippedLead := false
	// Strip leading bracketed group tags, including truncated forms
	// with no opening bracket ("SAD] Show", "Group]Show").
	for {
		t := strings.TrimLeft(s, " \t")
		if strings.HasPrefix(t, "[") {
			if i := strings.Index(t, "]"); i >= 0 {
				s = t[i+1:]
				strippedLead = true
				continue
			}
			break
		}
		if i := strings.Index(t, "]"); i > 0 && i <= 40 && !strings.ContainsAny(t[:i], " \t") {
			s = t[i+1:]
			strippedLead = true
			continue
		}
		s = t
		break
	}
	truncated := false
	if loc := qualityTokenRe.FindStringIndex(s); loc != nil {
		s = s[:loc[0]]
		truncated = true
	}
	if loc := bracketSegRe.FindStringIndex(s); loc != nil {
		s = s[:loc[0]]
		truncated = true
	}
	s = bracketSegRe.ReplaceAllString(s, " ")
	// A quality cut inside parentheses leaves a dangling "(" tail
	// ("Show - 01 (BDRip 1080p" cut at 1080p -> "Show - 01 (").
	if strings.Count(s, "(") > strings.Count(s, ")") {
		if i := strings.LastIndex(s, "("); i >= 0 {
			s = s[:i]
		}
	}
	s = strings.NewReplacer("_", " ", ".", " ").Replace(s)
	s = strings.Join(strings.Fields(s), " ")
	s = strings.Trim(s, " -–—[")
	if truncated || strippedLead {
		// Drop a parenthesised year and/or trailing episode counter
		// left behind by the cuts above.
		s = trailingYearParenRe.ReplaceAllString(s, "")
		s = trailingDashNumRe.ReplaceAllString(s, "")
		s = trailingNumRe.ReplaceAllString(s, "")
		s = strings.Trim(s, " -–—[")
	}
	if s == "" {
		s = strings.TrimSpace(raw)
	}
	return s, year
}

// KindFromPayloadType maps a CircleFTP post type to our title kind.
// multiFile deliberately returns "" (multi-part movies and series
// packs share it), leaving the decision to filename heuristics.
func KindFromPayloadType(t string) string {
	switch strings.ToLower(strings.TrimSpace(t)) {
	case "series", "tv", "show":
		return "tv"
	case "movie", "singlevideo", "singlefile":
		return "movie"
	}
	return ""
}
