package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestPickFolderConcurrentBusy(t *testing.T) {
	srv, handler, _, _ := settingsTestServer(t)
	entered := make(chan struct{})
	release := make(chan struct{})
	var enterOnce sync.Once
	srv.deps.PickFolder = func(string) (*string, error) {
		enterOnce.Do(func() { close(entered) })
		<-release
		return nil, nil
	}
	firstDone := make(chan int, 1)
	go func() {
		rec := doJSON(handler, http.MethodPost, "/api/settings/library/pick", "{}")
		firstDone <- rec.Code
	}()
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("first picker never started")
	}
	second := doJSON(handler, http.MethodPost, "/api/settings/library/pick", "{}")
	if second.Code != http.StatusConflict || !strings.Contains(second.Body.String(), "already open") {
		t.Errorf("concurrent picker = %d (%s), want 409 already open", second.Code, second.Body.String())
	}
	close(release)
	select {
	case code := <-firstDone:
		if code != http.StatusOK {
			t.Errorf("first picker = %d, want 200", code)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("first picker never finished")
	}
	// The lock is released on completion; a third request succeeds.
	third := doJSON(handler, http.MethodPost, "/api/settings/library/pick", "{}")
	if third.Code != http.StatusOK {
		t.Errorf("picker after completion = %d (%s), want 200", third.Code, third.Body.String())
	}
}

func redirectServer(location string) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Location", location)
		w.WriteHeader(http.StatusFound)
	}))
}

func TestFetchLatestViaRedirectHostGuard(t *testing.T) {
	// Not parallel: overrides package-level githubWebBase.
	origWeb := githubWebBase
	defer func() { githubWebBase = origWeb }()
	foreign := redirectServer("https://evil.example/releases/tag/v9.9.9")
	defer foreign.Close()
	githubWebBase = foreign.URL

	if _, _, err := fetchLatestViaRedirect(t.Context(), "owner/repo", "dev"); err == nil || !strings.Contains(err.Error(), "escaped expected host") {
		t.Errorf("foreign host redirect err = %v, want host rejection", err)
	}

	relative := redirectServer("/releases/tag/v9.9.9")
	defer relative.Close()
	githubWebBase = relative.URL
	tag, releaseURL, err := fetchLatestViaRedirect(t.Context(), "owner/repo", "dev")
	if err != nil {
		t.Fatalf("same-host relative redirect: %v", err)
	}
	if tag != "9.9.9" || releaseURL == nil || *releaseURL != relative.URL+"/releases/tag/v9.9.9" {
		t.Errorf("same-host redirect = %q, %v", tag, releaseURL)
	}
}
