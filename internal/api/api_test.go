package api

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
)

func testHandler() http.Handler {
	webFS := fstest.MapFS{
		"index.html": {Data: []byte("<title>CircleFlix</title>")},
	}
	return NewMux(18790, webFS, slog.New(slog.NewTextHandler(io.Discard, nil)))
}

func TestRoutes(t *testing.T) {
	t.Parallel()
	handler := testHandler()
	tests := []struct {
		name       string
		method     string
		path       string
		wantStatus int
		wantBody   string // exact body, when checkExact is set
		checkExact bool
		wantSubstr string
	}{
		{
			name:       "health",
			method:     http.MethodGet,
			path:       "/api/health",
			wantStatus: http.StatusOK,
			wantBody:   "{\"status\":\"ok\",\"port\":18790}\n",
			checkExact: true,
		},
		{
			name:       "unknown api path is JSON 404",
			method:     http.MethodGet,
			path:       "/api/nope",
			wantStatus: http.StatusNotFound,
			wantBody:   "{\"detail\":\"Not Found\"}\n",
			checkExact: true,
		},
		{
			name:       "bare api path is JSON 404",
			method:     http.MethodGet,
			path:       "/api",
			wantStatus: http.StatusNotFound,
			wantBody:   "{\"detail\":\"Not Found\"}\n",
			checkExact: true,
		},
		{
			name:       "root serves placeholder",
			method:     http.MethodGet,
			path:       "/",
			wantStatus: http.StatusOK,
			wantSubstr: "<title>CircleFlix</title>",
		},
		{
			name:       "SPA fallback serves placeholder",
			method:     http.MethodGet,
			path:       "/title/1",
			wantStatus: http.StatusOK,
			wantSubstr: "<title>CircleFlix</title>",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			req := loopbackRequest(tt.method, tt.path, nil)
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)

			if rec.Code != tt.wantStatus {
				t.Fatalf("status = %d, want %d (body %q)", rec.Code, tt.wantStatus, rec.Body.String())
			}
			if tt.checkExact && rec.Body.String() != tt.wantBody {
				t.Errorf("body = %q, want %q", rec.Body.String(), tt.wantBody)
			}
			if tt.wantSubstr != "" && !strings.Contains(rec.Body.String(), tt.wantSubstr) {
				t.Errorf("body = %q, want substring %q", rec.Body.String(), tt.wantSubstr)
			}
			if tt.path == "/api/health" {
				var health HealthResponse
				if err := json.Unmarshal(rec.Body.Bytes(), &health); err != nil {
					t.Fatalf("decode health body: %v", err)
				}
				if health.Status != "ok" || health.Port != 18790 {
					t.Errorf("health = %+v, want {ok 18790}", health)
				}
				if ct := rec.Header().Get("Content-Type"); ct != "application/json" {
					t.Errorf("Content-Type = %q, want application/json", ct)
				}
			}
		})
	}
}

// loopbackRequest builds a test request with a loopback Host, as a
// browser on this machine would send (the Host guard rejects
// non-loopback hosts in non-LAN mode).
func loopbackRequest(method, target string, body io.Reader) *http.Request {
	req := httptest.NewRequest(method, target, body)
	req.Host = "127.0.0.1:18765"
	req.RemoteAddr = "127.0.0.1:49152"
	return req
}
