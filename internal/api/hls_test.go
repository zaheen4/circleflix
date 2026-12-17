package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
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

// fakeHLSAPIFFmpeg mimics ffmpeg event-mode flushing with a slow
// start: sleep, then init + first segment + playlist, a live pause,
// then the final segment + ENDLIST. The sleeps let handler tests
// observe the 503-before-first-segment and 200-mid-encode windows.
// Every .m3u8 argv entry is treated as an output playlist (legacy
// single-output and rendition multi-output passes share this fake).
const fakeHLSAPIFFmpeg = `#!/bin/sh
dirs=""
for a in "$@"; do
  case "$a" in
    *.m3u8) dirs="$dirs $(dirname "$a")" ;;
  esac
done
sleep 2.5
for dir in $dirs; do
  printf 'init-bytes' > "$dir/init.mp4"
  printf 'seg0-bytes' > "$dir/seg-0000.m4s"
  printf '#EXTM3U\n#EXT-X-VERSION:7\n#EXT-X-TARGETDURATION:4\n#EXT-X-MEDIA-SEQUENCE:0\n#EXT-X-PLAYLIST-TYPE:EVENT\n#EXT-X-MAP:URI="init.mp4"\n#EXTINF:1.000000,\nseg-0000.m4s\n' > "$dir/index.m3u8"
done
sleep 1.5
for dir in $dirs; do
  printf 'seg1-bytes' > "$dir/seg-0001.m4s"
  printf '#EXTINF:1.000000,\nseg-0001.m4s\n#EXT-X-ENDLIST\n' >> "$dir/index.m3u8"
done
exit 0
`

func TestHLSPlaybackEndpoints(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fake ffmpeg is a POSIX shell script")
	}
	if _, err := exec.LookPath("ffprobe"); err != nil {
		t.Skip("ffprobe not available")
	}
	t.Parallel()

	// The manager resolves ffmpeg lazily per request, so the closure
	// can read fakePath once it is assigned after env construction.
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
	if err := os.WriteFile(fakePath, []byte(fakeHLSAPIFFmpeg), 0o755); err != nil {
		t.Fatal(err)
	}

	clip := makeMediaClip(t, env.root)
	_, ep, _ := env.seedEpisodeFile(t, "downloaded")
	ctx := context.Background()
	if _, err := env.db.ExecContext(ctx, `UPDATE download_jobs SET dest_path=? WHERE episode_id=? AND status='complete'`, clip, ep.ID); err != nil {
		t.Fatal(err)
	}

	playlistPath := fmt.Sprintf("/api/playback/%d/hls/index.m3u8", ep.ID)

	// Prepare with format=hls starts background segmenting.
	rec := doPlayback(env.handler, http.MethodPost, fmt.Sprintf("/api/playback/%d/prepare?format=hls", ep.ID), "", loopbackAddr)
	if rec.Code != http.StatusOK {
		t.Fatalf("hls prepare = %d (%s), want 200", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"state":"running"`) && !strings.Contains(rec.Body.String(), `"state":"done"`) {
		t.Errorf("hls prepare body = %s, want running/done state", rec.Body.String())
	}

	// prepare-status?format=hls reports the HLS prepare (not idle/mp4).
	rec = doPlayback(env.handler, http.MethodGet, fmt.Sprintf("/api/playback/%d/prepare-status?format=hls", ep.ID), "", loopbackAddr)
	if rec.Code != http.StatusOK {
		t.Fatalf("hls prepare-status = %d (%s)", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), `"state":"idle"`) {
		t.Errorf("hls prepare-status = %s, want non-idle HLS state", rec.Body.String())
	}

	// Playlist before the first segment exists: 503 + no-store.
	rec = doPlayback(env.handler, http.MethodGet, playlistPath, "", loopbackAddr)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("playlist before first segment = %d (%s), want 503", rec.Code, rec.Body.String())
	}
	if cc := rec.Header().Get("Cache-Control"); cc != "no-store" {
		t.Errorf("503 Cache-Control = %q, want no-store", cc)
	}
	if h := rec.Header().Get("X-CircleFlix-HLS-Not-Ready"); h != "1" {
		t.Errorf("not-ready 503 X-CircleFlix-HLS-Not-Ready = %q, want 1", h)
	}
	if !strings.Contains(rec.Body.String(), "detail") {
		t.Errorf("503 body = %s, want JSON detail", rec.Body.String())
	}

	// Poll the live edge until the playlist is served mid-encode.
	var playlistRecBody string
	deadline := time.Now().Add(15 * time.Second)
	for {
		rec = doPlayback(env.handler, http.MethodGet, playlistPath, "", loopbackAddr)
		if rec.Code == http.StatusOK {
			playlistRecBody = rec.Body.String()
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("playlist never became servable; last = %d (%s)", rec.Code, rec.Body.String())
		}
		time.Sleep(50 * time.Millisecond)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/vnd.apple.mpegurl" {
		t.Errorf("playlist Content-Type = %q, want application/vnd.apple.mpegurl", ct)
	}
	if cc := rec.Header().Get("Cache-Control"); cc != "no-store" {
		t.Errorf("playlist Cache-Control = %q, want no-store", cc)
	}
	if !strings.Contains(playlistRecBody, `#EXT-X-MAP:URI="init.mp4"`) || !strings.Contains(playlistRecBody, "seg-0000.m4s") {
		t.Errorf("live playlist = %q, want MAP + first segment", playlistRecBody)
	}
	if strings.Contains(playlistRecBody, "#EXT-X-ENDLIST") {
		t.Errorf("live playlist already finalized (test missed the live window): %q", playlistRecBody)
	}

	// Segments: immutable video/mp4 with exact bytes.
	for file, wantBody := range map[string]string{"init.mp4": "init-bytes", "seg-0000.m4s": "seg0-bytes"} {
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
		if rec.Body.String() != wantBody {
			t.Errorf("%s body = %q, want %q", file, rec.Body.String(), wantBody)
		}
	}

	// Missing segment (valid shape) and invalid names -> 404 JSON.
	// (index.m3u8 itself is owned by the playlist route above; the
	// segment validator rejects it at unit level.)
	for _, file := range []string{"seg-9999.m4s", "random.txt", "seg-abc.m4s", "seg-.m4s", "seg-0001.txt"} {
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
	if !validHLSSegmentFile("init.mp4") || !validHLSSegmentFile("seg-0000.m4s") || !validHLSSegmentFile("seg-12345.m4s") {
		t.Error("validHLSSegmentFile rejected a legitimate segment name")
	}
	// Traversal attempts never escape the segment dir.
	for _, p := range []string{
		fmt.Sprintf("/api/playback/%d/hls/%%2e%%2e%%2fsecret.txt", ep.ID),
		fmt.Sprintf("/api/playback/%d/hls/..%%2findex.m3u8", ep.ID),
	} {
		rec = doPlayback(env.handler, http.MethodGet, p, "", loopbackAddr)
		if rec.Code != http.StatusNotFound {
			t.Errorf("traversal %q = %d (%s), want 404", p, rec.Code, rec.Body.String())
		}
	}

	// Wait for segmenting to finish, then delete cancels/no-ops cleanly.
	deadline = time.Now().Add(15 * time.Second)
	for {
		rec = doPlayback(env.handler, http.MethodGet, fmt.Sprintf("/api/playback/%d/prepare-status?format=hls", ep.ID), "", loopbackAddr)
		if strings.Contains(rec.Body.String(), `"state":"done"`) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("hls prepare never done; last = %s", rec.Body.String())
		}
		time.Sleep(50 * time.Millisecond)
	}
	rec = doPlayback(env.handler, http.MethodDelete, fmt.Sprintf("/api/playback/%d/prepare?format=hls", ep.ID), "", loopbackAddr)
	if rec.Code != http.StatusOK {
		t.Fatalf("hls prepare delete = %d (%s), want 200", rec.Code, rec.Body.String())
	}
	// Final playlist carries ENDLIST.
	rec = doPlayback(env.handler, http.MethodGet, playlistPath, "", loopbackAddr)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "#EXT-X-ENDLIST") {
		t.Errorf("final playlist = %d (%s), want 200 with ENDLIST", rec.Code, rec.Body.String())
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

func TestHLSPlaybackStartOffsetBucket(t *testing.T) {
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
	if err := os.WriteFile(fakePath, []byte(fakeHLSAPIFFmpeg), 0o755); err != nil {
		t.Fatal(err)
	}
	clip := makeMediaClip(t, env.root)
	_, ep, _ := env.seedEpisodeFile(t, "downloaded")
	ctx := context.Background()
	if _, err := env.db.ExecContext(ctx, `UPDATE download_jobs SET dest_path=? WHERE episode_id=? AND status='complete'`, clip, ep.ID); err != nil {
		t.Fatal(err)
	}

	pollPlaylist := func(path string) *httptest.ResponseRecorder {
		t.Helper()
		deadline := time.Now().Add(15 * time.Second)
		for {
			rec := doPlayback(env.handler, http.MethodGet, path, "", loopbackAddr)
			if rec.Code == http.StatusOK {
				return rec
			}
			if time.Now().After(deadline) {
				t.Fatalf("playlist %s never servable; last = %d (%s)", path, rec.Code, rec.Body.String())
			}
			time.Sleep(50 * time.Millisecond)
		}
	}

	// Bucketed playlist: start=1800 serves from the @1800 cache entry.
	rec := pollPlaylist(fmt.Sprintf("/api/playback/%d/hls/index.m3u8?start=1800", ep.ID))
	if ct := rec.Header().Get("Content-Type"); ct != "application/vnd.apple.mpegurl" {
		t.Errorf("bucketed playlist Content-Type = %q, want application/vnd.apple.mpegurl", ct)
	}
	if !strings.Contains(rec.Body.String(), "seg-0000.m4s") {
		t.Errorf("bucketed playlist body = %q, want seg-0000", rec.Body.String())
	}
	// Segment/MAP URIs must carry the bucket: hls.js resolves them
	// relative to the playlist URL and drops its ?start= query.
	if !strings.Contains(rec.Body.String(), `URI="init.mp4?start=1800"`) {
		t.Errorf("bucketed playlist MAP not rewritten: %q", rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "seg-0000.m4s?start=1800") {
		t.Errorf("bucketed playlist segment URI not rewritten: %q", rec.Body.String())
	}
	hlsRoot := filepath.Join(env.root, "state", "stream-cache", "hls")
	matches, _ := filepath.Glob(filepath.Join(hlsRoot, "*@1800.hls"))
	if len(matches) != 1 {
		t.Fatalf("@1800.hls dirs = %v, want exactly 1", matches)
	}
	if _, err := os.Stat(filepath.Join(matches[0], "index.m3u8")); err != nil {
		t.Errorf("bucketed playlist file missing: %v", err)
	}

	// Segment route resolves the same bucketed dir.
	rec = doPlayback(env.handler, http.MethodGet, fmt.Sprintf("/api/playback/%d/hls/init.mp4?start=1800", ep.ID), "", loopbackAddr)
	if rec.Code != http.StatusOK || rec.Body.String() != "init-bytes" {
		t.Errorf("bucketed segment = %d (%q), want 200 init-bytes", rec.Code, rec.Body.String())
	}

	// Bucket 0 remains a distinct entry with its own playlist.
	rec = pollPlaylist(fmt.Sprintf("/api/playback/%d/hls/index.m3u8", ep.ID))
	if rec.Code != http.StatusOK {
		t.Fatalf("bucket-0 playlist = %d (%s)", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "?start=") || strings.Contains(rec.Body.String(), "?audio=") {
		t.Errorf("bucket-0 default-audio playlist rewritten unexpectedly (want byte-identical file): %q", rec.Body.String())
	}
	allMatches, _ := filepath.Glob(filepath.Join(hlsRoot, "*.hls"))
	if len(allMatches) != 2 {
		t.Errorf("HLS dirs = %v, want bucket-0 and @1800 coexisting", allMatches)
	}

	// prepare-status?format=hls&start=1800 reports the bucket entry.
	rec = doPlayback(env.handler, http.MethodGet, fmt.Sprintf("/api/playback/%d/prepare-status?format=hls&start=1800", ep.ID), "", loopbackAddr)
	if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), `"state":"idle"`) {
		t.Errorf("bucketed prepare-status = %d (%s), want 200 non-idle", rec.Code, rec.Body.String())
	}
}

// TestHLSPlaylistFFmpegMissing503HasNoNotReadyHeader pins the N1 fix
// boundary: a genuine 503 (ffmpeg unavailable) on the playlist route
// must NOT carry the not-ready marker, so requestLog keeps it at WARN.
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
	clip := makeMediaClip(t, env.root)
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

// TestSubtitleShiftUsesActualStartPTS: bucketed subtitle requests
// shift by the probed actual first-segment start (297.6), not the
// bucket (300) — a cue at 298-299s survives shifted to 0.4-1.4s
// (it would be dropped under bucket shifting), and the prepare
// response carries start_pts.
func TestSubtitleShiftUsesActualStartPTS(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fake ffmpeg/ffprobe are POSIX shell scripts")
	}
	ffmpegReal, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg not available")
	}
	ffprobeReal, err := exec.LookPath("ffprobe")
	if err != nil {
		t.Skip("ffprobe not available")
	}
	t.Parallel()

	var fakeFFmpeg, fakeFFprobe string
	env := newPlaybackEnv(t, playback.Options{}, streaming.Options{
		MaxBytes: 1 << 30,
		ToolOptions: streaming.ToolOptions{
			EnvLookup: func(k string) (string, bool) {
				switch k {
				case "CIRCLEFLIX_FFMPEG":
					if fakeFFmpeg != "" {
						return fakeFFmpeg, true
					}
				case "CIRCLEFLIX_FFPROBE":
					if fakeFFprobe != "" {
						return fakeFFprobe, true
					}
				}
				return "", false
			},
		},
	})
	// Fake ffmpeg: real binary for subtitle extraction (webvtt
	// args), segmenting stub otherwise.
	fakeFFmpeg = filepath.Join(env.root, "ffmpeg-fake")
	ffmpegScript := "#!/bin/sh\n" +
		"case \"$*\" in\n" +
		"  *webvtt*) exec '" + ffmpegReal + "' \"$@\" ;;\n" +
		"esac\n" +
		"for last; do :; done\n" +
		"hlsdir=$(dirname \"$last\")\n" +
		"printf 'init' > \"$hlsdir/init.mp4\"\n" +
		"printf 'seg' > \"$hlsdir/seg-0000.m4s\"\n" +
		"printf '#EXTM3U\\n#EXT-X-MAP:URI=\"init.mp4\"\\n#EXTINF:1.000000,\\nseg-0000.m4s\\n#EXT-X-ENDLIST\\n' > \"$hlsdir/index.m3u8\"\n"
	if err := os.WriteFile(fakeFFmpeg, []byte(ffmpegScript), 0o755); err != nil {
		t.Fatal(err)
	}
	// Fake ffprobe: canned start_time for PTS probes, real otherwise.
	fakeFFprobe = filepath.Join(env.root, "ffprobe-fake")
	ffprobeScript := "#!/bin/sh\n" +
		"case \"$*\" in\n" +
		"  *packet=pts_time*) printf '297.600000,K__\\n298.000000,___\\n'; exit 0 ;;\n" +
		"  *start_time*) printf '%s\\n' '{\"format\":{\"start_time\":\"297.600000\"}}'; exit 0 ;;\n" +
		"esac\n" +
		"exec '" + ffprobeReal + "' \"$@\"\n"
	if err := os.WriteFile(fakeFFprobe, []byte(ffprobeScript), 0o755); err != nil {
		t.Fatal(err)
	}

	// 310s clip with cues straddling the actual-start boundary.
	srtPath := filepath.Join(env.root, "subs.srt")
	if err := os.WriteFile(srtPath, []byte("1\n00:04:50,000 --> 00:04:55,000\nbefore cue\n\n2\n00:04:58,000 --> 00:04:59,000\nwindow cue\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	clip := filepath.Join(env.root, "long.mkv")
	gen := exec.Command(ffmpegReal, "-y",
		"-f", "lavfi", "-i", "testsrc2=duration=310:size=128x96:rate=10",
		"-f", "lavfi", "-i", "sine=frequency=440:duration=310",
		"-f", "srt", "-i", srtPath,
		"-map", "0:v", "-map", "1:a", "-map", "2:s",
		"-c:v", "libx264", "-preset", "ultrafast", "-c:a", "aac", "-c:s", "srt",
		clip)
	if out, err := gen.CombinedOutput(); err != nil {
		t.Skipf("long clip generation failed: %v\n%s", err, out)
	}
	_, ep, _ := env.seedEpisodeFile(t, "downloaded")
	ctx := context.Background()
	if _, err := env.db.ExecContext(ctx, `UPDATE download_jobs SET dest_path=? WHERE episode_id=? AND status='complete'`, clip, ep.ID); err != nil {
		t.Fatal(err)
	}

	// Start bucketed segmenting; prepare response carries start_pts.
	// (POST blocks briefly in StartHLSPrepare's probe wait.)
	rec := doPlayback(env.handler, http.MethodPost, fmt.Sprintf("/api/playback/%d/prepare?format=hls&start=300", ep.ID), "", loopbackAddr)
	if rec.Code != http.StatusOK {
		t.Fatalf("bucketed prepare = %d (%s)", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"start_pts":297.6`) {
		t.Errorf("prepare response = %s, want start_pts 297.6", rec.Body.String())
	}

	// Subtitles shifted by actual 297.6s: window cue survives at
	// 0.400-1.400; before cue (ends 295s) dropped.
	rec = doPlayback(env.handler, http.MethodGet, fmt.Sprintf("/api/playback/%d/subtitles/2.vtt?start=300", ep.ID), "", loopbackAddr)
	if rec.Code != http.StatusOK {
		t.Fatalf("subtitles = %d (%s)", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if !strings.Contains(body, "00:00:00.400 --> 00:00:01.400") || !strings.Contains(body, "window cue") {
		t.Errorf("shifted subtitles = %q, want window cue at 0.400-1.400 (actual-start shift, not bucket)", body)
	}
	if strings.Contains(body, "before cue") {
		t.Errorf("shifted subtitles = %q, want before cue dropped", body)
	}
}

// TestHLSPlaylistCarriesAudioAndBucket pins BL1/BL2: served playlist
// URIs carry the effective audio (and bucket) so hls.js relative
// segment requests resolve to the same rendition dir — including
// at bucket 0 with a non-default audio.
func TestHLSPlaylistCarriesAudioAndBucket(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fake ffmpeg is a POSIX shell script")
	}
	ffmpegReal, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg not available")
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
	if err := os.WriteFile(fakePath, []byte(fakeHLSAPIFFmpeg), 0o755); err != nil {
		t.Fatal(err)
	}
	// Two-audio clip: video 0, audio 1 (default), audio 2.
	clip := filepath.Join(env.root, "two-audio.mkv")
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
	pollPlaylist := func(path string) string {
		t.Helper()
		deadline := time.Now().Add(20 * time.Second)
		for {
			rec := doPlayback(env.handler, http.MethodGet, path, "", loopbackAddr)
			if rec.Code == http.StatusOK {
				return rec.Body.String()
			}
			if time.Now().After(deadline) {
				t.Fatalf("playlist %s never servable; last = %d (%s)", path, rec.Code, rec.Body.String())
			}
			time.Sleep(50 * time.Millisecond)
		}
	}

	// Multi-audio sources serve the rendition MASTER playlist: two
	// EXT-X-MEDIA lines (default on the first audio), rendition URIs
	// carrying ?start= when bucketed.
	body := pollPlaylist(fmt.Sprintf("/api/playback/%d/hls/index.m3u8?audio=2&start=1800", ep.ID))
	if !strings.Contains(body, `#EXT-X-MEDIA:TYPE=AUDIO,GROUP-ID="audio"`) ||
		!strings.Contains(body, `URI="r/a1/index.m3u8?start=1800"`) ||
		!strings.Contains(body, `URI="r/a2/index.m3u8?start=1800"`) ||
		!strings.Contains(body, "\nr/v/index.m3u8?start=1800") {
		t.Errorf("master playlist URIs not rewritten with start:\n%s", body)
	}
	if !strings.Contains(body, "DEFAULT=YES") {
		t.Errorf("master playlist missing DEFAULT=YES:\n%s", body)
	}

	// Bucket 0 master: no ?start= anywhere.
	body = pollPlaylist(fmt.Sprintf("/api/playback/%d/hls/index.m3u8?audio=2", ep.ID))
	if !strings.Contains(body, `URI="r/a2/index.m3u8"`) || strings.Contains(body, "?start=") {
		t.Errorf("bucket-0 master playlist URIs wrong:\n%s", body)
	}

	// Rendition playlist: segment URIs carry ?start=, resolve inside
	// the rendition subdir relative to the rendition URL.
	rbody := pollPlaylist(fmt.Sprintf("/api/playback/%d/hls/r/a2/index.m3u8?start=1800", ep.ID))
	if !strings.Contains(rbody, `URI="init.mp4?start=1800"`) ||
		!strings.Contains(rbody, "seg-0000.m4s?start=1800") {
		t.Errorf("rendition playlist URIs not rewritten with start:\n%s", rbody)
	}

	// Rendition segment route resolves the rendition subdir.
	rec := doPlayback(env.handler, http.MethodGet, fmt.Sprintf("/api/playback/%d/hls/r/a2/seg-0000.m4s?start=1800", ep.ID), "", loopbackAddr)
	if rec.Code != http.StatusOK || rec.Body.String() != "seg0-bytes" {
		t.Errorf("bucketed rendition segment = %d (%q), want 200 seg0-bytes", rec.Code, rec.Body.String())
	}

	// Video rendition segment + invalid rendition/file shapes 404.
	rec = doPlayback(env.handler, http.MethodGet, fmt.Sprintf("/api/playback/%d/hls/r/v/seg-0000.m4s?start=1800", ep.ID), "", loopbackAddr)
	if rec.Code != http.StatusOK || rec.Body.String() != "seg0-bytes" {
		t.Errorf("video rendition segment = %d (%q), want 200 seg0-bytes", rec.Code, rec.Body.String())
	}
	for _, p := range []string{
		fmt.Sprintf("/api/playback/%d/hls/r/a9/seg-0000.m4s", ep.ID),
		fmt.Sprintf("/api/playback/%d/hls/r/x/seg-0000.m4s", ep.ID),
		fmt.Sprintf("/api/playback/%d/hls/r/a2/evil.m4s", ep.ID),
	} {
		rec = doPlayback(env.handler, http.MethodGet, p, "", loopbackAddr)
		if rec.Code != http.StatusNotFound {
			t.Errorf("GET %s = %d, want 404", p, rec.Code)
		}
	}
}
