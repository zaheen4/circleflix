package api

import (
	"context"
	"fmt"
	"net/http"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zaheen4/circleflix/internal/playback"
	"github.com/zaheen4/circleflix/internal/streaming"
)

func TestHLSPlaybackEndpoints(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not available")
	}
	if _, err := exec.LookPath("ffprobe"); err != nil {
		t.Skip("ffprobe not available")
	}
	t.Parallel()

	env := newPlaybackEnv(t, playback.Options{}, streaming.Options{MaxBytes: 1 << 30})
	clip := makeMediaClip(t, env.cfg.LibraryPath)
	_, ep, _ := env.seedEpisodeFile(t, "downloaded")
	ctx := context.Background()
	if _, err := env.db.ExecContext(ctx, `UPDATE download_jobs SET dest_path=? WHERE episode_id=? AND status='complete'`, clip, ep.ID); err != nil {
		t.Fatal(err)
	}

	// Prepare with format=hls registers the VOD session (done
	// immediately; segments encode on demand).
	rec := doPlayback(env.handler, http.MethodPost, fmt.Sprintf("/api/playback/%d/prepare?format=hls", ep.ID), "", loopbackAddr)
	if rec.Code != http.StatusOK {
		t.Fatalf("hls prepare = %d (%s), want 200", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"state":"done"`) {
		t.Errorf("hls prepare body = %s, want done state", rec.Body.String())
	}

	// prepare-status?format=hls reports the VOD session.
	rec = doPlayback(env.handler, http.MethodGet, fmt.Sprintf("/api/playback/%d/prepare-status?format=hls", ep.ID), "", loopbackAddr)
	if rec.Code != http.StatusOK {
		t.Fatalf("hls prepare-status = %d (%s)", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"state":"done"`) || !strings.Contains(rec.Body.String(), `"start_pts":0`) {
		t.Errorf("hls prepare-status = %s, want done with start_pts 0", rec.Body.String())
	}

	// Playlist is served immediately: full-timeline VOD with
	// per-segment MAP + ENDLIST.
	playlistPath := fmt.Sprintf("/api/playback/%d/hls/index.m3u8", ep.ID)
	rec = doPlayback(env.handler, http.MethodGet, playlistPath, "", loopbackAddr)
	if rec.Code != http.StatusOK {
		t.Fatalf("playlist = %d (%s), want 200", rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/vnd.apple.mpegurl" {
		t.Errorf("playlist Content-Type = %q, want application/vnd.apple.mpegurl", ct)
	}
	body := rec.Body.String()
	for _, want := range []string{"#EXT-X-PLAYLIST-TYPE:VOD", `URI="init-seg00000.mp4"`, "seg-00000.m4s", "#EXT-X-ENDLIST"} {
		if !strings.Contains(body, want) {
			t.Errorf("playlist missing %q:\n%s", want, body)
		}
	}

	// Segments encode on demand and carry immutable headers.
	for _, file := range []string{"init-seg00000.mp4", "seg-00000.m4s"} {
		rec = doPlayback(env.handler, http.MethodGet, fmt.Sprintf("/api/playback/%d/hls/%s", ep.ID, file), "", loopbackAddr)
		if rec.Code != http.StatusOK {
			t.Fatalf("segment %s = %d (%s), want 200", file, rec.Code, rec.Body.String())
		}
		if ct := rec.Header().Get("Content-Type"); ct != "video/mp4" {
			t.Errorf("%s Content-Type = %q, want video/mp4", file, ct)
		}
		if cc := rec.Header().Get("Cache-Control"); cc != "public, max-age=31536000, immutable" {
			t.Errorf("%s Cache-Control = %q, want immutable", file, cc)
		}
		if rec.Body.Len() == 0 {
			t.Errorf("%s body empty, want encoded bytes", file)
		}
	}

	// Beyond-timeline and invalid names -> 404 JSON.
	for _, file := range []string{"seg-99999.m4s", "random.txt", "seg-abc.m4s", "seg-.m4s", "seg-0001.txt"} {
		rec = doPlayback(env.handler, http.MethodGet, fmt.Sprintf("/api/playback/%d/hls/%s", ep.ID, file), "", loopbackAddr)
		if rec.Code != http.StatusNotFound {
			t.Errorf("segment %q = %d (%s), want 404", file, rec.Code, rec.Body.String())
		}
	}
	for _, file := range []string{"index.m3u8", "../secret", "seg-0001.m4s/extra", "INIT.MP4"} {
		if validHLSSegmentFile(file) {
			t.Errorf("validHLSSegmentFile(%q) = true, want false", file)
		}
	}
	if !validHLSSegmentFile("init-seg00000.mp4") || !validHLSSegmentFile("seg-00000.m4s") || !validHLSSegmentFile("seg-12345.m4s") {
		t.Error("validHLSSegmentFile rejected a legitimate segment name")
	}
	// Traversal attempts never escape the segment dir.
	for _, path := range []string{
		fmt.Sprintf("/api/playback/%d/hls/%%2e%%2e%%2fsecret.txt", ep.ID),
		fmt.Sprintf("/api/playback/%d/hls/..%%2findex.m3u8", ep.ID),
	} {
		rec = doPlayback(env.handler, http.MethodGet, path, "", loopbackAddr)
		if rec.Code != http.StatusNotFound {
			t.Errorf("traversal %q = %d (%s), want 404", path, rec.Code, rec.Body.String())
		}
	}

	// Delete (cancel) is a clean no-op for lazy sessions.
	rec = doPlayback(env.handler, http.MethodDelete, fmt.Sprintf("/api/playback/%d/prepare?format=hls", ep.ID), "", loopbackAddr)
	if rec.Code != http.StatusOK {
		t.Fatalf("hls prepare delete = %d (%s), want 200", rec.Code, rec.Body.String())
	}
	// mp4 prepare status is unaffected by the HLS run (mkv fixture is
	// not browser-native, so with no mp4 prepare started it is idle).
	rec = doPlayback(env.handler, http.MethodGet, fmt.Sprintf("/api/playback/%d/prepare-status", ep.ID), "", loopbackAddr)
	if rec.Code != http.StatusOK {
		t.Fatalf("mp4 prepare-status = %d (%s)", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"state":"idle"`) {
		t.Errorf("mp4 prepare-status = %s, want idle (HLS state must not leak)", rec.Body.String())
	}
}

func TestHLSInvalidStartParam422(t *testing.T) {
	if _, err := exec.LookPath("ffprobe"); err != nil {
		t.Skip("ffprobe not available")
	}
	t.Parallel()
	env := newPlaybackEnv(t, playback.Options{}, streaming.Options{MaxBytes: 1 << 30})
	_, ep, _ := env.seedEpisodeFile(t, "downloaded")

	for _, suffix := range []string{"start=abc", "start=-5", "start="} {
		for _, path := range []string{
			fmt.Sprintf("/api/playback/%d/hls/index.m3u8?%s", ep.ID, suffix),
			fmt.Sprintf("/api/playback/%d/hls/seg-0000.m4s?%s", ep.ID, suffix),
			fmt.Sprintf("/api/playback/%d/subtitles/2.vtt?%s", ep.ID, suffix),
			fmt.Sprintf("/api/playback/%d/prepare?format=hls&%s", ep.ID, suffix),
		} {
			method := http.MethodGet
			if strings.Contains(path, "/prepare?") {
				method = http.MethodPost
			}
			rec := doPlayback(env.handler, method, path, "", loopbackAddr)
			if rec.Code != http.StatusUnprocessableEntity {
				t.Errorf("%s %s = %d (%s), want 422", method, path, rec.Code, rec.Body.String())
				continue
			}
			if !strings.Contains(rec.Body.String(), "Invalid start offset") {
				t.Errorf("%s %s body = %s, want Invalid start offset detail", method, path, rec.Body.String())
			}
		}
	}
	// Valid start values (incl. quantised 1799 -> bucket 1500 route
	// shape) are accepted by the parser: playlist route must not 422
	// (it may 503 while segmenting starts, or beyond).
	rec := doPlayback(env.handler, http.MethodGet, fmt.Sprintf("/api/playback/%d/hls/index.m3u8?start=1799", ep.ID), "", loopbackAddr)
	if rec.Code == http.StatusUnprocessableEntity {
		t.Errorf("valid start=1799 playlist = 422 (%s), want non-422", rec.Body.String())
	}
}

func TestHLSPlaylistFFmpegMissing503HasNoNotReadyHeader(t *testing.T) {
	if _, err := exec.LookPath("ffprobe"); err != nil {
		t.Skip("ffprobe not available")
	}
	t.Parallel()
	env := newPlaybackEnv(t, playback.Options{}, streaming.Options{
		MaxBytes: 1 << 30,
		ToolOptions: streaming.ToolOptions{
			EnvLookup: func(string) (string, bool) { return "", false },
			LookPath: func(name string) (string, error) {
				if name == "ffmpeg" {
					return "", fmt.Errorf("ffmpeg hidden by test")
				}
				return exec.LookPath(name)
			},
		},
	})
	clip := makeMediaClip(t, env.cfg.LibraryPath)
	_, ep, _ := env.seedEpisodeFile(t, "downloaded")
	ctx := context.Background()
	if _, err := env.db.ExecContext(ctx, `UPDATE download_jobs SET dest_path=? WHERE episode_id=? AND status='complete'`, clip, ep.ID); err != nil {
		t.Fatal(err)
	}
	rec := doPlayback(env.handler, http.MethodGet, fmt.Sprintf("/api/playback/%d/hls/index.m3u8", ep.ID), "", loopbackAddr)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("playlist without ffmpeg = %d (%s), want 503", rec.Code, rec.Body.String())
	}
	if h := rec.Header().Get("X-CircleFlix-HLS-Not-Ready"); h != "" {
		t.Errorf("ffmpeg-missing 503 X-CircleFlix-HLS-Not-Ready = %q, want absent (must stay WARN)", h)
	}
	if !strings.Contains(rec.Body.String(), "ffmpeg is not available") {
		t.Errorf("body = %s, want ffmpeg-unavailable detail", rec.Body.String())
	}
}

// TestSubtitlesUnshiftedOnAbsoluteTimeline: subtitle cues are
// served at their absolute times; a legacy ?start= value is
// validated but ignored (no shifting on the VOD timeline).
func TestSubtitlesUnshiftedOnAbsoluteTimeline(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not available")
	}
	if _, err := exec.LookPath("ffprobe"); err != nil {
		t.Skip("ffprobe not available")
	}
	t.Parallel()
	env := newPlaybackEnv(t, playback.Options{}, streaming.Options{MaxBytes: 1 << 30})
	clip := makeMediaClip(t, env.cfg.LibraryPath)
	_, ep, _ := env.seedEpisodeFile(t, "downloaded")
	ctx := context.Background()
	if _, err := env.db.ExecContext(ctx, `UPDATE download_jobs SET dest_path=? WHERE episode_id=? AND status='complete'`, clip, ep.ID); err != nil {
		t.Fatal(err)
	}
	// Fixture subtitle stream index 2 carries a cue at 0.100-0.900.
	rec := doPlayback(env.handler, http.MethodGet, fmt.Sprintf("/api/playback/%d/subtitles/2.vtt?start=300", ep.ID), "", loopbackAddr)
	if rec.Code != http.StatusOK {
		t.Fatalf("subtitles = %d (%s)", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if !strings.Contains(body, "00:00.100 --> 00:00.900") {
		t.Errorf("subtitles = %q, want cue at absolute 00:00.100 (unshifted)", body)
	}
	if !strings.Contains(body, "line:75%") {
		t.Errorf("subtitles = %q, want line:75%% cue lift above the transport chrome", body)
	}
}

// TestHLSPlaylistCarriesAudio pins the single-audio session
// routing: served playlist URIs carry the effective ?audio= (when
// non-default) so hls.js relative segment requests resolve to the
// same session; a legacy ?start= never appears in URIs.
func TestHLSPlaylistCarriesAudio(t *testing.T) {
	ffmpegReal, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg not available")
	}
	if _, err := exec.LookPath("ffprobe"); err != nil {
		t.Skip("ffprobe not available")
	}
	t.Parallel()
	env := newPlaybackEnv(t, playback.Options{}, streaming.Options{MaxBytes: 1 << 30})

	// Two-audio clip: video 0, audio 1 (default), audio 2.
	clip := filepath.Join(env.cfg.LibraryPath, "two-audio.mkv")
	gen := exec.Command(ffmpegReal, "-y",
		"-f", "lavfi", "-i", "testsrc=duration=2:size=128x96:rate=10",
		"-f", "lavfi", "-i", "sine=frequency=440:duration=2",
		"-f", "lavfi", "-i", "sine=frequency=880:duration=2",
		"-map", "0:v", "-map", "1:a", "-map", "2:a",
		"-c:v", "libx264", "-preset", "ultrafast", "-c:a", "aac",
		clip)
	if out, err := gen.CombinedOutput(); err != nil {
		t.Skipf("two-audio clip generation failed: %v\n%s", err, out)
	}
	_, ep, _ := env.seedEpisodeFile(t, "downloaded")
	ctx := context.Background()
	if _, err := env.db.ExecContext(ctx, `UPDATE download_jobs SET dest_path=? WHERE episode_id=? AND status='complete'`, clip, ep.ID); err != nil {
		t.Fatal(err)
	}

	rec := doPlayback(env.handler, http.MethodGet, fmt.Sprintf("/api/playback/%d/hls/index.m3u8?audio=2", ep.ID), "", loopbackAddr)
	if rec.Code != http.StatusOK {
		t.Fatalf("audio playlist = %d (%s)", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if !strings.Contains(body, `URI="init-seg00000.mp4?audio=2"`) {
		t.Errorf("MAP URI not rewritten with audio:\n%s", body)
	}
	if !strings.Contains(body, "seg-00000.m4s?audio=2") || strings.Contains(body, "?start=") {
		t.Errorf("segment URI wrong:\n%s", body)
	}
	if strings.Contains(body, "#EXT-X-MEDIA:") {
		t.Errorf("single-audio playlist must not contain rendition MEDIA lines:\n%s", body)
	}

	// Segment route with the rewritten query resolves the same session.
	rec = doPlayback(env.handler, http.MethodGet, fmt.Sprintf("/api/playback/%d/hls/seg-00000.m4s?audio=2", ep.ID), "", loopbackAddr)
	if rec.Code != http.StatusOK || rec.Body.Len() == 0 {
		t.Errorf("audio segment = %d (%q), want 200 non-empty", rec.Code, rec.Body.String()[:min(len(rec.Body.String()), 80)])
	}
}
