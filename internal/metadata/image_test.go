package metadata

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestDownloadImageGates pins matcher._download_image's gates:
// HTTP 200 required, image content-type when present, <=5MB cap,
// empty body rejected, no partial file left on failure.
func TestDownloadImageGates(t *testing.T) {
	// Simulate a public upstream: injected transport skips the SSRF
	// guard (production never sets the seam).
	restoreTransport := SetImageTransportForTest(http.DefaultTransport)
	defer restoreTransport()
	jpeg := []byte{0xff, 0xd8, 0xff, 0xe0, 0x00, 0x10, 'J', 'F', 'I', 'F'}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/still.jpg":
			w.Header().Set("Content-Type", "image/jpeg")
			_, _ = w.Write(jpeg)
		case "/noct.jpg":
			_, _ = w.Write(jpeg)
		case "/page.html":
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte("<html></html>"))
		case "/big.jpg":
			w.Header().Set("Content-Type", "image/jpeg")
			_, _ = w.Write([]byte(strings.Repeat("x", MaxImageBytes+1)))
		case "/empty.jpg":
			w.Header().Set("Content-Type", "image/jpeg")
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()

	tests := []struct {
		name   string
		path   string
		wantOK bool
	}{
		{name: "jpeg ok", path: "/still.jpg", wantOK: true},
		{name: "no content type tolerated", path: "/noct.jpg", wantOK: true},
		{name: "html rejected", path: "/page.html", wantOK: false},
		{name: "oversize rejected", path: "/big.jpg", wantOK: false},
		{name: "empty rejected", path: "/empty.jpg", wantOK: false},
		{name: "404 rejected", path: "/missing.jpg", wantOK: false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			dest := filepath.Join(t.TempDir(), "out.jpg")
			got := DownloadImage(context.Background(), server.URL+tc.path, dest)
			if got != tc.wantOK {
				t.Fatalf("DownloadImage(%s) = %v, want %v", tc.path, got, tc.wantOK)
			}
			data, err := os.ReadFile(dest)
			if tc.wantOK {
				if err != nil {
					t.Fatalf("dest not written: %v", err)
				}
				if string(data) != string(jpeg) {
					t.Errorf("dest bytes = %q, want jpeg fixture", data)
				}
			} else if err == nil {
				t.Errorf("dest written on rejection (%d bytes), want no file", len(data))
			}
		})
	}
}
