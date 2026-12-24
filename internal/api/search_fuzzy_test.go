package api

import "testing"

func scoreFor(t *testing.T, query, candidate string, candYear *int64) (nameMatchScore, bool) {
	t.Helper()
	qn := normalizeSearchText(query)
	qy, qtoks, hasYear := splitQueryYear(searchTokens(qn))
	qtoks = dropStopwords(qtoks)
	return scoreNameMatch(qn, qtoks, normalizeSearchText(candidate), candidate, candYear, qy, hasYear)
}

func TestNormalizeSearchText(t *testing.T) {
	t.Parallel()
	cases := map[string]string{
		"Amélie":                "amelie",
		"  The   Dark--Knight ": "the dark knight",
		"Æon Flux":              "aeon flux",
		"Straße":                "strasse",
		"":                      "",
	}
	for in, want := range cases {
		if got := normalizeSearchText(in); got != want {
			t.Errorf("normalizeSearchText(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestDamerauLevenshtein(t *testing.T) {
	t.Parallel()
	cases := []struct {
		a, b string
		want int
	}{
		{"kitten", "sitting", 3},
		{"ab", "ba", 1},
		{"exampl", "example", 1},
		{"manr", "manor", 1},
		{"same", "same", 0},
		{"", "abc", 3},
	}
	for _, tc := range cases {
		if got := damerauLevenshtein(tc.a, tc.b); got != tc.want {
			t.Errorf("damerauLevenshtein(%q,%q) = %d, want %d", tc.a, tc.b, got, tc.want)
		}
	}
}

func TestScoreNameMatchTiers(t *testing.T) {
	t.Parallel()
	cases := []struct {
		query, cand string
		wantTier    int
		wantOK      bool
	}{
		{"Example Manor", "Example Manor", 0, true},
		{"exam", "Example Manor", 1, true},
		{"manor example", "Example Manor", 2, true},
		{"exanple", "Example Manor", 4, true},
		{"exampel manro", "Example Manor", 4, true},
		{"amelie", "Amélie", 0, true},
		{"zzzzz", "Example Manor", 0, false},
		{"manor", "Example Series", 0, false},
		{"the example manor", "Example Manor", 2, true},
	}
	for _, tc := range cases {
		sc, ok := scoreFor(t, tc.query, tc.cand, nil)
		if ok != tc.wantOK {
			t.Errorf("score(%q,%q) ok=%v, want %v", tc.query, tc.cand, ok, tc.wantOK)
			continue
		}
		if ok && sc.tier != tc.wantTier {
			t.Errorf("score(%q,%q) tier=%d, want %d", tc.query, tc.cand, sc.tier, tc.wantTier)
		}
	}
}

func TestScoreNameMatchYearDemotion(t *testing.T) {
	t.Parallel()
	y2024, y2020 := int64p(2024), int64p(2020)
	right, _ := scoreFor(t, "Example Movie 2024", "Example Movie", y2024)
	wrong, _ := scoreFor(t, "Example Movie 2024", "Example Movie", y2020)
	if right.yearMismatch != 0 || wrong.yearMismatch != 1 {
		t.Fatalf("year mismatch flags = %d/%d, want 0/1", right.yearMismatch, wrong.yearMismatch)
	}
	// Year-only query matches only that year's titles.
	if _, ok := scoreFor(t, "2024", "Anything", y2024); !ok {
		t.Error("year-only query should match same-year title")
	}
	if _, ok := scoreFor(t, "2024", "Anything", y2020); ok {
		t.Error("year-only query should not match a different-year title")
	}
}

func TestBestDidYouMean(t *testing.T) {
	t.Parallel()
	names := []string{"Example Manor", "Example Series", "Sample Voyage"}
	got := bestDidYouMean([]string{"exampel", "zzz"}, names)
	if got == nil {
		t.Fatal("bestDidYouMean returned nil")
	}
	if *got != "Example Manor" && *got != "Example Series" {
		t.Errorf("bestDidYouMean = %q, want an Example title", *got)
	}
	if got := bestDidYouMean([]string{"qqqqqq"}, names); got != nil {
		t.Errorf("bestDidYouMean far query = %q, want nil", *got)
	}
	// Empty/punctuation-only names have no tokens and must never be
	// suggested, nor should an empty query produce a suggestion.
	got = bestDidYouMean([]string{"exampel"}, []string{"", "!!!", "---", "Example Manor"})
	if got == nil || *got != "Example Manor" {
		t.Errorf("bestDidYouMean skipping empty names = %v, want Example Manor", got)
	}
	if got := bestDidYouMean(nil, names); got != nil {
		t.Errorf("bestDidYouMean empty query = %q, want nil", *got)
	}
	if got := bestDidYouMean([]string{"exampel"}, []string{"", "!!!", "---"}); got != nil {
		t.Errorf("bestDidYouMean only empty names = %q, want nil", *got)
	}
}
