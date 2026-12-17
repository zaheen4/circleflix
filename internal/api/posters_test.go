package api

import (
	"net/http"
	"os"
	"path/filepath"
	"testing"
)

// TestSPAMissingAssetIs404 pins the SPA catch-all: a missing
// /assets/* file is a real 404 (Python parity), while client routes
// still receive index.html.
func TestSPAMissingAssetIs404(t *testing.T) {
	handler, _, _, _ := goldenServer(t)
	if rec := requestJSON(handler, http.MethodGet, "/assets/missing-xyz.js", ""); rec.Code != http.StatusNotFound {
		t.Fatalf("GET /assets/missing-xyz.js = %d, want 404", rec.Code)
	}
	if rec := requestJSON(handler, http.MethodGet, "/title/1", ""); rec.Code != http.StatusOK {
		t.Fatalf("GET /title/1 = %d, want 200 (SPA route)", rec.Code)
	}
}

// TestPostersStaticMount pins the /posters/<basename> mount mirroring
// Python's StaticFiles(directory=<state>/posters): the frontend loads
// every artwork image from there, so a missing mount serves the SPA
// index.html instead of the image (broken artwork across the UI).
func TestPostersStaticMount(t *testing.T) {
	handler, root, _, _ := goldenServer(t)
	postersDir := filepath.Join(root, "state", "posters")
	if err := os.MkdirAll(filepath.Join(postersDir, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	jpeg := []byte{0xff, 0xd8, 0xff, 0xe0, 0x00, 0x10, 'J', 'F', 'I', 'F'}
	if err := os.WriteFile(filepath.Join(postersDir, "tvmaze-1871.jpg"), jpeg, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(postersDir, "sub", "nested.jpg"), jpeg, 0o644); err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name     string
		method   string
		path     string
		wantCode int
		wantBody []byte
		wantType string
	}{
		{name: "serves poster file", method: http.MethodGet, path: "/posters/tvmaze-1871.jpg", wantCode: http.StatusOK, wantBody: jpeg, wantType: "image/jpeg"},
		{name: "head serves poster file", method: http.MethodHead, path: "/posters/tvmaze-1871.jpg", wantCode: http.StatusOK, wantType: "image/jpeg"},
		{name: "missing poster is 404", method: http.MethodGet, path: "/posters/nope.jpg", wantCode: http.StatusNotFound},
		{name: "nested path is 404", method: http.MethodGet, path: "/posters/sub/nested.jpg", wantCode: http.StatusNotFound},
		{name: "index is 404", method: http.MethodGet, path: "/posters/", wantCode: http.StatusNotFound},
		{name: "post is 404", method: http.MethodPost, path: "/posters/tvmaze-1871.jpg", wantCode: http.StatusNotFound},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			rec := requestJSON(handler, tc.method, tc.path, "")
			if rec.Code != tc.wantCode {
				t.Fatalf("%s %s = %d (%s), want %d", tc.method, tc.path, rec.Code, rec.Body.String(), tc.wantCode)
			}
			if tc.wantBody != nil && rec.Body.String() != string(tc.wantBody) {
				t.Errorf("body = %q, want poster bytes", rec.Body.String())
			}
			if tc.wantType != "" {
				if got := rec.Header().Get("Content-Type"); got != tc.wantType {
					t.Errorf("Content-Type = %q, want %q", got, tc.wantType)
				}
			}
		})
	}
}
