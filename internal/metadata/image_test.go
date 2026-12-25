package metadata

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/jpeg"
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

func TestDownscaleImageBytes(t *testing.T) {
	mkJPEG := func(w, h int) []byte {
		img := image.NewRGBA(image.Rect(0, 0, w, h))
		for y := 0; y < h; y++ {
			for x := 0; x < w; x++ {
				img.Set(x, y, color.RGBA{R: uint8(x % 256), G: uint8(y % 256), B: 128, A: 255})
			}
		}
		var buf bytes.Buffer
		if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 90}); err != nil {
			t.Fatal(err)
		}
		return buf.Bytes()
	}

	big := mkJPEG(1600, 1200)
	out := DownscaleImageBytes(big)
	decoded, _, err := image.Decode(bytes.NewReader(out))
	if err != nil {
		t.Fatalf("decode downscaled: %v", err)
	}
	b := decoded.Bounds()
	if b.Dx() > MaxArtworkDim || b.Dy() > MaxArtworkDim {
		t.Errorf("downscaled bounds = %dx%d, want longest side <= %d", b.Dx(), b.Dy(), MaxArtworkDim)
	}
	if b.Dx() != 800 || b.Dy() != 600 {
		t.Errorf("downscaled bounds = %dx%d, want 800x600 (aspect preserved)", b.Dx(), b.Dy())
	}
	if len(out) >= len(big) {
		t.Errorf("downscaled bytes = %d, want < original %d", len(out), len(big))
	}

	small := mkJPEG(400, 600)
	if got := DownscaleImageBytes(small); !bytes.Equal(got, small) {
		t.Error("already-small image should pass through unchanged")
	}
	garbage := []byte("not an image")
	if got := DownscaleImageBytes(garbage); !bytes.Equal(got, garbage) {
		t.Error("undecodable input should pass through unchanged")
	}
}
