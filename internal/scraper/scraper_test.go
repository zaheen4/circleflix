package scraper

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func cannedResponse(status int, body string, headers map[string]string) *http.Response {
	h := http.Header{}
	for k, v := range headers {
		h.Set(k, v)
	}
	return &http.Response{
		StatusCode: status,
		Header:     h,
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

func testClient(rt roundTripFunc) *Client {
	return &Client{
		HTTP: &http.Client{
			Transport:     rt,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
		RetryDelay: time.Millisecond,
	}
}

// Regression: rebuilding a URL from its decoded path loses the
// original percent-escaping (%26 -> &, %2B -> +, raw parens -> %28),
// and some CircleFTP roots 404 on the mangled form. Trailing-slash and
// parent computations must preserve the input encoding exactly.
func TestURLHelpersPreserveEscaping(t *testing.T) {
	t.Parallel()
	root := "http://ftp16.circleftp.net/FILE/Dubbed%20TV%20Series%20%26%20Shows/Mr.%20Robot%20(TV%20Series%202015-2019)%20%5BDual%20Audio%5D%20%5BHin%2BEng%5D/"
	if got := ensureTrailingSlash(strings.TrimSuffix(root, "/")); got != root {
		t.Errorf("ensureTrailingSlash(no slash) = %q, want %q", got, root)
	}
	if got := ensureTrailingSlash(root); got != root {
		t.Errorf("ensureTrailingSlash(slashed) = %q, want unchanged %q", got, root)
	}
	file := root + "Season%201%201080p/Mr.Robot.S01E01.DD%2B5.1.H.264-Telly.mkv"
	wantParent := root + "Season%201%201080p/"
	if got := parentFolderURL(file); got != wantParent {
		t.Errorf("parentFolderURL = %q, want %q", got, wantParent)
	}
}

func TestURLValidation(t *testing.T) {
	t.Parallel()
	tests := []struct {
		url     string
		wantErr bool
	}{
		{"http://ftp6.circleftp.net/FILE/x/", false},
		{"https://circleftp.net/content/1", false},
		{"http://new.circleftp.net:5000/api/posts", false},
		{"http://ftp6.circleftp.net./FILE/x/", false},
		{"http://localhost:18765/api", true},
		{"http://example.com/x", true},
		{"http://evilcircleftp.net/x", true},
		{"http://circleftp.net.evil.com/x", true},
		{"ftp://ftp6.circleftp.net/x", true},
		{"", true},
	}
	for _, tt := range tests {
		errText := URLValidationErrorDetail(tt.url)
		if (errText != "") != tt.wantErr {
			t.Errorf("URLValidationErrorDetail(%q) = %q, wantErr=%v", tt.url, errText, tt.wantErr)
		}
	}
}

func TestGuardedGetRedirectPolicy(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	requested := []string{}
	rt := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		mu.Lock()
		requested = append(requested, r.URL.String())
		ua := r.Header.Get("User-Agent")
		mu.Unlock()
		if ua == "" {
			t.Errorf("missing User-Agent on %s", r.URL)
		}
		switch r.URL.String() {
		case "http://ftp6.circleftp.net/start":
			return cannedResponse(302, "", map[string]string{"Location": "http://ftp6.circleftp.net/end"}), nil
		case "http://ftp6.circleftp.net/end":
			return cannedResponse(200, "ok", nil), nil
		case "http://ftp6.circleftp.net/escape":
			return cannedResponse(302, "", map[string]string{"Location": "http://127.0.0.1:18765/secret"}), nil
		default:
			// Redirect chains for the hop-limit case and anything else.
			if strings.HasPrefix(r.URL.String(), "http://ftp6.circleftp.net/loop") {
				return cannedResponse(302, "", map[string]string{"Location": "http://ftp6.circleftp.net/loop2"}), nil
			}
			return cannedResponse(404, "nope", nil), nil
		}
	})
	client := testClient(rt)
	ctx := context.Background()

	resp, err := client.GuardedGet(ctx, "http://ftp6.circleftp.net/start")
	if err != nil {
		t.Fatalf("same-host redirect: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != 200 || string(body) != "ok" {
		t.Errorf("same-host redirect result = %d %q", resp.StatusCode, body)
	}

	_, err = client.GuardedGet(ctx, "http://ftp6.circleftp.net/escape")
	var unsafe *UnsafeRedirectError
	if !errors.As(err, &unsafe) {
		t.Fatalf("escape redirect error = %v, want UnsafeRedirectError", err)
	}
	mu.Lock()
	for _, u := range requested {
		if strings.Contains(u, "127.0.0.1") {
			t.Errorf("disallowed redirect target was requested: %s", u)
		}
	}
	mu.Unlock()

	_, err = client.GuardedGet(ctx, "http://ftp6.circleftp.net/loop")
	var tooMany *TooManyRedirectsError
	if !errors.As(err, &tooMany) {
		t.Fatalf("redirect loop error = %v, want TooManyRedirectsError", err)
	}
}

func TestGuardedGetRetries500Once(t *testing.T) {
	t.Parallel()
	hits := 0
	rt := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		hits++
		if hits == 1 {
			return cannedResponse(500, "boom", nil), nil
		}
		return cannedResponse(200, "recovered", nil), nil
	})
	resp, err := testClient(rt).GuardedGet(context.Background(), "http://ftp9.circleftp.net/x")
	if err != nil {
		t.Fatalf("GuardedGet: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != 200 || hits != 2 {
		t.Errorf("status=%d hits=%d, want 200/2", resp.StatusCode, hits)
	}
}

const apacheListing = `<html><body><table>
<tr><th><a href="?C=N;O=D">Name</a></th><th><a href="?C=M;O=A">Last modified</a></th><th><a href="?C=S;O=A">Size</a></th></tr>
<tr><td><a href="../">Parent Directory</a></td><td>-</td><td>-</td></tr>
<tr><td><a href="Show.S01E01.1080p.mkv">Show.S01E01.1080p.mkv</a></td><td>2024-01-02 03:04</td><td>5.5G</td></tr>
<tr><td><a href="Season%201%201080p/">Season 1 1080p</a></td><td>2024-01-02 03:04</td><td>-</td></tr>
<tr><td><a href="https://external.example.com/x.mkv">External</a></td><td>2024-01-02 03:04</td><td>1K</td></tr>
</table></body></html>`

func TestParseListingApache(t *testing.T) {
	t.Parallel()
	entries := ParseListing(apacheListing, "http://ftp6.circleftp.net/FILE/Show/")
	if len(entries) != 2 {
		t.Fatalf("entries = %+v, want file + season dir only", entries)
	}
	if entries[0].IsDir || entries[0].Name != "Show.S01E01.1080p.mkv" {
		t.Errorf("file entry = %+v", entries[0])
	}
	wantSize := int64(int64(5.5 * 1024 * 1024 * 1024))
	if entries[0].SizeBytes == nil || *entries[0].SizeBytes != wantSize {
		t.Errorf("size = %v, want %d", entries[0].SizeBytes, wantSize)
	}
	if !entries[1].IsDir || entries[1].Name != "Season 1 1080p" {
		t.Errorf("dir entry = %+v", entries[1])
	}
	if entries[1].SizeBytes != nil {
		t.Errorf("dir size = %v, want nil", entries[1].SizeBytes)
	}
}

func TestNamingHelpers(t *testing.T) {
	t.Parallel()
	if s, n, ok := ParseEpisodeTag("mr.robot.s01e01.1080p.mkv"); !ok || s != 1 || n != 1 {
		t.Errorf("sxxexx = %d,%d,%v", s, n, ok)
	}
	if s, n, ok := ParseEpisodeTag("Show 2x03.mkv"); !ok || s != 2 || n != 3 {
		t.Errorf("nxn = %d,%d,%v", s, n, ok)
	}
	if _, _, ok := ParseEpisodeTag("movie.2024.1080p.mkv"); ok {
		t.Error("plain movie: want no episode tag")
	}
	if q := ParseQuality("x.2160p.mkv"); q == nil || *q != "2160p" {
		t.Errorf("quality = %v", q)
	}
	if q := ParseQuality("x.1920x1080.mkv"); q == nil || *q != "1080p" {
		t.Errorf("dimensions quality = %v", q)
	}
	if q := ParseQuality("x.UHD.mkv"); q == nil || *q != "2160p" {
		t.Errorf("uhd quality = %v", q)
	}
	if q := ParseQuality("x.WEB-DL.mkv"); q != nil {
		t.Errorf("web-dl quality = %v, want nil", q)
	}
	if n := ParseSeasonNumber("Season 1 1080p"); n == nil || *n != 1 {
		t.Errorf("season word = %v", n)
	}
	if n := ParseSeasonNumber("Mr.Robot.S01.1080p"); n == nil || *n != 1 {
		t.Errorf("season sxx = %v", n)
	}
	if n := ParseSeasonNumber("Mr. Robot (TV Series 2015-2019)"); n != nil {
		t.Errorf("show folder season = %v, want nil", n)
	}
	name, year := ParseShowFolder("Mr. Robot (TV Series 2015-2019)")
	if name != "Mr. Robot" || year == nil || *year != 2015 {
		t.Errorf("show folder = %q %v", name, year)
	}
	if !IsVideoFile("a.MKV") || IsVideoFile("a.txt") {
		t.Error("IsVideoFile mismatch")
	}
}

func TestResolveDirectFolderWithSeasons(t *testing.T) {
	t.Parallel()
	rt := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		switch r.URL.String() {
		case "http://ftp6.circleftp.net/FILE/Show/":
			return cannedResponse(200, apacheListing, nil), nil
		case "http://ftp6.circleftp.net/FILE/Season%201%201080p/":
			return cannedResponse(200, `<table><tr><td><a href="Show.S01E01.1080p.mkv">Show.S01E01.1080p.mkv</a></td><td>-</td><td>2G</td></tr></table>`, nil), nil
		default:
			// Season dir URL may arrive percent-encoded differently;
			// match by decoded suffix.
			if strings.Contains(r.URL.Path, "Season 1 1080p") {
				return cannedResponse(200, `<table><tr><td><a href="Show.S01E01.1080p.mkv">x</a></td><td>-</td><td>2G</td></tr></table>`, nil), nil
			}
			return cannedResponse(404, "nope", nil), nil
		}
	})
	folders, err := testClient(rt).ResolveSourceURL(context.Background(), "http://ftp6.circleftp.net/FILE/Show/")
	if err != nil {
		t.Fatalf("ResolveSourceURL: %v", err)
	}
	if len(folders) != 1 || folders[0].KindGuess != "tv" || len(folders[0].Entries) != 1 {
		t.Fatalf("folders = %+v", folders)
	}
}

func TestResolveUnsupportedHost(t *testing.T) {
	t.Parallel()
	_, err := testClient(roundTripFunc(func(r *http.Request) (*http.Response, error) {
		return cannedResponse(200, "", nil), nil
	})).ResolveSourceURL(context.Background(), "http://example.com/x/")
	var unres *UnresolvableSourceError
	if !errors.As(err, &unres) {
		t.Fatalf("err = %v, want UnresolvableSourceError", err)
	}
	if !strings.Contains(err.Error(), "Unsupported URL host") {
		t.Errorf("err = %q", err.Error())
	}
}

func TestSearchPostsCache(t *testing.T) {
	t.Parallel()
	hits := 0
	rt := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		hits++
		return cannedResponse(200, `{"posts":[{"id":7,"name":"Example","year":"2021","quality":"1080p","type":"series","image":"poster.jpg","categories":[{"name":"TV"}]}]}`, nil), nil
	})
	client := testClient(rt)
	first, err := client.SearchPosts(context.Background(), "example")
	if err != nil {
		t.Fatalf("SearchPosts: %v", err)
	}
	second, err := client.SearchPosts(context.Background(), " EXAMPLE ")
	if err != nil {
		t.Fatalf("cached SearchPosts: %v", err)
	}
	if len(first) != 1 || len(second) != 1 || hits != 1 {
		t.Errorf("results %d/%d hits %d, want 1/1/1 (300s cache)", len(first), len(second), hits)
	}
	if first[0].ImageFilename == nil || *first[0].ImageFilename != "poster.jpg" {
		t.Errorf("image filename = %v", first[0].ImageFilename)
	}
	if len(first[0].Categories) != 1 || first[0].Categories[0] != "TV" {
		t.Errorf("categories = %v", first[0].Categories)
	}
}

func TestSourceFoldersFromPost(t *testing.T) {
	t.Parallel()
	payload := map[string]any{
		"type": "series",
		"content": []any{
			map[string]any{"seasonName": "Season 1", "episodes": []any{
				map[string]any{"link": "http://ftp16.circleftp.net/FILE/S1/ep1.mkv"},
				map[string]any{"link": "http://ftp16.circleftp.net/FILE/S1/ep2.mkv"},
			}},
		},
	}
	folders := SourceFoldersFromPost(payload)
	if len(folders) != 1 || len(folders[0].Entries) != 2 {
		t.Fatalf("folders = %+v", folders)
	}
	if folders[0].BaseURL != "http://ftp16.circleftp.net/FILE/S1/" {
		t.Errorf("base = %q", folders[0].BaseURL)
	}
	if folders[0].Entries[0].SizeBytes != nil {
		t.Error("post entries must carry nil sizes before enrichment")
	}
}

func TestResolveContentPropagatesSeasonName(t *testing.T) {
	t.Parallel()
	postJSON := `{"type":"series","content":[
		{"seasonName":"Season 1","episodes":[
			{"link":"http://ftp16.circleftp.net/FILE/Show/ep1.mkv"},
			{"link":"http://ftp16.circleftp.net/FILE/Show/ep2.mkv"}]},
		{"seasonName":"Season 2","episodes":[
			{"link":"http://ftp16.circleftp.net/FILE/Show/ep3.mkv"}]},
		"http://ftp16.circleftp.net/FILE/Extras/bonus.mkv"
	]}`
	rt := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		switch {
		case strings.HasPrefix(r.URL.String(), APIPostBase+"/posts/42"):
			return cannedResponse(200, postJSON, nil), nil
		case strings.HasPrefix(r.URL.String(), "http://ftp16.circleftp.net/FILE/"):
			return cannedResponse(200, "", nil), nil
		default:
			return cannedResponse(404, "", nil), nil
		}
	})
	folders, err := testClient(rt).resolveContent(context.Background(), "42")
	if err != nil {
		t.Fatalf("resolveContent: %v", err)
	}
	want := map[string]string{
		"http://ftp16.circleftp.net/FILE/Show/|ep1.mkv":     "Season 1",
		"http://ftp16.circleftp.net/FILE/Show/|ep3.mkv":     "Season 2",
		"http://ftp16.circleftp.net/FILE/Extras/|bonus.mkv": "",
	}
	got := map[string]string{}
	for _, f := range folders {
		if len(f.Entries) == 0 {
			t.Fatalf("empty folder %+v", f)
		}
		got[f.BaseURL+"|"+f.Entries[0].Name] = f.SeasonName
	}
	if len(got) != len(want) {
		t.Fatalf("folders = %+v, want %d groups", got, len(want))
	}
	for key, season := range want {
		if got[key] != season {
			t.Errorf("SeasonName for %s = %q, want %q (all: %+v)", key, got[key], season, got)
		}
	}
}

func TestFetchIndexTreeFallback(t *testing.T) {
	t.Parallel()
	rt := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		return nil, &urlErrorForTest{}
	})
	groups := testClient(rt).FetchIndexTree(context.Background())
	if len(groups) == 0 {
		t.Fatal("fallback groups empty")
	}
	foundMovies := false
	for _, g := range groups {
		if g.Name == "Movies" && len(g.Roots) > 0 {
			foundMovies = true
		}
	}
	if !foundMovies {
		t.Errorf("fallback groups = %+v, want a Movies group", groups)
	}
}

type urlErrorForTest struct{}

func (e *urlErrorForTest) Error() string   { return "forced transport failure" }
func (e *urlErrorForTest) Timeout() bool   { return false }
func (e *urlErrorForTest) Temporary() bool { return false }

// TestEnrichPostFolderSizesParallel: listing fetches run on a
// bounded pool (not sequentially), results land on the right
// folders in order, and the 12-folder cap still applies.
func TestEnrichPostFolderSizesParallel(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	cur, peak, reqs := 0, 0, 0
	rt := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		mu.Lock()
		cur++
		reqs++
		if cur > peak {
			peak = cur
		}
		mu.Unlock()
		time.Sleep(60 * time.Millisecond)
		mu.Lock()
		cur--
		mu.Unlock()
		// Folder URLs look like .../F<i>/ — echo a listing whose
		// single entry carries a folder-specific size.
		idx := 0
		for _, seg := range strings.Split(r.URL.Path, "/") {
			if strings.HasPrefix(seg, "F") {
				_, _ = fmt.Sscanf(seg, "F%d", &idx)
			}
		}
		body := `<table><tr><td><a href="ep.mkv">ep.mkv</a></td><td>-</td><td>` +
			fmt.Sprintf("%dG", idx+1) + `</td></tr></table>`
		return cannedResponse(200, body, nil), nil
	})
	c := testClient(rt)
	makeFolders := func(n int) []SourceFolder {
		folders := make([]SourceFolder, n)
		for i := range folders {
			folders[i] = SourceFolder{
				BaseURL: fmt.Sprintf("http://ftp6.circleftp.net/FILE/F%d/", i),
				Entries: []DirEntry{{Name: "ep.mkv"}},
			}
		}
		return folders
	}

	folders := makeFolders(8)
	start := time.Now()
	out := c.enrichPostFolderSizes(context.Background(), folders)
	elapsed := time.Since(start)
	if elapsed >= 400*time.Millisecond {
		t.Errorf("enrich took %v for 8x60ms fetches, want well under sequential 480ms", elapsed)
	}
	mu.Lock()
	gotPeak, gotReqs := peak, reqs
	mu.Unlock()
	if gotPeak < 3 || gotPeak > enrichWorkers {
		t.Errorf("peak concurrency = %d, want 3..%d (bounded pool)", gotPeak, enrichWorkers)
	}
	if gotReqs != 8 {
		t.Errorf("listing requests = %d, want 8", gotReqs)
	}
	for i := range out {
		want := int64(i+1) << 30
		if out[i].Entries[0].SizeBytes == nil || *out[i].Entries[0].SizeBytes != want {
			t.Errorf("folder %d size = %v, want %d (order preserved)", i, out[i].Entries[0].SizeBytes, want)
		}
	}

	// Cap: only the first maxEnrichFolders folders are enriched.
	mu.Lock()
	reqs = 0
	mu.Unlock()
	folders = makeFolders(maxEnrichFolders + 2)
	out = c.enrichPostFolderSizes(context.Background(), folders)
	mu.Lock()
	gotReqs = reqs
	mu.Unlock()
	if gotReqs != maxEnrichFolders {
		t.Errorf("capped requests = %d, want %d", gotReqs, maxEnrichFolders)
	}
	if out[maxEnrichFolders].Entries[0].SizeBytes != nil {
		t.Error("folder beyond cap was enriched, want untouched")
	}
}

func TestParseEpisodeTagInContext(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name       string
		file       string
		parent     string
		wantSeason int
		wantNumber int
		wantOK     bool
	}{
		{"span resolves to first episode", "Show.S01E01-E02.1080p.mkv", "Show", 1, 1, true},
		{"specials map to season zero", "Show SP1.mkv", "Show", 0, 1, true},
		{"ova maps to season zero", "Show.OVA2.mkv", "Show", 0, 2, true},
		{"absolute numbering", "Some Anime Ep 1187.mkv", "Some Anime", 1, 1187, true},
		{"episode word absolute", "Some Anime Episode 42.mkv", "Some Anime", 1, 42, true},
		{"bare E inherits parent season", "E05.mkv", "Season 2", 2, 5, true},
		{"bare E in S02 folder", "Show.E07.720p.mkv", "S02", 2, 7, true},
		{"bare E defaults season one", "Show.E03.mkv", "Show", 1, 3, true},
		{"series word parent", "E04.mkv", "Series 3", 3, 4, true},
		{"anime dash absolute", "Some Show - 12 [1080p].mkv", "Some Show", 1, 12, true},
		{"fansub bracket absolute", "[Subs] Some Show - 157 (1080p) [ABCD1234].mkv", "Some Show", 1, 157, true},
		{"anime number inherits season folder", "Some Show - 03.mkv", "Season 2", 2, 3, true},
		{"plain movie stays unmatched", "movie.2024.1080p.mkv", "Movies", 0, 0, false},
		{"hash-like name stays unmatched", "abc123e05def.mkv", "Show", 0, 0, false},
		{"quality tokens are not episodes", "Show.1080p.WEB.mkv", "Show", 0, 0, false},
		{"fansub spaced dash with paren quality", "[HorribleSubs] Some Show - 01 [1080p].mkv", "Some Show", 1, 1, true},
		{"fansub spaced dash bdrip", "[Group] Some Ghoul - 03 (BDRip 1080p x264) [AB12CD34].mkv", "Some Ghoul", 1, 3, true},
		{"numbered title keeps episode counter", "Some Psycho 100 - 07.mkv", "Some Psycho 100", 1, 7, true},
		{"part numbering", "some.war.2017.part03.1080p.bluray.x264.mkv", "Some War", 1, 3, true},
		{"glued season tag after title", "grouptheshowss01e12-blueyes.mkv", "The Show", 1, 12, true},
		{"glued tag rejects implausible season", "grouptheshowss99e12.mkv", "The Show", 0, 0, false},
		{"anime version-suffixed number", "[Group] Some Show - 146v2 (1080p) [ABCDEF12].mkv", "Some Show", 1, 146, true},
		{"resolution 576 not anime absolute", "Some Show - 576.mkv", "Some Show", 0, 0, false},
		{"resolution 1440 not anime absolute", "Some Show - 1440.mkv", "Some Show", 0, 0, false},
		{"resolution 720 not special", "Some Show SP720.mkv", "Some Show", 0, 0, false},
		{"resolution 1440 not absolute", "Some Anime Ep 1440.mkv", "Some Anime", 0, 0, false},
		{"resolution 720 not bare E", "Some Show E720.mkv", "Some Show", 0, 0, false},
		{"zero special rejected", "Some Show SP0.mkv", "Some Show", 0, 0, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			s, n, ok := ParseEpisodeTagInContext(tt.file, tt.parent)
			if ok != tt.wantOK || (ok && (s != tt.wantSeason || n != tt.wantNumber)) {
				t.Errorf("ParseEpisodeTagInContext(%q, %q) = %d,%d,%v; want %d,%d,%v",
					tt.file, tt.parent, s, n, ok, tt.wantSeason, tt.wantNumber, tt.wantOK)
			}
		})
	}
}

func TestCleanReleaseName(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		in   string
		want string
		year int
	}{
		{"plain title untouched", "Example Chronicles", "Example Chronicles", 0},
		{"leading group tag", "[ExampleGroup] Example Chronicles", "Example Chronicles", 0},
		{"truncated leading tag", "ExampleGroup] Example Chronicles 001", "Example Chronicles", 0},
		{"quality tail cut", "Example Film 2011 1080p BluRay x264", "Example Film", 2011},
		{"bracket tail cut with year", "Example Film (2011) [1080p]", "Example Film", 2011},
		{"fansub episode name", "[ExampleGroup] Example Show - 01 [1080p]", "Example Show", 0},
		{"dot separated filename", "Example.Show.S01E01.1080p.WEB-DL", "Example Show S01E01", 0},
		{"legit trailing number kept", "Example Apollo 13", "Example Apollo 13", 0},
		{"year only cut", "Example Film 2011 720p WEB DL", "Example Film", 2011},
		{"dangling paren after quality cut", "[Group] Example Show - 01 (BDRip 1080p x264)", "Example Show", 0},
		{"parenthesised year preferred over first year", "Example 1998 Film (2011)", "Example 1998 Film (2011)", 2011},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, year := CleanReleaseName(tt.in)
			if got != tt.want || year != tt.year {
				t.Errorf("CleanReleaseName(%q) = (%q, %d), want (%q, %d)", tt.in, got, year, tt.want, tt.year)
			}
		})
	}
}

func TestFilterDiscoverable(t *testing.T) {
	t.Parallel()
	in := []PostSummary{
		{PostID: 1, Type: "singleFile"},  // generic file post: software/game/APK
		{PostID: 2, Type: "singleVideo"}, // movie
		{PostID: 3, Type: "series"},      // series
		{PostID: 4, Type: "multiFile"},   // ambiguous pack
		{PostID: 5, Type: "Movie"},       // case-insensitive
		{PostID: 6, Type: ""},            // unknown
		{PostID: 7, Type: " tv "},        // trimmed
	}
	got := filterDiscoverable(in)
	var ids []int64
	for _, s := range got {
		ids = append(ids, s.PostID)
	}
	want := []int64{2, 3, 5, 7}
	if len(ids) != len(want) {
		t.Fatalf("filterDiscoverable ids = %v, want %v", ids, want)
	}
	for i := range want {
		if ids[i] != want[i] {
			t.Errorf("ids[%d] = %d, want %d (all: %v)", i, ids[i], want[i], ids)
		}
	}
	if got := filterDiscoverable(nil); len(got) != 0 {
		t.Errorf("filterDiscoverable(nil) = %v, want empty", got)
	}
}
