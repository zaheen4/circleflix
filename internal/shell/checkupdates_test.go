package shell

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
)

type fakeNotifyTray struct {
	mu      sync.Mutex
	notices []string
}

func (f *fakeNotifyTray) Run(TrayActions, TrayOptions) error { return nil }
func (f *fakeNotifyTray) Stop()                              {}
func (f *fakeNotifyTray) Notify(message string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.notices = append(f.notices, message)
}

func TestCheckUpdatesGivesVisibleFeedback(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name       string
		body       string
		wantNotice string
		wantOpen   string // substring of the opened URL; "" = opens nothing
	}{
		{
			name:       "up to date notifies without opening the browser",
			body:       `{"current_version":"0.5.0","latest_version":"0.5.0","update_available":false}`,
			wantNotice: "You're up to date (0.5.0)",
			wantOpen:   "",
		},
		{
			name:       "update available notifies and opens release",
			body:       `{"current_version":"0.5.0","latest_version":"0.6.0","update_available":true,"release_url":"https://example.com/releases/v0.6.0"}`,
			wantNotice: "Update available: 0.6.0",
			wantOpen:   "example.com/releases/v0.6.0",
		},
		{
			name:       "failed check notifies without opening the browser",
			body:       `{"current_version":"0.5.0","error":"Update check failed: HTTP 403"}`,
			wantNotice: "Couldn't check for updates",
			wantOpen:   "",
		},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/api/settings/update-check/now" {
					t.Errorf("path = %s, want update-check/now", r.URL.Path)
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(tt.body))
			}))
			defer srv.Close()
			u, err := url.Parse(srv.URL)
			if err != nil {
				t.Fatal(err)
			}
			port, err := strconv.Atoi(u.Port())
			if err != nil {
				t.Fatal(err)
			}

			tray := &fakeNotifyTray{}
			var opened string
			var toasts [][2]string
			app := New(Options{
				Tray: tray,
				Notify: func(title, message string) {
					toasts = append(toasts, [2]string{title, message})
				},
				OpenURL: func(s string) bool {
					opened = s
					return true
				},
				Logger: testLogger(),
			})
			app.checkUpdates(context.Background(), port)

			tray.mu.Lock()
			notices := append([]string(nil), tray.notices...)
			tray.mu.Unlock()
			if len(notices) != 1 || notices[0] != tt.wantNotice {
				t.Errorf("notices = %v, want [%q]", notices, tt.wantNotice)
			}
			if len(toasts) != 1 || toasts[0] != [2]string{"CircleFlix", tt.wantNotice} {
				t.Errorf("toasts = %v, want [[CircleFlix %q]]", toasts, tt.wantNotice)
			}
			if tt.wantOpen == "" {
				if opened != "" {
					t.Errorf("opened = %q, want nothing opened", opened)
				}
			} else if !strings.Contains(opened, tt.wantOpen) {
				t.Errorf("opened = %q, want containing %q", opened, tt.wantOpen)
			}
		})
	}
}
