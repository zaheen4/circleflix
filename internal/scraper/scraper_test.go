package scraper

import (
	"context"
	"errors"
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
