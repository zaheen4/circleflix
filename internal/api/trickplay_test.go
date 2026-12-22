package api

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/zaheen4/circleflix/internal/playback"
	"github.com/zaheen4/circleflix/internal/streaming"
)

// fakeTrickplayFFmpeg sleeps briefly (generation in flight), then
// writes one dummy sprite and exits 0. The manager probes the dummy
// sprite, fails, and falls back to source-derived tile dims.
const fakeTrickplayFFmpeg = `#!/bin/sh
for last; do :; done
dir=$(dirname "$last")
sleep 0.4
printf 'sprite-bytes' > "$dir/sprite-001.jpg"
exit 0
`

func TestTrickplayEndpoints(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fake ffmpeg is a POSIX shell script")
	}
	if _, err := exec.LookPath("ffprobe"); err != nil {
		t.Skip("ffprobe not available")
	}
	t.Parallel()

	var fakePath string
	env := newPlaybackEnv(t, playback.Options{}, streaming.Options{
		MaxBytes: 1 << 30,
		ToolOptions: streaming.ToolOptions{
			EnvLookup: func(k string) (string, bool) {
				if k == "CIRCLEFLIX_FFMPEG" && fakePath != "" {
					return fakePath, true
				}
				return "", false
			},
		},
	})
	fakePath = filepath.Join(env.root, "ffmpeg-fake")
	if err := os.WriteFile(fakePath, []byte(fakeTrickplayFFmpeg), 0o755); err != nil {
		t.Fatal(err)
	}
	clip := makeMediaClip(t, env.cfg.LibraryPath) // 128x96, 1s
	_, ep, _ := env.seedEpisodeFile(t, "downloaded")
	ctx := context.Background()
	if _, err := env.db.ExecContext(ctx, `UPDATE download_jobs SET dest_path=? WHERE episode_id=? AND status='complete'`, clip, ep.ID); err != nil {
		t.Fatal(err)
	}

	// Sprite route does not start generation: 404 before any ensure.
	rec := doPlayback(env.handler, http.MethodGet, fmt.Sprintf("/api/playback/%d/trickplay/sprite-001.jpg", ep.ID), "", loopbackAddr)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("sprite before generation = %d (%s), want 404", rec.Code, rec.Body.String())
	}
	if matches, _ := filepath.Glob(filepath.Join(env.root, "state", "stream-cache", "trickplay", "ep*")); len(matches) != 0 {
		t.Errorf("sprite route started generation: dirs %v", matches)
	}

	// Storyboard: 503 while generating, then 200 text/vtt + no-store.
	deadline := time.Now().Add(15 * time.Second)
	var sbRecBody string
	var sbRecCT, sbRecCC string
	for {
		rec = doPlayback(env.handler, http.MethodGet, fmt.Sprintf("/api/playback/%d/storyboard.vtt", ep.ID), "", loopbackAddr)
		if rec.Code == http.StatusOK {
			sbRecBody = rec.Body.String()
			sbRecCT = rec.Header().Get("Content-Type")
			sbRecCC = rec.Header().Get("Cache-Control")
			break
		}
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("storyboard = %d (%s), want 503 while generating / 200 when ready", rec.Code, rec.Body.String())
		}
		if time.Now().After(deadline) {
			t.Fatalf("storyboard never became ready; last = %s", rec.Body.String())
		}
		time.Sleep(50 * time.Millisecond)
	}
	if sbRecCT != "text/vtt" {
		t.Errorf("storyboard Content-Type = %q, want text/vtt", sbRecCT)
	}
	if sbRecCC != "no-store" {
		t.Errorf("storyboard Cache-Control = %q, want no-store", sbRecCC)
	}
	// Fallback dims from the 128x96 clip scaled to 160 wide -> 160x120.
	if !strings.Contains(sbRecBody, "WEBVTT") || !strings.Contains(sbRecBody, "sprite-001.jpg#xywh=0,0,160,120") {
		t.Errorf("storyboard = %q, want WEBVTT + first cue sprite-001.jpg#xywh=0,0,160,120", sbRecBody)
	}

	// Sprite serves immutable JPEG bytes.
	rec = doPlayback(env.handler, http.MethodGet, fmt.Sprintf("/api/playback/%d/trickplay/sprite-001.jpg", ep.ID), "", loopbackAddr)
	if rec.Code != http.StatusOK {
		t.Fatalf("sprite = %d (%s), want 200", rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); ct != "image/jpeg" {
		t.Errorf("sprite Content-Type = %q, want image/jpeg", ct)
	}
	if cc := rec.Header().Get("Cache-Control"); cc != "public, max-age=31536000, immutable" {
		t.Errorf("sprite Cache-Control = %q, want immutable", cc)
	}
	if rec.Body.String() != "sprite-bytes" {
		t.Errorf("sprite body = %q, want sprite-bytes", rec.Body.String())
	}

	// Invalid names -> 404 (including traversal and storyboard itself).
	for _, file := range []string{"sprite-abc.jpg", "sprite-01.jpg", "sprite-0001.jpg", "storyboard.vtt", "random.txt"} {
		rec = doPlayback(env.handler, http.MethodGet, fmt.Sprintf("/api/playback/%d/trickplay/%s", ep.ID, file), "", loopbackAddr)
		if rec.Code != http.StatusNotFound {
			t.Errorf("sprite %q = %d (%s), want 404", file, rec.Code, rec.Body.String())
		}
	}
	rec = doPlayback(env.handler, http.MethodGet, fmt.Sprintf("/api/playback/%d/trickplay/%%2e%%2e%%2fsprite-001.jpg", ep.ID), "", loopbackAddr)
	if rec.Code != http.StatusNotFound {
		t.Errorf("traversal sprite = %d (%s), want 404", rec.Code, rec.Body.String())
	}
	// Missing (valid shape, not generated) -> 404.
	rec = doPlayback(env.handler, http.MethodGet, fmt.Sprintf("/api/playback/%d/trickplay/sprite-999.jpg", ep.ID), "", loopbackAddr)
	if rec.Code != http.StatusNotFound {
		t.Errorf("missing sprite = %d (%s), want 404", rec.Code, rec.Body.String())
	}
}

func TestFrameEndpoint(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fake ffmpeg is a POSIX shell script")
	}
	if _, err := exec.LookPath("ffprobe"); err != nil {
		t.Skip("ffprobe not available")
	}
	t.Parallel()

	var fakePath string
	env := newPlaybackEnv(t, playback.Options{}, streaming.Options{
		MaxBytes: 1 << 30,
		ToolOptions: streaming.ToolOptions{
			EnvLookup: func(k string) (string, bool) {
				if k == "CIRCLEFLIX_FFMPEG" && fakePath != "" {
					return fakePath, true
				}
				return "", false
			},
		},
	})
	invLog := filepath.Join(env.root, "frame-invocations.log")
	fakePath = filepath.Join(env.root, "ffmpeg-frame-fake")
	script := "#!/bin/sh\n" +
		"printf 'invoke\\n' >> '" + invLog + "'\n" +
		"for last; do :; done\n" +
		"printf 'frame-bytes' > \"$last\"\n"
	if err := os.WriteFile(fakePath, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	clip := makeMediaClip(t, env.cfg.LibraryPath) // 1s clip
	_, ep, _ := env.seedEpisodeFile(t, "downloaded")
	ctx := context.Background()
	if _, err := env.db.ExecContext(ctx, `UPDATE download_jobs SET dest_path=? WHERE episode_id=? AND status='complete'`, clip, ep.ID); err != nil {
		t.Fatal(err)
	}
	framePath := func(q string) string {
		return fmt.Sprintf("/api/playback/%d/frame?%s", ep.ID, q)
	}
	countInvocations := func() int {
		data, err := os.ReadFile(invLog)
		if err != nil {
			return 0
		}
		return strings.Count(strings.TrimSpace(string(data)), "invoke")
	}

	// Invalid at values -> 422.
	for _, q := range []string{"at=abc", "at=-1", "at=", ""} {
		path := fmt.Sprintf("/api/playback/%d/frame", ep.ID)
		if q != "" {
			path += "?" + q
		}
		rec := doPlayback(env.handler, http.MethodGet, path, "", loopbackAddr)
		if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "Invalid frame timestamp") {
			t.Errorf("frame?%s = %d (%s), want 422 Invalid frame timestamp", q, rec.Code, rec.Body.String())
		}
	}
	// Beyond duration (1s clip, slot 20) -> 404.
	rec := doPlayback(env.handler, http.MethodGet, framePath("at=25"), "", loopbackAddr)
	if rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), "out of range") {
		t.Errorf("frame at=25 = %d (%s), want 404 out of range", rec.Code, rec.Body.String())
	}
	if got := countInvocations(); got != 0 {
		t.Errorf("invocations = %d, want 0 (rejections must not extract)", got)
	}

	// First valid request generates (slot 0).
	rec = doPlayback(env.handler, http.MethodGet, framePath("at=0"), "", loopbackAddr)
	if rec.Code != http.StatusOK {
		t.Fatalf("frame at=0 = %d (%s), want 200", rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); ct != "image/jpeg" {
		t.Errorf("frame Content-Type = %q, want image/jpeg", ct)
	}
	if cc := rec.Header().Get("Cache-Control"); cc != "public, max-age=31536000, immutable" {
		t.Errorf("frame Cache-Control = %q, want immutable", cc)
	}
	if rec.Body.String() != "frame-bytes" {
		t.Errorf("frame body = %q, want frame-bytes", rec.Body.String())
	}
	if got := countInvocations(); got != 1 {
		t.Errorf("invocations after first frame = %d, want 1", got)
	}

	// Same slot (at=9 quantises to 0) serves cache: still 1 invocation.
	rec = doPlayback(env.handler, http.MethodGet, framePath("at=9"), "", loopbackAddr)
	if rec.Code != http.StatusOK || rec.Body.String() != "frame-bytes" {
		t.Errorf("cached frame = %d (%q), want 200 frame-bytes", rec.Code, rec.Body.String())
	}
	if got := countInvocations(); got != 1 {
		t.Errorf("invocations after cache hit = %d, want 1", got)
	}
}

// TestFrameEndpointExact pins &exact=1 semantics: millisecond
// precision (no 10s slot quantisation), out-of-range rejected
// without extracting, repeat same-timestamp requests hit cache.
func TestFrameEndpointExact(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fake ffmpeg is a POSIX shell script")
	}
	if _, err := exec.LookPath("ffprobe"); err != nil {
		t.Skip("ffprobe not available")
	}
	t.Parallel()

	var fakePath string
	env := newPlaybackEnv(t, playback.Options{}, streaming.Options{
		MaxBytes: 1 << 30,
		ToolOptions: streaming.ToolOptions{
			EnvLookup: func(k string) (string, bool) {
				if k == "CIRCLEFLIX_FFMPEG" && fakePath != "" {
					return fakePath, true
				}
				return "", false
			},
		},
	})
	invLog := filepath.Join(env.root, "exact-invocations.log")
	fakePath = filepath.Join(env.root, "ffmpeg-exact-fake")
	script := "#!/bin/sh\n" +
		"printf 'invoke\\n' >> '" + invLog + "'\n" +
		"for last; do :; done\n" +
		"printf 'exact-bytes' > \"$last\"\n"
	if err := os.WriteFile(fakePath, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	clip := makeMediaClip(t, env.cfg.LibraryPath) // 1s clip
	_, ep, _ := env.seedEpisodeFile(t, "downloaded")
	ctx := context.Background()
	if _, err := env.db.ExecContext(ctx, `UPDATE download_jobs SET dest_path=? WHERE episode_id=? AND status='complete'`, clip, ep.ID); err != nil {
		t.Fatal(err)
	}
	countInvocations := func() int {
		data, err := os.ReadFile(invLog)
		if err != nil {
			return 0
		}
		return strings.Count(strings.TrimSpace(string(data)), "invoke")
	}
	framePath := func(q string) string {
		return fmt.Sprintf("/api/playback/%d/frame?%s", ep.ID, q)
	}

	// Exact beyond duration -> 404 without extracting.
	rec := doPlayback(env.handler, http.MethodGet, framePath("at=25&exact=1"), "", loopbackAddr)
	if rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), "out of range") {
		t.Errorf("exact at=25 = %d (%s), want 404 out of range", rec.Code, rec.Body.String())
	}
	if got := countInvocations(); got != 0 {
		t.Errorf("invocations = %d, want 0", got)
	}

	// Exact inside duration extracts once; repeat hits cache.
	rec = doPlayback(env.handler, http.MethodGet, framePath("at=0.5&exact=1"), "", loopbackAddr)
	if rec.Code != http.StatusOK || rec.Body.String() != "exact-bytes" {
		t.Fatalf("exact at=0.5 = %d (%q), want 200 exact-bytes", rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); ct != "image/jpeg" {
		t.Errorf("exact Content-Type = %q, want image/jpeg", ct)
	}
	rec = doPlayback(env.handler, http.MethodGet, framePath("at=0.5&exact=1"), "", loopbackAddr)
	if rec.Code != http.StatusOK {
		t.Fatalf("exact repeat = %d, want 200", rec.Code)
	}
	if got := countInvocations(); got != 1 {
		t.Errorf("invocations = %d, want 1 (exact cache hit)", got)
	}

	// Slot mode at the same timestamp is a separate cache entry.
	rec = doPlayback(env.handler, http.MethodGet, framePath("at=0.5"), "", loopbackAddr)
	if rec.Code != http.StatusOK {
		t.Fatalf("slot at=0.5 = %d, want 200", rec.Code)
	}
	if got := countInvocations(); got != 2 {
		t.Errorf("invocations = %d, want 2 (slot entry separate from exact)", got)
	}
}
