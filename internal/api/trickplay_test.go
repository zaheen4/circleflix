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
	clip := makeMediaClip(t, env.root) // 128x96, 1s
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
