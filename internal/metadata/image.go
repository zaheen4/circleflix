package metadata

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/color"
	_ "image/gif"
	"image/jpeg"
	"image/png"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"

	"golang.org/x/image/draw"
	_ "golang.org/x/image/webp"
)

// MaxImageBytes mirrors matcher.MAX_IMAGE_BYTES: artwork downloads
// larger than this are rejected.
const MaxImageBytes = 5_000_000

// MaxArtworkDim caps stored artwork's longest side. Posters are
// displayed at ≲600px even on dense displays, so originals (seen
// up to 4000×5925, ~4.7 MB) are pure payload and decode cost;
// downscaling at ingest is visually lossless at display size.
const MaxArtworkDim = 800

// maxArtworkPixels bounds decoded work: legitimate posters seen in
// the wild top out near 24 MP; anything larger is passed through
// undecoded rather than allocating hundreds of MB for a resize.
const maxArtworkPixels = 25_000_000

// DownscaleImageBytes re-encodes artwork whose longest side exceeds
// MaxArtworkDim to that bound. PNG stays PNG (alpha preserved);
// other formats become JPEG composited on white. Undecodable,
// already-small, or implausibly large inputs pass through unchanged
// — the size check runs on the image header before any full decode,
// so a tiny compressed decompression bomb cannot force a huge
// allocation.
func DownscaleImageBytes(data []byte) []byte {
	cfg, format, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return data
	}
	w, h := cfg.Width, cfg.Height
	if w <= MaxArtworkDim && h <= MaxArtworkDim {
		return data
	}
	if int64(w)*int64(h) > maxArtworkPixels {
		return data
	}
	img, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return data
	}
	b := img.Bounds()
	scale := float64(MaxArtworkDim) / float64(w)
	if float64(h)*scale > MaxArtworkDim {
		scale = float64(MaxArtworkDim) / float64(h)
	}
	nw := int(float64(w)*scale + 0.5)
	nh := int(float64(h)*scale + 0.5)
	if nw < 1 || nh < 1 {
		return data
	}
	dst := image.NewRGBA(image.Rect(0, 0, nw, nh))
	var buf bytes.Buffer
	if format == "png" {
		draw.CatmullRom.Scale(dst, dst.Bounds(), img, b, draw.Src, nil)
		if err := png.Encode(&buf, dst); err != nil {
			return data
		}
		return buf.Bytes()
	}
	draw.Draw(dst, dst.Bounds(), &image.Uniform{C: color.White}, image.Point{}, draw.Src)
	draw.CatmullRom.Scale(dst, dst.Bounds(), img, b, draw.Over, nil)
	if err := jpeg.Encode(&buf, dst, &jpeg.Options{Quality: 82}); err != nil {
		return data
	}
	return buf.Bytes()
}

// imageTransport, when set, replaces dialing entirely (tests
// simulate a public upstream over a local server) and skips the
// SSRF guard below. Production always leaves it nil. The holder
// wrapper gives Swap/CAS an identity to compare on restore.
type transportHolder struct{ rt http.RoundTripper }

var imageTransport atomic.Pointer[transportHolder]

func currentImageTransport() http.RoundTripper {
	if h := imageTransport.Load(); h != nil {
		return h.rt
	}
	return nil
}

// SetImageTransportForTest installs a transport for the SSRF
// guard's test seam and returns a restore function. Test-only:
// production code must never call it. Restore is a compare-and-swap
// back to the previous holder, so a late restore never clobbers a
// newer install. Callers must still not run seam tests in parallel:
// the seam is process-global, and a sibling's restore to nil would
// re-enable the guard under this test's in-flight downloads.
func SetImageTransportForTest(rt http.RoundTripper) func() {
	h := &transportHolder{rt: rt}
	prev := imageTransport.Swap(h)
	return func() { imageTransport.CompareAndSwap(h, prev) }
}

// validateImageURL rejects artwork URLs that are not public
// http(s) endpoints: non-http schemes, userinfo, loopback/private/
// link-local literal hosts, and hostnames resolving to any
// non-public address. Metadata responses are upstream-controlled
// strings; without this, a hostile or compromised metadata payload
// could make the app fetch loopback/LAN services and then serve the
// body back as a "poster".
func validateImageURL(ctx context.Context, rawurl string) error {
	u, err := url.Parse(rawurl)
	if err != nil {
		return fmt.Errorf("parse image url: %w", err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return fmt.Errorf("image url scheme %q not allowed", u.Scheme)
	}
	if u.User != nil {
		return fmt.Errorf("image url must not contain userinfo")
	}
	host := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
	if host == "" {
		return fmt.Errorf("image url has no host")
	}
	if host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return fmt.Errorf("image url host %q is loopback", host)
	}
	if addr, err := netip.ParseAddr(host); err == nil {
		if !isPublicAddr(addr) {
			return fmt.Errorf("image url host %q is not a public address", host)
		}
		return nil
	}
	addrs, err := net.DefaultResolver.LookupIP(ctx, "ip", host)
	if err != nil {
		return fmt.Errorf("resolve image host %q: %w", host, err)
	}
	for _, a := range addrs {
		addr, ok := netip.AddrFromSlice(a)
		if !ok || !isPublicAddr(addr.Unmap()) {
			return fmt.Errorf("image host %q resolves to a non-public address", host)
		}
	}
	return nil
}

func isPublicAddr(addr netip.Addr) bool {
	return !addr.IsLoopback() && !addr.IsPrivate() && !addr.IsLinkLocalUnicast() &&
		!addr.IsLinkLocalMulticast() && !addr.IsMulticast() && !addr.IsUnspecified()
}

// DownloadImage mirrors matcher._download_image: GET with HTTP 200
// required, an image content-type when the header is present, at
// most MaxImageBytes streamed, and an atomic write to dest. Every
// failure returns false; callers log and swallow, matching Python's
// never-fail-the-caller contract for artwork. Non-public URLs are
// refused before dialing (see validateImageURL), including across
// redirects.
func DownloadImage(ctx context.Context, url, dest string) bool {
	rt := currentImageTransport()
	client := &http.Client{
		Timeout: 10 * time.Second,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 5 {
				return fmt.Errorf("too many redirects")
			}
			if rt == nil {
				return validateImageURL(req.Context(), req.URL.String())
			}
			return nil
		},
	}
	if rt != nil {
		client.Transport = rt
	} else if err := validateImageURL(ctx, url); err != nil {
		return false
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return false
	}
	req.Header.Set("User-Agent", UserAgentHeader)
	resp, err := client.Do(req)
	if err != nil {
		return false
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return false
	}
	contentType := strings.ToLower(strings.TrimSpace(resp.Header.Get("Content-Type")))
	if contentType != "" && !strings.HasPrefix(contentType, "image/") {
		return false
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, MaxImageBytes+1))
	if err != nil || len(data) == 0 || len(data) > MaxImageBytes {
		return false
	}
	data = DownscaleImageBytes(data)
	dir := filepath.Dir(dest)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return false
	}
	tmp, err := os.CreateTemp(dir, ".dl-*")
	if err != nil {
		return false
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return false
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return false
	}
	if err := os.Rename(tmpName, dest); err != nil {
		_ = os.Remove(tmpName)
		return false
	}
	return true
}
