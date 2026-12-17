package api

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/zaheen4/circleflix/internal/scraper"
)

// folderListingPage renders an Apache-style autoindex page for a folder
// containing the given entries.
func folderListingPage(entries ...string) string {
	var b strings.Builder
	b.WriteString("<html><body><table>\n<tr><th>Name</th></tr>\n")
	b.WriteString(`<tr><td><a href="../">Parent Directory</a></td></tr>` + "\n")
	for _, e := range entries {
		b.WriteString(`<tr><td><a href="` + e + `">` + e + `</a></td></tr>` + "\n")
	}
	b.WriteString("</table></body></html>")
	return b.String()
}

func cannedFolderResponse(status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body))}
}

// TestSourcesListCountsChildrenInParallel proves the /api/sources/list
// child-count fetches run concurrently (bounded), keep the listing order,
// attach the right count per subdirectory, and omit counts for failed
// sub-fetches.
func TestSourcesListCountsChildrenInParallel(t *testing.T) {
	t.Parallel()
	const (
		rootPath     = "/FILE/Root/"
		subDelay     = 200 * time.Millisecond
		workerBudget = 4
	)
	type subdir struct {
		name  string
		child int
		fail  bool
	}
	// 7 directories: under the 25 cap, enough that 4 workers need two
	// waves (sequential would be 7 x 200ms = 1.4s).
	dirs := []subdir{
		{name: "Alpha", child: 5},
		{name: "Beta", child: 2},
		{name: "Broken", fail: true},
		{name: "Gamma", child: 4},
		{name: "Delta", child: 1},
		{name: "Epsilon", child: 3},
		{name: "Zeta", child: 6},
	}
	childrenByPath := map[string][]string{}
	for _, d := range dirs {
		if d.fail {
			continue
		}
		names := make([]string, d.child)
		for i := range names {
			names[i] = fmt.Sprintf("ep%02d.mkv", i+1)
		}
		childrenByPath[rootPath+d.name+"/"] = names
	}
	// Root listing order, with a file interleaved to prove non-directory
	// entries keep their place and get no count.
	expected := []string{}
	var rootHTML strings.Builder
	rootHTML.WriteString("<html><body><table>\n<tr><th>Name</th></tr>\n")
	rootHTML.WriteString(`<tr><td><a href="../">Parent Directory</a></td></tr>` + "\n")
	for i, d := range dirs {
		if i == 2 {
			rootHTML.WriteString(`<tr><td><a href="notes.txt">notes.txt</a></td></tr>` + "\n")
			expected = append(expected, "notes.txt")
		}
		rootHTML.WriteString(`<tr><td><a href="` + d.name + `/">` + d.name + `</a></td></tr>` + "\n")
		expected = append(expected, d.name)
	}
	rootHTML.WriteString("</table></body></html>")

	var mu sync.Mutex
	hits := map[string]int{}
	inFlight, maxInFlight := 0, 0
	rt := roundTripperFunc(func(r *http.Request) (*http.Response, error) {
		mu.Lock()
		hits[r.URL.Path]++
		inFlight++
		if inFlight > maxInFlight {
			maxInFlight = inFlight
		}
		mu.Unlock()
		defer func() {
			mu.Lock()
			inFlight--
			mu.Unlock()
		}()
		if r.URL.Path == rootPath {
			return cannedFolderResponse(http.StatusOK, rootHTML.String()), nil
		}
		time.Sleep(subDelay) // every subdirectory response is slow
		children, ok := childrenByPath[r.URL.Path]
		if !ok {
			return cannedFolderResponse(http.StatusNotFound, "not found"), nil
		}
		return cannedFolderResponse(http.StatusOK, folderListingPage(children...)), nil
	})
	srv := NewServer(Deps{
		Port:   18765,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Scraper: &scraper.Client{
			HTTP: &http.Client{
				Transport:     rt,
				CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
			},
			RetryDelay: time.Millisecond,
		},
	})
	handler := srv.Handler(fstest.MapFS{"index.html": {Data: []byte("x")}})

	start := time.Now()
	rec := requestJSON(handler, http.MethodGet, "/api/sources/list?url=http://ftp6.circleftp.net"+rootPath, "")
	elapsed := time.Since(start)
	if rec.Code != http.StatusOK {
		t.Fatalf("list = %d (%s)", rec.Code, rec.Body.String())
	}
	if elapsed >= 800*time.Millisecond {
		t.Errorf("list took %v; sequential fetches would be >= 1.4s, want < 800ms", elapsed)
	}
	out := decodeBody[FolderListOut](t, rec)
	if len(out.Entries) != len(expected) {
		t.Fatalf("entries = %d, want %d (%s)", len(out.Entries), len(expected), rec.Body.String())
	}
	for i, want := range expected {
		if out.Entries[i].Name != want {
			t.Errorf("entry %d = %q, want %q (order changed)", i, out.Entries[i].Name, want)
		}
	}
	byName := map[string]FolderEntryOut{}
	for _, e := range out.Entries {
		byName[e.Name] = e
	}
	for _, d := range dirs {
		e := byName[d.name]
		if d.fail {
			if e.ChildCount != nil {
				t.Errorf("%s child_count = %d, want omitted (fetch failed)", d.name, *e.ChildCount)
			}
			continue
		}
		if e.ChildCount == nil {
			t.Errorf("%s child_count = nil, want %d", d.name, d.child)
		} else if *e.ChildCount != int64(d.child) {
			t.Errorf("%s child_count = %d, want %d", d.name, *e.ChildCount, d.child)
		}
	}
	if notes := byName["notes.txt"]; notes.IsDir || notes.ChildCount != nil {
		t.Errorf("notes.txt = %+v, want file with no count", notes)
	}
	mu.Lock()
	gotMaxInFlight := maxInFlight
	gotHits := map[string]int{}
	for k, v := range hits {
		gotHits[k] = v
	}
	mu.Unlock()
	if gotMaxInFlight > workerBudget {
		t.Errorf("max concurrent upstream fetches = %d, want <= %d", gotMaxInFlight, workerBudget)
	}
	if gotHits[rootPath] != 1 {
		t.Errorf("root fetched %d times, want 1", gotHits[rootPath])
	}
	for _, d := range dirs {
		if n := gotHits[rootPath+d.name+"/"]; n != 1 {
			t.Errorf("%s fetched %d times, want 1", d.name, n)
		}
	}
}

// TestCountFolderChildrenCancellation proves a cancelled context stops
// the pool: in-flight fetches abort, no worker is left waiting, and the
// call returns promptly.
func TestCountFolderChildrenCancellation(t *testing.T) {
	t.Parallel()
	dirs := make([]scraper.DirEntry, 10)
	for i := range dirs {
		dirs[i] = scraper.DirEntry{Name: fmt.Sprintf("dir%02d", i), URL: fmt.Sprintf("http://ftp6.circleftp.net/FILE/Root/dir%02d/", i), IsDir: true}
	}
	rt := roundTripperFunc(func(r *http.Request) (*http.Response, error) {
		<-r.Context().Done() // hold the request until the caller cancels
		return nil, r.Context().Err()
	})
	client := &scraper.Client{HTTP: &http.Client{Transport: rt}, RetryDelay: time.Millisecond}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		countFolderChildren(ctx, client, dirs)
		close(done)
	}()
	time.Sleep(50 * time.Millisecond) // let workers pick up requests
	select {
	case <-done:
		t.Fatal("countFolderChildren returned before cancellation")
	default:
	}
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("countFolderChildren did not return after cancellation (worker leak)")
	}
}
