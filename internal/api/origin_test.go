package api

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/zaheen4/circleflix/internal/config"
)

func TestOriginAllowed(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		origin string
		host   string
		lan    bool
		want   bool
	}{
		{name: "loopback exact", origin: "http://localhost:18765", host: "localhost:18765", want: true},
		{name: "loopback mismatched ports (vite proxy)", origin: "http://localhost:5173", host: "localhost:18765", want: true},
		{name: "loopback ip mismatched ports", origin: "http://127.0.0.1:5173", host: "127.0.0.1:18765", want: true},
		{name: "testserver host", origin: "http://testserver", host: "testserver", want: true},
		{name: "external origin rejected", origin: "https://evil.example.com", host: "localhost:18765", want: false},
		{name: "external host rejected", origin: "http://localhost:18765", host: "evil.example.com", want: false},
		{name: "private ip rejected without lan", origin: "http://192.168.1.5:18765", host: "192.168.1.5:18765", want: false},
		{name: "private ip exact netloc allowed in lan", origin: "http://192.168.1.5:18765", host: "192.168.1.5:18765", lan: true, want: true},
		{
			// LAN mode: mismatched-port private-IP origin,
			// private-literal origin and host both allowed classes, but
			// netlocs differ (mismatched ports) and neither is loopback,
			// so the guard must reject.
			name:   "lan private ip mismatched ports rejected",
			origin: "http://192.168.1.5:9999", host: "192.168.1.5:18765", lan: true, want: false,
		},
		{
			name:   "lan private ip mismatched host rejected",
			origin: "http://192.168.1.5:18765", host: "192.168.1.9:18765", lan: true, want: false,
		},
		{name: "lan loopback origin with private host mismatched rejected", origin: "http://127.0.0.1:3000", host: "192.168.1.5:18765", lan: true, want: false},
		{name: "empty origin host rejected", origin: "", host: "localhost:18765", want: false},
		{name: "public ip rejected in lan", origin: "http://8.8.8.8:18765", host: "8.8.8.8:18765", lan: true, want: false},
		{name: "trailing dot hostname", origin: "http://localhost.:18765", host: "localhost.:18765", want: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := originAllowed(tt.origin, tt.host, tt.lan); got != tt.want {
				t.Errorf("originAllowed(%q, %q, lan=%v) = %v, want %v", tt.origin, tt.host, tt.lan, got, tt.want)
			}
		})
	}
}

func TestOriginGuardMiddleware(t *testing.T) {
	t.Parallel()
	handler := NewServer(Deps{
		Port:   18765,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Config: &config.Config{LAN: true},
	}).Handler(fstest.MapFS{"index.html": {Data: []byte("x")}})

	tests := []struct {
		name       string
		method     string
		origin     string // "" means header absent
		host       string
		wantStatus int
	}{
		{name: "mutating evil origin blocked", method: http.MethodPost, origin: "https://evil.example.com", host: "localhost:18765", wantStatus: http.StatusForbidden},
		{name: "mutating no origin passes guard", method: http.MethodPost, origin: "", host: "localhost:18765", wantStatus: http.StatusNotFound},
		{name: "get evil origin unaffected", method: http.MethodGet, origin: "https://evil.example.com", host: "localhost:18765", wantStatus: http.StatusNotFound},
		{name: "delete lan mismatched private ports blocked", method: http.MethodDelete, origin: "http://192.168.1.5:9999", host: "192.168.1.5:18765", wantStatus: http.StatusForbidden},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			path := "/api/settings/player"
			if tt.method == http.MethodGet {
				path = "/api/titles"
			}
			req := httptest.NewRequest(tt.method, path, strings.NewReader("{}"))
			req.Host = tt.host
			if tt.origin != "" {
				req.Header.Set("Origin", tt.origin)
			}
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			if rec.Code != tt.wantStatus {
				t.Errorf("status = %d, want %d (body %s)", rec.Code, tt.wantStatus, rec.Body.String())
			}
			if tt.wantStatus == http.StatusForbidden {
				wantDetail := `"detail":"Request blocked: mutating requests with an Origin header must come from a loopback origin matching the Host header"`
				if !strings.Contains(rec.Body.String(), wantDetail) {
					t.Errorf("403 body = %s, want detail %s", rec.Body.String(), wantDetail)
				}
			}
		})
	}
}
