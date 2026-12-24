package api

import (
	"strconv"
	"strings"
	"unicode"
)

// Tiered fuzzy name matching for unified search. Users cannot be
// trusted to spell titles accurately from memory, so matching is
// deliberately forgiving while ranking stays strict: exact and
// prefix matches always outrank token matches, which outrank
// edit-distance (typo) matches. Normalization folds case,
// diacritics, and punctuation on both sides.

type nameMatchScore struct {
	tier         int
	yearMismatch int
	editDist     int
	lenDiff      int
}

var foldRunes = map[rune]string{
	'à': "a", 'á': "a", 'â': "a", 'ã': "a", 'ä': "a", 'å': "a", 'ā': "a", 'ă': "a", 'ą': "a",
	'ç': "c", 'ć': "c", 'č': "c",
	'è': "e", 'é': "e", 'ê': "e", 'ë': "e", 'ē': "e", 'ĕ': "e", 'ė': "e", 'ę': "e", 'ě': "e",
	'ì': "i", 'í': "i", 'î': "i", 'ï': "i", 'ī': "i", 'ĭ': "i", 'į': "i", 'ı': "i",
	'ñ': "n", 'ń': "n",
	'ò': "o", 'ó': "o", 'ô': "o", 'õ': "o", 'ö': "o", 'ø': "o", 'ō': "o", 'ŏ': "o", 'ő': "o",
	'ù': "u", 'ú': "u", 'û': "u", 'ü': "u", 'ū': "u", 'ŭ': "u", 'ů': "u", 'ű': "u", 'ų': "u",
	'ý': "y", 'ÿ': "y", 'ß': "ss", 'æ': "ae", 'œ': "oe", 'ł': "l", 'đ': "d", 'ð': "d", 'þ': "th",
}

// normalizeSearchText lowercases, folds diacritics, and turns
// every non-letter/digit into a space, collapsing whitespace.
func normalizeSearchText(s string) string {
	var b strings.Builder
	for _, r := range s {
		r = unicode.ToLower(r)
		if rep, ok := foldRunes[r]; ok {
			b.WriteString(rep)
			continue
		}
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(r)
		} else {
			b.WriteByte(' ')
		}
	}
	return strings.Join(strings.Fields(b.String()), " ")
}

func searchTokens(norm string) []string {
	if norm == "" {
		return nil
	}
	return strings.Fields(norm)
}

// stopwords are dropped from query tokens (when others remain):
// users type articles from memory ("the zebra crossing…") and a
// single unmatched token would otherwise fail every tier.
var searchStopwords = map[string]bool{"the": true, "a": true, "an": true}

func dropStopwords(toks []string) []string {
	out := toks[:0]
	for _, t := range toks {
		if !searchStopwords[t] {
			out = append(out, t)
		}
	}
	if len(out) == 0 {
		return toks
	}
	return out
}

// queryYear extracts a trailing-style 4-digit year token (19xx/20xx)
// from the normalized query tokens, returning it and the rest.
func splitQueryYear(toks []string) (year int64, rest []string, found bool) {
	for i, t := range toks {
		if len(t) == 4 {
			if y, err := strconv.ParseInt(t, 10, 64); err == nil && y >= 1900 && y <= 2099 {
				rest = append(append([]string{}, toks[:i]...), toks[i+1:]...)
				return y, rest, true
			}
		}
	}
	return 0, toks, false
}

func maxEditsForToken(tok string) int {
	switch {
	case len(tok) <= 3:
		return 0
	case len(tok) <= 5:
		return 1
	default:
		return 2
	}
}

// damerauLevenshtein is the restricted (optimal string alignment)
// edit distance: insertions, deletions, substitutions, and
// adjacent transpositions each cost 1.
func damerauLevenshtein(a, b string) int {
	ar, br := []rune(a), []rune(b)
	la, lb := len(ar), len(br)
	if la == 0 {
		return lb
	}
	if lb == 0 {
		return la
	}
	prev2 := make([]int, lb+1)
	prev := make([]int, lb+1)
	cur := make([]int, lb+1)
	for j := 0; j <= lb; j++ {
		prev[j] = j
	}
	for i := 1; i <= la; i++ {
		cur[0] = i
		for j := 1; j <= lb; j++ {
			cost := 1
			if ar[i-1] == br[j-1] {
				cost = 0
			}
			best := min3(prev[j]+1, cur[j-1]+1, prev[j-1]+cost)
			if i > 1 && j > 1 && ar[i-1] == br[j-2] && ar[i-2] == br[j-1] {
				best = min2(best, prev2[j-2]+1)
			}
			cur[j] = best
		}
		prev2, prev, cur = prev, cur, prev2
	}
	return prev[lb]
}

func min2(a, b int) int {
	if a < b {
		return a
	}
	return b
}

func min3(a, b, c int) int { return min2(a, min2(b, c)) }

// tokenEditDist is 0 when the candidate token contains the query
// token (prefix/substring already matched at a better tier),
// else the raw edit distance.
func tokenEditDist(qTok, cTok string) int {
	if cTok == qTok || strings.HasPrefix(cTok, qTok) || strings.Contains(cTok, qTok) {
		return 0
	}
	return damerauLevenshtein(qTok, cTok)
}

func tokenFuzzyMatch(qTok, cTok string) bool {
	if strings.HasPrefix(cTok, qTok) || strings.Contains(cTok, qTok) {
		return true
	}
	return damerauLevenshtein(qTok, cTok) <= maxEditsForToken(qTok)
}

// scoreNameMatch scores one candidate name against the query.
// ok=false means no tier matched. Lower tier/editDist/lenDiff
// sort first; yearMismatch demotes within a tier when the query
// carries a year the candidate does not share.
func scoreNameMatch(queryNorm string, qToks []string, candNorm string, candName string, candYear *int64, queryYear int64, hasQueryYear bool) (nameMatchScore, bool) {
	_ = candName
	cToks := searchTokens(candNorm)
	yearMismatch := 0
	if hasQueryYear && candYear != nil && *candYear != queryYear {
		yearMismatch = 1
	}
	lenDiff := len([]rune(candNorm)) - len([]rune(queryNorm))
	if lenDiff < 0 {
		lenDiff = -lenDiff
	}
	// No remaining tokens (year-only query): year equality decides.
	if len(qToks) == 0 {
		if hasQueryYear && candYear != nil && *candYear == queryYear {
			return nameMatchScore{tier: 3, editDist: 0, lenDiff: lenDiff}, true
		}
		return nameMatchScore{}, false
	}
	totalEdit := 0
	for _, qt := range qToks {
		best := int(^uint(0) >> 1)
		for _, ct := range cToks {
			if d := tokenEditDist(qt, ct); d < best {
				best = d
			}
		}
		totalEdit += best
	}
	switch {
	case candNorm == queryNorm:
		return nameMatchScore{tier: 0, yearMismatch: yearMismatch, editDist: 0, lenDiff: lenDiff}, true
	case strings.HasPrefix(candNorm, queryNorm):
		return nameMatchScore{tier: 1, yearMismatch: yearMismatch, editDist: totalEdit, lenDiff: lenDiff}, true
	}
	allPrefix := true
	allSubstring := true
	for _, qt := range qToks {
		prefixHit, substrHit := false, false
		for _, ct := range cToks {
			if strings.HasPrefix(ct, qt) {
				prefixHit = true
			}
			if strings.Contains(ct, qt) {
				substrHit = true
			}
		}
		if !prefixHit {
			allPrefix = false
		}
		if !substrHit {
			allSubstring = false
		}
	}
	if allPrefix {
		return nameMatchScore{tier: 2, yearMismatch: yearMismatch, editDist: totalEdit, lenDiff: lenDiff}, true
	}
	if allSubstring {
		return nameMatchScore{tier: 3, yearMismatch: yearMismatch, editDist: totalEdit, lenDiff: lenDiff}, true
	}
	allFuzzy := true
	for _, qt := range qToks {
		hit := false
		for _, ct := range cToks {
			if tokenFuzzyMatch(qt, ct) {
				hit = true
				break
			}
		}
		if !hit {
			allFuzzy = false
			break
		}
	}
	if allFuzzy {
		return nameMatchScore{tier: 4, yearMismatch: yearMismatch, editDist: totalEdit, lenDiff: lenDiff}, true
	}
	return nameMatchScore{}, false
}

func compareScores(a, b nameMatchScore) int {
	if a.tier != b.tier {
		return a.tier - b.tier
	}
	if a.yearMismatch != b.yearMismatch {
		return a.yearMismatch - b.yearMismatch
	}
	if a.editDist != b.editDist {
		return a.editDist - b.editDist
	}
	return a.lenDiff - b.lenDiff
}

// bestDidYouMean picks the closest title name for a "Did you
// mean …?" suggestion when nothing matched any tier: the title
// minimizing total per-token edit distance, requiring at least
// one query token within its typo allowance of a title token.
func bestDidYouMean(qToks []string, names []string) *string {
	if len(qToks) == 0 {
		return nil
	}
	bestTotal := int(^uint(0) >> 1)
	var best string
	for _, name := range names {
		cToks := searchTokens(normalizeSearchText(name))
		if len(cToks) == 0 {
			continue
		}
		total := 0
		anyClose := false
		for _, qt := range qToks {
			minDist := int(^uint(0) >> 1)
			for _, ct := range cToks {
				if d := tokenEditDist(qt, ct); d < minDist {
					minDist = d
				}
			}
			if minDist <= maxEditsForToken(qt) {
				anyClose = true
			}
			total += minDist
		}
		if anyClose && total < bestTotal {
			bestTotal = total
			best = name
		}
	}
	if best == "" {
		return nil
	}
	return &best
}
