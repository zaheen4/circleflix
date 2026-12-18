package streaming

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeHLSIncrementalScript mimics ffmpeg event-mode flushing: init +
// first segment + playlist header/entry, a pause (live edge), another
// segment/entry, then ENDLIST and exit 0. Progress lines go to stderr.
const fakeHLSIncrementalScript = `#!/bin/sh
for last; do :; done
dir=$(dirname "$last")
printf 'init-bytes' > "$dir/init.mp4"
printf 'seg0-bytes' > "$dir/seg-0000.m4s"
printf '#EXTM3U\n#EXT-X-VERSION:7\n#EXT-X-TARGETDURATION:4\n#EXT-X-MEDIA-SEQUENCE:0\n#EXT-X-PLAYLIST-TYPE:EVENT\n#EXT-X-MAP:URI="init.mp4"\n#EXTINF:1.000000,\nseg-0000.m4s\n' > "$dir/index.m3u8"
printf 'out_time_ms=1000000\n' >&2
sleep 0.6
printf 'seg1-bytes' > "$dir/seg-0001.m4s"
printf '#EXTINF:1.000000,\nseg-0001.m4s\n' >> "$dir/index.m3u8"
printf 'out_time_ms=2000000\n' >&2
sleep 0.6
printf 'seg2-bytes' > "$dir/seg-0002.m4s"
printf '#EXTINF:1.000000,\nseg-0002.m4s\n#EXT-X-ENDLIST\n' >> "$dir/index.m3u8"
printf 'out_time_ms=3000000\nprogress=end\n' >&2
exit 0
`

func writeFakeHLS(t *testing.T, dir, name, script string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func waitForHLSState(t *testing.T, mgr *Manager, name, want string, timeout time.Duration) PrepareState {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		st := mgr.StatusForName(name)
		if st.State == want {
			return st
		}
		time.Sleep(20 * time.Millisecond)
	}
	st := mgr.StatusForName(name)
	t.Fatalf("state = %q, want %q (last %+v)", st.State, want, st)
	return st
}

// TestStartHLSPrepareIncrementalPlaylist pins the live-edge contract:
// while the (fake) encoder is still running, the playlist file is
// already servable (MAP + first segment, no ENDLIST), and the prepare
// settles to done with all segment files present after exit.
func TestStartHLSPrepareIncrementalPlaylist(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fake ffmpeg is a POSIX shell script")
	}
	t.Parallel()
	dir := t.TempDir()
	src := filepath.Join(dir, "src.mkv")
	if err := os.WriteFile(src, []byte("fake-media"), 0o644); err != nil {
		t.Fatal(err)
	}
	fake := writeFakeHLS(t, dir, "ffmpeg-fake", fakeHLSIncrementalScript)
	mgr := NewManager(Options{CacheDir: filepath.Join(dir, "cache"), MaxBytes: 1 << 30})
	defer mgr.Shutdown(context.Background())

	name, err := mgr.StartHLSPrepare(11, int64Ptr(1), src, fake, 3, 0)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(name, ".hls") {
		t.Errorf("HLS name = %q, want .hls suffix", name)
	}
	modNs, size := mustModSize(t, src)
	if mp4 := CacheName(11, int64Ptr(1), modNs, size); name == mp4 {
		t.Errorf("HLS name collides with mp4 cache name %q", mp4)
	}
	_, hlsDir, err := mgr.HLSLayout(11, int64Ptr(1), src, 0)
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(mgr.CacheDir, "hls", name); hlsDir != want {
		t.Errorf("HLS dir = %q, want %q", hlsDir, want)
	}

	// While running: playlist servable with MAP + first segment.
	playlist := filepath.Join(hlsDir, "index.m3u8")
	deadline := time.Now().Add(10 * time.Second)
	var content []byte
	for time.Now().Before(deadline) {
		content, err = os.ReadFile(playlist)
		if err == nil && strings.Contains(string(content), "seg-0000.m4s") {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err != nil {
		t.Fatalf("playlist not readable while running: %v", err)
	}
	body := string(content)
	if !strings.Contains(body, `#EXT-X-MAP:URI="init.mp4"`) {
		t.Errorf("mid-run playlist missing EXT-X-MAP:\n%s", body)
	}
	if strings.Contains(body, "#EXT-X-ENDLIST") {
		t.Errorf("mid-run playlist unexpectedly finalized:\n%s", body)
	}
	if _, err := os.Stat(filepath.Join(hlsDir, "init.mp4")); err != nil {
		t.Errorf("init.mp4 missing mid-run: %v", err)
	}
	if _, err := os.Stat(filepath.Join(hlsDir, "seg-0000.m4s")); err != nil {
		t.Errorf("seg-0000.m4s missing mid-run: %v", err)
	}

	st := waitForHLSState(t, mgr, name, "done", 10*time.Second)
	if st.Percent == nil || *st.Percent != 100 {
		t.Errorf("done state percent = %v, want 100", st.Percent)
	}
	finalContent, err := os.ReadFile(playlist)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(finalContent), "#EXT-X-ENDLIST") {
		t.Errorf("final playlist missing ENDLIST:\n%s", finalContent)
	}
	for _, seg := range []string{"seg-0000.m4s", "seg-0001.m4s", "seg-0002.m4s"} {
		if _, err := os.Stat(filepath.Join(hlsDir, seg)); err != nil {
			t.Errorf("%s missing after exit: %v", seg, err)
		}
	}

	// Fast path: restarting a completed HLS prepare is a done no-op.
	again, err := mgr.StartHLSPrepare(11, int64Ptr(1), src, fake, 3, 0)
	if err != nil || again != name {
		t.Errorf("restart completed = %q, %v; want %q", again, err, name)
	}
	if st := mgr.StatusForName(again); st.State != "done" {
		t.Errorf("after fast-path restart state = %+v, want done", st)
	}
}

func mustModSize(t *testing.T, path string) (int64, int64) {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return info.ModTime().UnixNano(), info.Size()
}

// TestStartHLSPrepareBoundsConcurrency pins that HLS prepares share
// the existing prepare semaphore: with 4 HLS prepares queued and a
// 300ms fake encoder, at most maxConcurrentPrepares segment at once
// (asserted from the fake's start log), and all four complete.
func TestStartHLSPrepareBoundsConcurrency(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fake ffmpeg is a POSIX shell script")
	}
	dir := t.TempDir()
	work := filepath.Join(dir, "fakeff")
	if err := os.MkdirAll(filepath.Join(work, "active"), 0o755); err != nil {
		t.Fatal(err)
	}
	script := "#!/bin/sh\n" +
		"for last; do :; done\n" +
		"hlsdir=$(dirname \"$last\")\n" +
		"printf 'init' > \"$hlsdir/init.mp4\"\n" +
		"printf 'seg' > \"$hlsdir/seg-0000.m4s\"\n" +
		"printf '#EXTM3U\\n#EXT-X-VERSION:7\\n#EXT-X-MAP:URI=\"init.mp4\"\\n#EXTINF:1.000000,\\nseg-0000.m4s\\n' > \"$hlsdir/index.m3u8\"\n" +
		"touch \"" + work + "/active/$$\"\n" +
		"ls \"" + work + "/active\" | wc -l >> \"" + work + "/log\"\n" +
		"sleep 0.3\n" +
		"printf '#EXT-X-ENDLIST\\n' >> \"$hlsdir/index.m3u8\"\n" +
		"rm -f \"" + work + "/active/$$\"\n"
	fake := writeFakeHLS(t, dir, "ffmpeg-fake", script)

	mgr := NewManager(Options{CacheDir: filepath.Join(dir, "cache"), MaxBytes: 1 << 30})
	defer mgr.Shutdown(context.Background())
	names := make([]string, 0, 4)
	for i := 1; i <= 4; i++ {
		src := filepath.Join(dir, fmt.Sprintf("src%d.bin", i))
		if err := os.WriteFile(src, []byte(strings.Repeat("v", i)), 0o644); err != nil {
			t.Fatal(err)
		}
		name, err := mgr.StartHLSPrepare(int64(i), nil, src, fake, 100, 0)
		if err != nil {
			t.Fatal(err)
		}
		names = append(names, name)
	}
	for _, name := range names {
		waitForHLSState(t, mgr, name, "done", 10*time.Second)
	}

	logData, err := os.ReadFile(filepath.Join(work, "log"))
	if err != nil {
		t.Fatal(err)
	}
	maxSeen := 0
	for _, line := range strings.Split(strings.TrimSpace(string(logData)), "\n") {
		var n int
		if _, err := fmt.Sscan(line, &n); err == nil && n > maxSeen {
			maxSeen = n
		}
	}
	if maxSeen > maxConcurrentPrepares {
		t.Errorf("max concurrent HLS encodes = %d, want <= %d (prepareSem bound)", maxSeen, maxConcurrentPrepares)
	}
	if maxSeen < 2 {
		t.Errorf("max concurrent HLS encodes = %d, want >= 2 (pool should overlap)", maxSeen)
	}
}

func probeAudioChannels(t *testing.T, ffprobe, path string) int {
	t.Helper()
	out, err := exec.Command(ffprobe, "-v", "error", "-select_streams", "a:0",
		"-show_entries", "stream=channels", "-of", "csv=p=0", path).Output()
	if err != nil {
		t.Fatalf("ffprobe channels %s: %v", path, err)
	}
	ch, err := strconv.Atoi(strings.TrimSpace(string(out)))
	if err != nil {
		t.Fatalf("parse channels %q for %s: %v", out, path, err)
	}
	return ch
}

// TestStartHLSPrepareDownmixesMultichannelAudioToStereo is the B-4
// regression: Chromium MSE rejects 6-channel 5.1(side) AAC in fMP4
// HLS, so segmentLocked must downmix to stereo (-ac 2) while the
// MP4 remux path keeps the source channel layout. Real ffmpeg on a
// generated 6-channel fixture; output must probe at 2 channels.
func TestStartHLSPrepareDownmixesMultichannelAudioToStereo(t *testing.T) {
	t.Parallel()
	ffmpeg, ffprobe := requireFFmpeg(t)
	dir := t.TempDir()
	src := filepath.Join(dir, "six.mkv")
	runCmd(t, ffmpeg, "-y",
		"-f", "lavfi", "-i", "testsrc2=duration=3:size=128x96:rate=10",
		"-f", "lavfi", "-i", "sine=frequency=440:duration=3",
		"-map", "0:v", "-map", "1:a",
		"-c:v", "libx264", "-c:a", "pcm_s16le", "-ac", "6",
		src)
	if ch := probeAudioChannels(t, ffprobe, src); ch <= 2 {
		t.Fatalf("fixture audio channels = %d, want > 2 (test would not exercise downmix)", ch)
	}

	mgr := NewManager(Options{CacheDir: filepath.Join(dir, "cache"), MaxBytes: 1 << 30})
	defer mgr.Shutdown(context.Background())
	name, err := mgr.StartHLSPrepare(21, int64Ptr(1), src, ffmpeg, 3, 0)
	if err != nil {
		t.Fatal(err)
	}
	waitForHLSState(t, mgr, name, "done", 15*time.Second)

	_, hlsDir, err := mgr.HLSLayout(21, int64Ptr(1), src, 0)
	if err != nil {
		t.Fatal(err)
	}
	playlistPath := filepath.Join(hlsDir, "index.m3u8")
	content, err := os.ReadFile(playlistPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(content), "#EXT-X-ENDLIST") {
		t.Errorf("final playlist missing ENDLIST:\n%s", content)
	}
	if ch := probeAudioChannels(t, ffprobe, playlistPath); ch != 2 {
		t.Errorf("HLS output audio channels = %d, want 2 (stereo downmix)", ch)
	}
}

// writeFakeHLSCapturing builds a fake ffmpeg that logs its argv (one
// invocation per line) to <dir>/argv.log and immediately finalizes a
// minimal playlist in the output dir (last argv element's dirname).
func writeFakeHLSCapturing(t *testing.T, dir string) string {
	t.Helper()
	script := "#!/bin/sh\n" +
		"printf '%s ' \"$@\" >> '" + dir + "/argv.log'\n" +
		"printf '\\n' >> '" + dir + "/argv.log'\n" +
		"for last; do :; done\n" +
		"hlsdir=$(dirname \"$last\")\n" +
		"printf 'init' > \"$hlsdir/init.mp4\"\n" +
		"printf 'seg' > \"$hlsdir/seg-0000.m4s\"\n" +
		"printf '#EXTM3U\\n#EXT-X-VERSION:7\\n#EXT-X-MAP:URI=\"init.mp4\"\\n#EXTINF:1.000000,\\nseg-0000.m4s\\n#EXT-X-ENDLIST\\n' > \"$hlsdir/index.m3u8\"\n"
	return writeFakeHLS(t, dir, "ffmpeg-capture", script)
}

func argvFieldAfter(fields []string, tok string) (string, int) {
	for i, f := range fields {
		if f == tok {
			if i+1 < len(fields) {
				return fields[i+1], i
			}
			return "", i
		}
	}
	return "", -1
}

// TestStartHLSPrepareBucketArgvAndName pins seek-window naming and
// argv: a raw start of 1799 quantises to bucket 1500 ("@1500" in the
// name/dir), argv carries "-ss 1500" before "-i" and no
// "-output_ts_offset" (window-relative timeline; frontend owns
// absolute-time mapping); bucket 0 keeps today's name with neither
// flag.
func TestStartHLSPrepareBucketArgvAndName(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fake ffmpeg is a POSIX shell script")
	}
	t.Parallel()
	dir := t.TempDir()
	src := filepath.Join(dir, "src.mkv")
	if err := os.WriteFile(src, []byte("fake-media"), 0o644); err != nil {
		t.Fatal(err)
	}
	fake := writeFakeHLSCapturing(t, dir)
	mgr := NewManager(Options{CacheDir: filepath.Join(dir, "cache"), MaxBytes: 1 << 30})
	defer mgr.Shutdown(context.Background())

	name, err := mgr.StartHLSPrepare(31, int64Ptr(1), src, fake, 2000, 1799)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(name, "@1500.hls") {
		t.Errorf("bucketed name = %q, want @1500.hls suffix (1799 floored to 1500)", name)
	}
	waitForHLSState(t, mgr, name, "done", 10*time.Second)

	name0, err := mgr.StartHLSPrepare(32, int64Ptr(1), src, fake, 2000, 0)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(name0, "@") || !strings.HasSuffix(name0, ".hls") {
		t.Errorf("bucket-0 name = %q, want plain .hls with no @bucket", name0)
	}
	waitForHLSState(t, mgr, name0, "done", 10*time.Second)

	logData, err := os.ReadFile(filepath.Join(dir, "argv.log"))
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(logData)), "\n")
	if len(lines) != 2 {
		t.Fatalf("argv log lines = %d, want 2 invocations:\n%s", len(lines), logData)
	}
	bucketed := strings.Fields(lines[0])
	ssVal, ssIdx := argvFieldAfter(bucketed, "-ss")
	if ssVal != "1500" {
		t.Errorf("bucketed argv -ss value = %q, want 1500 (argv=%v)", ssVal, bucketed)
	}
	if _, iIdx := argvFieldAfter(bucketed, "-i"); ssIdx < 0 || iIdx < 0 || ssIdx > iIdx {
		t.Errorf("-ss must precede -i (ssIdx=%d iIdx=%d argv=%v)", ssIdx, iIdx, bucketed)
	}
	if _, idx := argvFieldAfter(bucketed, "-output_ts_offset"); idx >= 0 {
		t.Errorf("bucketed argv unexpectedly has -output_ts_offset (window-relative timeline; argv=%v)", bucketed)
	}
	plain := strings.Fields(lines[1])
	if _, idx := argvFieldAfter(plain, "-ss"); idx >= 0 {
		t.Errorf("bucket-0 argv unexpectedly has -ss (argv=%v)", plain)
	}
	if _, idx := argvFieldAfter(plain, "-output_ts_offset"); idx >= 0 {
		t.Errorf("bucket-0 argv unexpectedly has -output_ts_offset (argv=%v)", plain)
	}
}

// TestStartHLSPrepareBucketsCoexist pins that bucket 0 and a seek
// bucket of the same episode/audio/source are independent entries:
// starting (and finishing) the bucketed entry must not evict the
// bucket-0 dir or its state.
func TestStartHLSPrepareBucketsCoexist(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fake ffmpeg is a POSIX shell script")
	}
	t.Parallel()
	dir := t.TempDir()
	src := filepath.Join(dir, "src.mkv")
	if err := os.WriteFile(src, []byte("fake-media"), 0o644); err != nil {
		t.Fatal(err)
	}
	fake := writeFakeHLSCapturing(t, dir)
	mgr := NewManager(Options{CacheDir: filepath.Join(dir, "cache"), MaxBytes: 1 << 30})
	defer mgr.Shutdown(context.Background())

	name0, err := mgr.StartHLSPrepare(41, int64Ptr(1), src, fake, 2000, 0)
	if err != nil {
		t.Fatal(err)
	}
	waitForHLSState(t, mgr, name0, "done", 10*time.Second)
	_, dir0, err := mgr.HLSLayout(41, int64Ptr(1), src, 0)
	if err != nil {
		t.Fatal(err)
	}

	nameB, err := mgr.StartHLSPrepare(41, int64Ptr(1), src, fake, 2000, 1800)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(nameB, "@1800.hls") {
		t.Errorf("bucketed name = %q, want @1800.hls", nameB)
	}
	waitForHLSState(t, mgr, nameB, "done", 10*time.Second)
	_, dirB, err := mgr.HLSLayout(41, int64Ptr(1), src, 1800)
	if err != nil {
		t.Fatal(err)
	}
	if dirB == dir0 {
		t.Fatalf("bucket dirs collide at %q", dirB)
	}
	for _, d := range []string{dir0, dirB} {
		if _, err := os.Stat(filepath.Join(d, "index.m3u8")); err != nil {
			t.Errorf("playlist missing in %s: %v (buckets must coexist)", d, err)
		}
	}
	if st := mgr.StatusForName(name0); st.State != "done" {
		t.Errorf("bucket-0 state after bucketed run = %+v, want done", st)
	}
	if st := mgr.StatusForName(nameB); st.State != "done" {
		t.Errorf("bucketed state = %+v, want done", st)
	}
}

func TestShiftWebVTT(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		offset int64
		in     string
		want   string
	}{
		{
			name:   "identity at zero offset",
			offset: 0,
			in:     "WEBVTT\n\n00:00:01.000 --> 00:00:03.000\nhello\n",
			want:   "WEBVTT\n\n00:00:01.000 --> 00:00:03.000\nhello\n",
		},
		{
			name:   "drop before, clamp straddle, shift after",
			offset: 1800000,
			in: "WEBVTT\n\n" +
				"00:00:01.000 --> 00:00:03.000\nearly cue\n\n" +
				"00:29:30.000 --> 00:31:00.000\nstraddle cue\n\n" +
				"cue-3\n00:31:05.500 --> 00:31:07.250\nafter cue\n",
			want: "WEBVTT\n\n" +
				"00:00:00.000 --> 00:01:00.000\nstraddle cue\n\n" +
				"cue-3\n00:01:05.500 --> 00:01:07.250\nafter cue\n",
		},
		{
			name:   "settings suffix preserved",
			offset: 1800000,
			in:     "WEBVTT\n\n00:31:05.500 --> 00:31:07.250 align:start position:0%\nstyled\n",
			want:   "WEBVTT\n\n00:01:05.500 --> 00:01:07.250 align:start position:0%\nstyled\n",
		},
		{
			name:   "cue ending exactly at offset dropped",
			offset: 1800000,
			in:     "WEBVTT\n\n00:29:58.000 --> 00:30:00.000\ngone\n\n00:30:00.000 --> 00:30:02.000\nkept at zero\n",
			want:   "WEBVTT\n\n00:00:00.000 --> 00:00:02.000\nkept at zero\n",
		},
		{
			name:   "header and NOTE preserved",
			offset: 60000,
			in:     "WEBVTT - Title\n\nNOTE\nmulti line note\n\n00:01:05.500 --> 00:01:07.250\nafter\n",
			want:   "WEBVTT - Title\n\nNOTE\nmulti line note\n\n00:00:05.500 --> 00:00:07.250\nafter\n",
		},
		{
			name:   "multi-line payload preserved",
			offset: 1800000,
			in:     "WEBVTT\n\n00:31:05.500 --> 00:31:07.250\nline one\nline two\n",
			want:   "WEBVTT\n\n00:01:05.500 --> 00:01:07.250\nline one\nline two\n",
		},
		{
			name:   "fractional actual-start offset",
			offset: 1797600,
			in: "WEBVTT\n\n" +
				"00:00:01.000 --> 00:00:03.000\nearly cue\n\n" +
				"00:29:55.000 --> 00:30:05.000\nstraddle cue\n\n" +
				"00:30:05.000 --> 00:30:07.400\nafter cue\n",
			want: "WEBVTT\n\n" +
				"00:00:00.000 --> 00:00:07.400\nstraddle cue\n\n" +
				"00:00:07.400 --> 00:00:09.800\nafter cue\n",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := string(ShiftWebVTT([]byte(tc.in), tc.offset))
			if got != tc.want {
				t.Errorf("ShiftWebVTT(offset=%d)\n got: %q\nwant: %q", tc.offset, got, tc.want)
			}
		})
	}
}

func TestRewriteHLSPlaylist(t *testing.T) {
	t.Parallel()
	const sample = "#EXTM3U\n" +
		"#EXT-X-VERSION:7\n" +
		"#EXT-X-TARGETDURATION:4\n" +
		"#EXT-X-MEDIA-SEQUENCE:0\n" +
		"#EXT-X-PLAYLIST-TYPE:EVENT\n" +
		`#EXT-X-MAP:URI="init.mp4"` + "\n" +
		"#EXTINF:1.000000,\n" +
		"seg-0000.m4s\n" +
		"#EXTINF:2.500000,\n" +
		"seg-0001.m4s\n" +
		"#EXT-X-ENDLIST\n"
	cases := []struct {
		name   string
		audio  *int64
		bucket int64
		in     string
		want   string
	}{
		{
			name:   "bucket 0 identity",
			bucket: 0,
			in:     sample,
			want:   sample,
		},
		{
			name:   "negative bucket identity",
			bucket: -300,
			in:     sample,
			want:   sample,
		},
		{
			name:   "map and segments rewritten, rest untouched",
			bucket: 1800,
			in:     sample,
			want: "#EXTM3U\n" +
				"#EXT-X-VERSION:7\n" +
				"#EXT-X-TARGETDURATION:4\n" +
				"#EXT-X-MEDIA-SEQUENCE:0\n" +
				"#EXT-X-PLAYLIST-TYPE:EVENT\n" +
				`#EXT-X-MAP:URI="init.mp4?start=1800"` + "\n" +
				"#EXTINF:1.000000,\n" +
				"seg-0000.m4s?start=1800\n" +
				"#EXTINF:2.500000,\n" +
				"seg-0001.m4s?start=1800\n" +
				"#EXT-X-ENDLIST\n",
		},
		{
			name:   "audio only at bucket 0",
			audio:  int64Ptr(2),
			bucket: 0,
			in:     sample,
			want: "#EXTM3U\n" +
				"#EXT-X-VERSION:7\n" +
				"#EXT-X-TARGETDURATION:4\n" +
				"#EXT-X-MEDIA-SEQUENCE:0\n" +
				"#EXT-X-PLAYLIST-TYPE:EVENT\n" +
				`#EXT-X-MAP:URI="init.mp4?audio=2"` + "\n" +
				"#EXTINF:1.000000,\n" +
				"seg-0000.m4s?audio=2\n" +
				"#EXTINF:2.500000,\n" +
				"seg-0001.m4s?audio=2\n" +
				"#EXT-X-ENDLIST\n",
		},
		{
			name:   "audio and bucket in stable order",
			audio:  int64Ptr(2),
			bucket: 1800,
			in:     sample,
			want: "#EXTM3U\n" +
				"#EXT-X-VERSION:7\n" +
				"#EXT-X-TARGETDURATION:4\n" +
				"#EXT-X-MEDIA-SEQUENCE:0\n" +
				"#EXT-X-PLAYLIST-TYPE:EVENT\n" +
				`#EXT-X-MAP:URI="init.mp4?audio=2&start=1800"` + "\n" +
				"#EXTINF:1.000000,\n" +
				"seg-0000.m4s?audio=2&start=1800\n" +
				"#EXTINF:2.500000,\n" +
				"seg-0001.m4s?audio=2&start=1800\n" +
				"#EXT-X-ENDLIST\n",
		},
		{
			name:   "no trailing newline preserved",
			bucket: 300,
			in:     "#EXTM3U\nseg-0000.m4s",
			want:   "#EXTM3U\nseg-0000.m4s?start=300",
		},
		{
			name:   "CRLF line endings preserved",
			bucket: 300,
			in:     "#EXTM3U\r\n#EXT-X-MAP:URI=\"init.mp4\"\r\nseg-0000.m4s\r\n",
			want:   "#EXTM3U\r\n#EXT-X-MAP:URI=\"init.mp4?start=300\"\r\nseg-0000.m4s?start=300\r\n",
		},
		{
			name:   "empty input",
			bucket: 1800,
			in:     "",
			want:   "",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := string(RewriteHLSPlaylist([]byte(tc.in), tc.audio, tc.bucket))
			if got != tc.want {
				t.Errorf("RewriteHLSPlaylist(audio=%v,bucket=%d)\n got: %q\nwant: %q", tc.audio, tc.bucket, got, tc.want)
			}
		})
	}
}

// TestStartHLSPrepareConcurrentClaimIsAtomic pins M3: 8 concurrent
// StartHLSPrepare calls for the same episode/audio claim exactly one
// task — one ffmpeg invocation, one registration, one coherent
// segment dir — and every caller returns the same name.
func TestStartHLSPrepareConcurrentClaimIsAtomic(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fake ffmpeg is a POSIX shell script")
	}
	dir := t.TempDir()
	src := filepath.Join(dir, "src.mkv")
	if err := os.WriteFile(src, []byte("fake-media"), 0o644); err != nil {
		t.Fatal(err)
	}
	script := "#!/bin/sh\n" +
		"printf 'invoke\\n' >> '" + dir + "/invocations.log'\n" +
		"for last; do :; done\n" +
		"hlsdir=$(dirname \"$last\")\n" +
		"sleep 0.5\n" +
		"printf 'init' > \"$hlsdir/init.mp4\"\n" +
		"printf 'seg' > \"$hlsdir/seg-0000.m4s\"\n" +
		"printf '#EXTM3U\\n#EXT-X-VERSION:7\\n#EXT-X-MAP:URI=\"init.mp4\"\\n#EXTINF:1.000000,\\nseg-0000.m4s\\n#EXT-X-ENDLIST\\n' > \"$hlsdir/index.m3u8\"\n"
	fake := writeFakeHLS(t, dir, "ffmpeg-concurrent", script)

	mgr := NewManager(Options{CacheDir: filepath.Join(dir, "cache"), MaxBytes: 1 << 30})
	defer mgr.Shutdown(context.Background())

	const callers = 8
	names := make([]string, callers)
	errs := make([]error, callers)
	var wg sync.WaitGroup
	for i := 0; i < callers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			names[i], errs[i] = mgr.StartHLSPrepare(51, int64Ptr(1), src, fake, 100, 0)
		}(i)
	}
	// While the single task runs (fake sleeps 0.5s), exactly one
	// registration must exist.
	time.Sleep(150 * time.Millisecond)
	mgr.mu.Lock()
	registered := len(mgr.prepares)
	mgr.mu.Unlock()
	if registered != 1 {
		t.Errorf("registrations during run = %d, want exactly 1", registered)
	}
	wg.Wait()
	for i := range errs {
		if errs[i] != nil {
			t.Fatalf("caller %d: %v", i, errs[i])
		}
		if names[i] != names[0] {
			t.Errorf("caller %d name = %q, want shared %q", i, names[i], names[0])
		}
	}
	waitForHLSState(t, mgr, names[0], "done", 10*time.Second)

	logData, err := os.ReadFile(filepath.Join(dir, "invocations.log"))
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Count(strings.TrimSpace(string(logData)), "invoke"); got != 1 {
		t.Errorf("ffmpeg invocations = %d, want exactly 1 (log: %q)", got, logData)
	}
	_, hlsDir, err := mgr.HLSLayout(51, int64Ptr(1), src, 0)
	if err != nil {
		t.Fatal(err)
	}
	content, err := os.ReadFile(filepath.Join(hlsDir, "index.m3u8"))
	if err != nil {
		t.Fatalf("coherent playlist missing: %v", err)
	}
	if !strings.Contains(string(content), "#EXT-X-ENDLIST") || !strings.Contains(string(content), "seg-0000.m4s") {
		t.Errorf("playlist incoherent after concurrent claim:\n%s", content)
	}
	if _, err := os.Stat(filepath.Join(hlsDir, "seg-0000.m4s")); err != nil {
		t.Errorf("segment missing after concurrent claim: %v", err)
	}
}

// TestStartPrepareConcurrentClaimIsAtomic covers the same claim path
// for the MP4 remux prepare (remuxLocked argv unchanged).
func TestStartPrepareConcurrentClaimIsAtomic(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fake ffmpeg is a POSIX shell script")
	}
	dir := t.TempDir()
	src := filepath.Join(dir, "src.mkv")
	if err := os.WriteFile(src, []byte("fake-media"), 0o644); err != nil {
		t.Fatal(err)
	}
	script := "#!/bin/sh\n" +
		"printf 'invoke\\n' >> '" + dir + "/invocations.log'\n" +
		"sleep 0.4\n" +
		"for last; do :; done\n" +
		"printf 'remuxed' > \"$last\"\n"
	fake := writeFakeHLS(t, dir, "ffmpeg-concurrent-remux", script)

	mgr := NewManager(Options{CacheDir: filepath.Join(dir, "cache"), MaxBytes: 1 << 30})
	defer mgr.Shutdown(context.Background())

	const callers = 8
	names := make([]string, callers)
	errs := make([]error, callers)
	var wg sync.WaitGroup
	for i := 0; i < callers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			names[i], errs[i] = mgr.StartPrepare(52, int64Ptr(1), src, fake, 100)
		}(i)
	}
	time.Sleep(150 * time.Millisecond)
	mgr.mu.Lock()
	registered := len(mgr.prepares)
	mgr.mu.Unlock()
	if registered != 1 {
		t.Errorf("remux registrations during run = %d, want exactly 1", registered)
	}
	wg.Wait()
	for i := range errs {
		if errs[i] != nil {
			t.Fatalf("caller %d: %v", i, errs[i])
		}
		if names[i] != names[0] {
			t.Errorf("caller %d name = %q, want shared %q", i, names[i], names[0])
		}
	}
	st := waitForHLSState(t, mgr, names[0], "done", 10*time.Second)
	if st.State != "done" {
		t.Errorf("remux state = %+v, want done", st)
	}
	logData, err := os.ReadFile(filepath.Join(dir, "invocations.log"))
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Count(strings.TrimSpace(string(logData)), "invoke"); got != 1 {
		t.Errorf("remux ffmpeg invocations = %d, want exactly 1 (log: %q)", got, logData)
	}
	if _, err := os.Stat(filepath.Join(mgr.CacheDir, names[0])); err != nil {
		t.Errorf("remux output missing: %v", err)
	}
}

// TestStartHLSPrepareCachesActualStartPTS: with a stub ffprobe
// returning packet CSV with a keyframe at 1797.6, StartHLSPrepare's
// synchronous source probe stamps StartPTS and later status reads
// hit the cache (one probe invocation total).
func TestStartHLSPrepareCachesActualStartPTS(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fake ffmpeg/ffprobe are POSIX shell scripts")
	}
	t.Parallel()
	dir := t.TempDir()
	src := filepath.Join(dir, "src.mkv")
	if err := os.WriteFile(src, []byte("fake-media"), 0o644); err != nil {
		t.Fatal(err)
	}
	fakeFFmpeg := writeFakeHLS(t, dir, "ffmpeg-fake", "#!/bin/sh\n"+
		"for last; do :; done\n"+
		"hlsdir=$(dirname \"$last\")\n"+
		"printf 'init' > \"$hlsdir/init.mp4\"\n"+
		"printf 'seg' > \"$hlsdir/seg-0000.m4s\"\n"+
		"printf '#EXTM3U\\n#EXT-X-MAP:URI=\"init.mp4\"\\n#EXTINF:1.000000,\\nseg-0000.m4s\\n#EXT-X-ENDLIST\\n' > \"$hlsdir/index.m3u8\"\n")
	probeLog := filepath.Join(dir, "ffprobe.log")
	fakeFFprobe := writeFakeHLS(t, dir, "ffprobe-fake", "#!/bin/sh\n"+
		"printf 'probe\\n' >> '"+probeLog+"'\n"+
		"printf '1790.000000,K__\\n1797.600000,K__\\n1805.000000,___\\n'\n")

	mgr := NewManager(Options{
		CacheDir: filepath.Join(dir, "cache"), MaxBytes: 1 << 30,
		ToolOptions: ToolOptions{
			EnvLookup: func(k string) (string, bool) {
				if k == "CIRCLEFLIX_FFPROBE" {
					return fakeFFprobe, true
				}
				return "", false
			},
		},
	})
	defer mgr.Shutdown(context.Background())

	name, err := mgr.StartHLSPrepare(81, int64Ptr(1), src, fakeFFmpeg, 2000, 1800)
	if err != nil {
		t.Fatal(err)
	}
	st := mgr.StatusForName(name)
	if st.StartPTS == nil || *st.StartPTS != 1797.6 {
		t.Fatalf("state StartPTS = %v, want 1797.6 (state %+v)", st.StartPTS, st)
	}
	// Cached: a second lookup (via StartPTSFor) must not re-probe.
	pts, ok := mgr.StartPTSFor(81, int64Ptr(1), src, 1800)
	if !ok || pts != 1797.6 {
		t.Fatalf("StartPTSFor = %v,%v, want 1797.6,true", pts, ok)
	}
	logData, err := os.ReadFile(probeLog)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Count(strings.TrimSpace(string(logData)), "probe"); got != 1 {
		t.Errorf("ffprobe invocations = %d, want exactly 1 (cached)", got)
	}
}

// TestActualStartPTSStubbedFFprobe pins source-keyframe probing:
// largest K-flag packet at-or-before the bucket wins, a miss in the
// 120s window widens once to 600s, total miss is not-ok, and results
// cache per name (no re-probe).
func TestActualStartPTSStubbedFFprobe(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fake ffprobe is a POSIX shell script")
	}
	dir := t.TempDir()
	src := filepath.Join(dir, "src.mkv")
	if err := os.WriteFile(src, []byte("fake-media"), 0o644); err != nil {
		t.Fatal(err)
	}
	run := func(t *testing.T, scriptBody string) (*Manager, string, string) {
		t.Helper()
		sub := t.TempDir()
		logPath := filepath.Join(sub, "probe.log")
		script := "#!/bin/sh\nprintf 'probe\\n' >> '" + logPath + "'\n" + scriptBody
		stub := writeFakeHLS(t, sub, "ffprobe-stub", script)
		mgr := NewManager(Options{CacheDir: filepath.Join(sub, "cache"), MaxBytes: 1 << 30})
		t.Cleanup(func() { mgr.Shutdown(context.Background()) })
		return mgr, stub, logPath
	}

	// Widen: first window [1680,1801] has no keyframe, widened
	// [1200,1801] finds 1797.6.
	mgr, stub, logPath := run(t, "case \"$*\" in\n"+
		"  *1680%1801*) printf '1790.000000,___\\n' ;;\n"+
		"  *1200%1801*) printf '1797.600000,K__\\n1805.000000,K__\\n' ;;\n"+
		"  *) printf '1797.600000,K__\\n' ;;\n"+
		"esac\n")
	pts, ok := mgr.actualStartPTS("widen-hls", src, 1800, stub)
	if !ok || pts != 1797.6 {
		t.Fatalf("widened probe = %v,%v, want 1797.6,true", pts, ok)
	}
	if pts2, ok2 := mgr.actualStartPTS("widen-hls", src, 1800, stub); !ok2 || pts2 != 1797.6 {
		t.Fatalf("cached probe = %v,%v, want 1797.6,true", pts2, ok2)
	}
	logData, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Count(strings.TrimSpace(string(logData)), "probe"); got != 2 {
		t.Errorf("probe invocations = %d, want 2 (first + widen, then cached)", got)
	}

	// Total miss: no keyframes in either window.
	mgr2, stub2, _ := run(t, "printf '100.000000,___\\n200.000000,___\\n'\n")
	if pts, ok := mgr2.actualStartPTS("miss-hls", src, 1800, stub2); ok {
		t.Errorf("total-miss probe = %v,true, want not-ok", pts)
	}
}

// TestActualStartPTSRealFFmpeg: -g 107 @10fps GOP is 10.7s, so the
// keyframe at-or-before bucket 20 is at 10.7.
func TestActualStartPTSRealFFmpeg(t *testing.T) {
	t.Parallel()
	ffmpeg, ffprobe := requireFFmpeg(t)
	dir := t.TempDir()
	src := filepath.Join(dir, "clip.mkv")
	runCmd(t, ffmpeg, "-y",
		"-f", "lavfi", "-i", "testsrc2=duration=30:size=128x96:rate=10",
		"-f", "lavfi", "-i", "sine=frequency=440:duration=30",
		"-map", "0:v", "-map", "1:a",
		"-c:v", "libx264", "-preset", "ultrafast", "-g", "107", "-c:a", "aac",
		src)
	mgr := NewManager(Options{CacheDir: filepath.Join(dir, "cache"), MaxBytes: 1 << 30})
	defer mgr.Shutdown(context.Background())
	pts, ok := mgr.actualStartPTS("real-hls", src, 20, ffprobe)
	if !ok {
		t.Fatal("real probe returned not-ok")
	}
	if pts < 10.55 || pts > 10.85 {
		t.Errorf("actualStartPTS(bucket=20) = %v, want 10.7 ±0.15", pts)
	}
	// Bucket 0: first keyframe at ~0.
	pts0, ok := mgr.actualStartPTS("real-hls0", src, 0, ffprobe)
	if !ok || pts0 < 0 || pts0 > 0.15 {
		t.Errorf("actualStartPTS(bucket=0) = %v,%v, want ~0", pts0, ok)
	}
}

// TestHLSBranchEvictionPreservesOtherAudiosOfSameSource pins B4:
// starting segmenting for audio 2 must not evict audio 1's dir for
// the same source (same mtime/size) in any bucket, while a
// stale-source dir for the episode is still evicted.
func TestHLSBranchEvictionPreservesOtherAudiosOfSameSource(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fake ffmpeg is a POSIX shell script")
	}
	t.Parallel()
	dir := t.TempDir()
	src := filepath.Join(dir, "src.mkv")
	if err := os.WriteFile(src, []byte(strings.Repeat("x", 100)), 0o644); err != nil {
		t.Fatal(err)
	}
	mtime := time.Unix(0, 111)
	if err := os.Chtimes(src, mtime, mtime); err != nil {
		t.Fatal(err)
	}
	cacheDir := filepath.Join(dir, "cache")
	seedDir := func(name string) {
		d := filepath.Join(cacheDir, "hls", name)
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(d, "index.m3u8"), []byte("#EXTM3U\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	seedDir("ep61-a1-111-100.hls")      // same source, audio 1 — must survive
	seedDir("ep61-a1-111-100@1800.hls") // same source, audio 1 bucketed — must survive
	seedDir("ep61-a2-999-555.hls")      // stale source (mtime/size) — must evict
	seedDir("ep62-a1-111-100.hls")      // other episode — untouched

	fake := writeFakeHLSCapturing(t, dir)
	mgr := NewManager(Options{CacheDir: cacheDir, MaxBytes: 1 << 30})
	defer mgr.Shutdown(context.Background())

	name, err := mgr.StartHLSPrepare(61, int64Ptr(2), src, fake, 100, 0)
	if err != nil {
		t.Fatal(err)
	}
	if want := "ep61-a2-111-100.hls"; name != want {
		t.Fatalf("name = %q, want %q (mtime/size fixture mismatch)", name, want)
	}
	waitForHLSState(t, mgr, name, "done", 10*time.Second)

	exists := func(n string) bool {
		_, err := os.Stat(filepath.Join(cacheDir, "hls", n))
		return err == nil
	}
	if !exists("ep61-a1-111-100.hls") {
		t.Error("audio1 same-source dir was evicted (B4 regression)")
	}
	if !exists("ep61-a1-111-100@1800.hls") {
		t.Error("audio1 bucketed same-source dir was evicted")
	}
	if exists("ep61-a2-999-555.hls") {
		t.Error("stale-source dir survived, want evicted")
	}
	if !exists("ep62-a1-111-100.hls") {
		t.Error("other episode dir was touched")
	}
	if !exists(name) {
		t.Error("new audio2 dir missing after completion")
	}
}

// fakeHLSRenditionScript mimics one multi-output ffmpeg pass: logs
// one invocation line beside the binary, then writes init+segment+
// finalized playlist into every .m3u8 output dir in argv.
const fakeHLSRenditionScript = `#!/bin/sh
echo call >> "$(dirname "$0")/rendition-calls"
for a in "$@"; do
  case "$a" in
    *.m3u8)
      dir=$(dirname "$a")
      printf 'init-bytes' > "$dir/init.mp4"
      printf 'seg0-bytes' > "$dir/seg-0000.m4s"
      printf '#EXTM3U\n#EXT-X-VERSION:7\n#EXT-X-TARGETDURATION:4\n#EXT-X-MEDIA-SEQUENCE:0\n#EXT-X-PLAYLIST-TYPE:EVENT\n#EXT-X-MAP:URI="init.mp4"\n#EXTINF:1.000000,\nseg-0000.m4s\n#EXT-X-ENDLIST\n' > "$dir/index.m3u8"
      ;;
  esac
done
exit 0
`

func TestBuildMasterAndRewrite(t *testing.T) {
	t.Parallel()
	audios := []RenditionAudio{
		{StreamIndex: 1, Name: "Hindi", Language: "hi", Default: true},
		{StreamIndex: 2, Name: "English", Language: "en"},
	}
	master := string(BuildMasterPlaylist(audios))
	for _, want := range []string{
		"#EXTM3U\n#EXT-X-VERSION:7\n",
		`#EXT-X-MEDIA:TYPE=AUDIO,GROUP-ID="audio",NAME="Hindi",LANGUAGE="hi",DEFAULT=YES,AUTOSELECT=YES,URI="r/a1/index.m3u8"`,
		`#EXT-X-MEDIA:TYPE=AUDIO,GROUP-ID="audio",NAME="English",LANGUAGE="en",AUTOSELECT=YES,URI="r/a2/index.m3u8"`,
		"#EXT-X-STREAM-INF:BANDWIDTH=0,AUDIO=\"audio\"\nr/v/index.m3u8\n",
	} {
		if !strings.Contains(master, want) {
			t.Errorf("master missing %q:\n%s", want, master)
		}
	}
	if strings.Contains(master, "CODECS") {
		t.Errorf("master must omit CODECS:\n%s", master)
	}
	// No marked default -> first rendition is DEFAULT; quotes/newlines
	// in names are sanitized; empty name+lang falls back to Track <n>.
	master = string(BuildMasterPlaylist([]RenditionAudio{
		{StreamIndex: 5, Name: `Bad "Name"` + "\n"},
		{StreamIndex: 7},
	}))
	if !strings.Contains(master, `NAME="Bad Name",DEFAULT=YES`) {
		t.Errorf("sanitized/first-default master wrong:\n%s", master)
	}
	if !strings.Contains(master, `NAME="Track 7"`) {
		t.Errorf("fallback name missing:\n%s", master)
	}
	// Rewrite: bucket 0 identity; bucket > 0 suffixes MEDIA URIs and
	// the stream-variant line only.
	base := BuildMasterPlaylist(audios)
	if got := string(RewriteHLSMaster(base, 0)); got != string(base) {
		t.Errorf("bucket-0 rewrite not identity:\n%s", got)
	}
	got := string(RewriteHLSMaster(base, 1800))
	for _, want := range []string{`URI="r/a1/index.m3u8?start=1800"`, `URI="r/a2/index.m3u8?start=1800"`, "\nr/v/index.m3u8?start=1800\n"} {
		if !strings.Contains(got, want) {
			t.Errorf("bucketed master missing %q:\n%s", want, got)
		}
	}
}

func TestStartHLSRenditionsLifecycle(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fake ffmpeg is a POSIX shell script")
	}
	t.Parallel()
	dir := t.TempDir()
	src := filepath.Join(dir, "src.mkv")
	if err := os.WriteFile(src, []byte("fake-media"), 0o644); err != nil {
		t.Fatal(err)
	}
	fake := writeFakeHLS(t, dir, "ffmpeg-rendition-fake", fakeHLSRenditionScript)
	mgr := NewManager(Options{CacheDir: filepath.Join(dir, "cache"), MaxBytes: 1 << 30})
	defer mgr.Shutdown(context.Background())

	// Three audios: rendition count must not be assumed to be two.
	audios := []RenditionAudio{
		{StreamIndex: 1, Name: "Hindi", Language: "hi", Default: true},
		{StreamIndex: 2, Name: "English", Language: "en"},
		{StreamIndex: 4, Name: "Commentary", Language: "en"},
	}
	name, err := mgr.StartHLSRenditions(71, audios, src, fake, 100, 1800)
	if err != nil {
		t.Fatal(err)
	}
	modNs, size := mustModSize(t, src)
	if want := RenditionName(71, modNs, size, 1800); name != want {
		t.Errorf("rendition name = %q, want %q", name, want)
	}
	_, root, err := mgr.RenditionLayout(71, src, 1800)
	if err != nil {
		t.Fatal(err)
	}
	// Master exists synchronously (written by the claimer).
	master, err := os.ReadFile(filepath.Join(root, "index.m3u8"))
	if err != nil {
		t.Fatalf("master not written at start: %v", err)
	}
	if !strings.Contains(string(master), `URI="r/a2/index.m3u8"`) {
		t.Errorf("master missing a2 rendition:\n%s", master)
	}
	// Concurrent ensure reuses the single claim (one ffmpeg pass).
	again, err := mgr.StartHLSRenditions(71, audios, src, fake, 100, 1800)
	if err != nil || again != name {
		t.Fatalf("concurrent ensure = %q, %v; want %q", again, err, name)
	}
	waitForHLSState(t, mgr, name, "done", 10*time.Second)
	for _, sub := range []string{"v", "a1", "a2", "a4"} {
		pl := filepath.Join(root, sub, "index.m3u8")
		if !playlistComplete(pl) {
			t.Errorf("rendition %s playlist not finalized: %s", sub, pl)
		}
		if _, err := os.Stat(filepath.Join(root, sub, "init.mp4")); err != nil {
			t.Errorf("rendition %s init missing: %v", sub, err)
		}
	}
	calls, err := os.ReadFile(filepath.Join(dir, "rendition-calls"))
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(string(calls), "call"); n != 1 {
		t.Errorf("ffmpeg invocations = %d, want 1", n)
	}
	// hlsEntries sees rendition files recursively (size > master only).
	found := false
	for _, e := range mgr.hlsEntries() {
		if e.name == name {
			found = true
			if e.size <= int64(len(master)) {
				t.Errorf("rendition entry size = %d, want > master %d (recursive walk)", e.size, len(master))
			}
		}
	}
	if !found {
		t.Error("rendition dir missing from hlsEntries")
	}
	// Fast path: completed renditions are a done no-op.
	third, err := mgr.StartHLSRenditions(71, audios, src, fake, 100, 1800)
	if err != nil || third != name || mgr.StatusForName(name).State != "done" {
		t.Errorf("fast-path restart = %q, %v, state %+v; want done no-op", third, err, mgr.StatusForName(name))
	}
}

func TestSegmentBoundariesPure(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		kf   []float64
		want []float64
	}{
		{"empty", nil, []float64{0}},
		{"single", []float64{0}, []float64{0}},
		{"dense keyframes", []float64{0, 1, 2, 3, 4, 5, 8, 9, 12}, []float64{0, 4, 8, 12}},
		{"sparse keyframes", []float64{0, 10, 25}, []float64{0, 10, 25}},
		{"negative first clamps", []float64{-2, 1, 3, 6}, []float64{0, 6}},
		{"offset start", []float64{1.5, 3, 5.4, 5.6, 9.5}, []float64{1.5, 5.6}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := segmentBoundaries(tc.kf)
			if len(got) != len(tc.want) {
				t.Fatalf("boundaries = %v, want %v", got, tc.want)
			}
			for i := range got {
				if got[i] != tc.want[i] {
					t.Fatalf("boundaries = %v, want %v", got, tc.want)
				}
			}
		})
	}
}

// TestSegmentGridRealFFprobe: grid over a real clip is monotonic,
// gaps ≥ the interval (except possibly the last), and cached.
func TestSegmentGridRealFFprobe(t *testing.T) {
	t.Parallel()
	ffmpeg, _ := requireFFmpeg(t)
	dir := t.TempDir()
	src := filepath.Join(dir, "clip.mkv")
	runCmd(t, ffmpeg, "-y",
		"-f", "lavfi", "-i", "testsrc2=duration=30:size=128x96:rate=10",
		"-f", "lavfi", "-i", "sine=frequency=440:duration=30",
		"-map", "0:v", "-map", "1:a",
		"-c:v", "libx264", "-preset", "ultrafast", "-g", "15", "-c:a", "aac",
		src)
	mgr := NewManager(Options{CacheDir: filepath.Join(dir, "cache"), MaxBytes: 1 << 30})
	defer mgr.Shutdown(context.Background())
	grid, err := mgr.SegmentGrid(src)
	if err != nil {
		t.Fatal(err)
	}
	if len(grid) < 4 {
		t.Fatalf("grid too short: %v", grid)
	}
	if grid[0] < 0 || grid[0] > 2 {
		t.Errorf("first boundary = %v, want near 0", grid[0])
	}
	for i := 1; i < len(grid); i++ {
		gap := grid[i] - grid[i-1]
		if gap < segmentGridIntervalSec-0.001 {
			t.Errorf("gap %d = %v < interval %v (grid %v)", i, gap, segmentGridIntervalSec, grid)
		}
	}
	if grid[len(grid)-1] > 30 {
		t.Errorf("last boundary %v beyond duration 30", grid[len(grid)-1])
	}
	// Cached: second call returns the same backing slice.
	grid2, err := mgr.SegmentGrid(src)
	if err != nil {
		t.Fatal(err)
	}
	if &grid[0] != &grid2[0] {
		t.Error("second SegmentGrid call did not hit the cache")
	}
}

// TestExtractSubtitlesCached: extraction runs once per
// (source, track); repeats serve the disk cache without invoking
// ffmpeg, a corrupt cache re-extracts, and a different track
// extracts separately.
func TestExtractSubtitlesCached(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fake ffmpeg is a POSIX shell script")
	}
	dir := t.TempDir()
	src := filepath.Join(dir, "src.mkv")
	if err := os.WriteFile(src, []byte("fake-media"), 0o644); err != nil {
		t.Fatal(err)
	}
	script := "#!/bin/sh\n" +
		"printf 'invoke\\n' >> '" + dir + "/invocations.log'\n" +
		"printf 'WEBVTT\\n\\n00:00.500 --> 00:02.000\\nhello\\n'\n"
	fake := writeFakeHLS(t, dir, "ffmpeg-subs", script)
	mgr := NewManager(Options{CacheDir: filepath.Join(dir, "cache"), MaxBytes: 1 << 30})
	defer mgr.Shutdown(context.Background())
	count := func() int {
		data, err := os.ReadFile(filepath.Join(dir, "invocations.log"))
		if err != nil {
			return 0
		}
		return strings.Count(strings.TrimSpace(string(data)), "invoke")
	}

	body, err := mgr.ExtractSubtitles(context.Background(), fake, src, 3, 91)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(body), "hello") || count() != 1 {
		t.Fatalf("first extract body/count = %q/%d, want hello/1", body, count())
	}
	body2, err := mgr.ExtractSubtitles(context.Background(), fake, src, 3, 91)
	if err != nil {
		t.Fatal(err)
	}
	if string(body2) != string(body) || count() != 1 {
		t.Fatalf("cached extract invocations = %d, want 1 (cache hit)", count())
	}
	// Cache file lives under subtitles/<stem>/3.vtt and is counted
	// by the cache-cap entries.
	_, subsDir, err := mgr.SubtitleLayout(91, src)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(subsDir, "3.vtt")); err != nil {
		t.Fatalf("cache file missing: %v", err)
	}
	found := false
	for _, e := range mgr.cacheEntries() {
		if strings.Contains(e.path, "subtitles") {
			found = true
		}
	}
	if !found {
		t.Error("subtitle cache dir missing from cacheEntries (cap accounting)")
	}

	// Different track extracts again.
	if _, err := mgr.ExtractSubtitles(context.Background(), fake, src, 4, 91); err != nil {
		t.Fatal(err)
	}
	if count() != 2 {
		t.Errorf("invocations after second track = %d, want 2", count())
	}

	// Corrupt cache (bad header) is treated as a miss and repaired.
	if err := os.WriteFile(filepath.Join(subsDir, "3.vtt"), []byte("junk"), 0o644); err != nil {
		t.Fatal(err)
	}
	body3, err := mgr.ExtractSubtitles(context.Background(), fake, src, 3, 91)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(body3), "hello") || count() != 3 {
		t.Errorf("after corrupt cache: body/count = %q/%d, want hello/3", body3, count())
	}
}

func TestParsePartialPlaylist(t *testing.T) {
	t.Parallel()
	mk := func(t *testing.T, playlist string, files ...string) string {
		t.Helper()
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "index.m3u8"), []byte(playlist), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "init.mp4"), []byte("init"), 0o644); err != nil {
			t.Fatal(err)
		}
		for _, f := range files {
			if err := os.WriteFile(filepath.Join(dir, f), []byte("x"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		return dir
	}
	partial := "#EXTM3U\n#EXT-X-VERSION:7\n#EXT-X-MEDIA-SEQUENCE:0\n#EXT-X-PLAYLIST-TYPE:EVENT\n#EXT-X-MAP:URI=\"init.mp4\"\n#EXTINF:4.000000,\nseg-0000.m4s\n#EXTINF:6.000000,\nseg-0001.m4s\n"

	dir := mk(t, partial, "seg-0000.m4s", "seg-0001.m4s")
	count, offset, complete, ok := parsePartialPlaylist(dir)
	if !ok || count != 2 || offset != 10 || complete {
		t.Errorf("partial = %d,%v,%v,%v, want 2,10,false,true", count, offset, complete, ok)
	}
	dir = mk(t, partial+"#EXT-X-ENDLIST\n", "seg-0000.m4s", "seg-0001.m4s")
	if _, _, complete, ok = parsePartialPlaylist(dir); !ok || !complete {
		t.Errorf("complete = ok=%v complete=%v, want true,true", ok, complete)
	}
	// Missing last segment file: not resumable.
	dir = mk(t, partial, "seg-0000.m4s")
	if _, _, _, ok = parsePartialPlaylist(dir); ok {
		t.Error("missing segment file must not be resumable")
	}
	// Numbering gap: not resumable.
	dir = mk(t, "#EXTM3U\n#EXTINF:4.000000,\nseg-0000.m4s\n#EXTINF:6.000000,\nseg-0007.m4s\n", "seg-0000.m4s", "seg-0007.m4s")
	if _, _, _, ok = parsePartialPlaylist(dir); ok {
		t.Error("numbering gap must not be resumable")
	}
	// Garbage / missing playlist: not resumable.
	dir = mk(t, "not a playlist\n")
	if _, _, _, ok = parsePartialPlaylist(dir); ok {
		t.Error("garbage playlist must not be resumable")
	}
	if _, _, _, ok = parsePartialPlaylist(filepath.Join(t.TempDir(), "nope")); ok {
		t.Error("missing dir must not be resumable")
	}
}

// TestStartHLSPrepareResumesPartialDir: a claimed re-prepare of a
// partially encoded bucket continues with append_list +
// start_number + output_ts_offset instead of wiping the dir, and
// the original init.mp4 is restored afterwards.
func TestStartHLSPrepareResumesPartialDir(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fake ffmpeg is a POSIX shell script")
	}
	t.Parallel()
	dir := t.TempDir()
	src := filepath.Join(dir, "src.mkv")
	if err := os.WriteFile(src, []byte("fake-media"), 0o644); err != nil {
		t.Fatal(err)
	}
	script := "#!/bin/sh\n" +
		"printf '%s\\n' \"$@\" > '" + dir + "/argv.log'\n" +
		"for last; do :; done\n" +
		"d=$(dirname \"$last\")\n" +
		"printf 'INIT-B' > \"$d/init.mp4\"\n" +
		"printf 'new-seg2' > \"$d/seg-0002.m4s\"\n" +
		"printf '#EXTINF:5.000000,\\nseg-0002.m4s\\n#EXT-X-ENDLIST\\n' >> \"$last\"\n"
	fake := writeFakeHLS(t, dir, "ffmpeg-resume", script)
	mgr := NewManager(Options{CacheDir: filepath.Join(dir, "cache"), MaxBytes: 1 << 30})
	defer mgr.Shutdown(context.Background())

	_, hlsDir, err := mgr.HLSLayout(81, int64Ptr(1), src, 1800)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(hlsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	seed := "#EXTM3U\n#EXT-X-VERSION:7\n#EXT-X-MEDIA-SEQUENCE:0\n#EXT-X-PLAYLIST-TYPE:EVENT\n#EXT-X-MAP:URI=\"init.mp4\"\n#EXTINF:4.000000,\nseg-0000.m4s\n#EXTINF:6.000000,\nseg-0001.m4s\n"
	if err := os.WriteFile(filepath.Join(hlsDir, "index.m3u8"), []byte(seed), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(hlsDir, "init.mp4"), []byte("INIT-A"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(hlsDir, "seg-0000.m4s"), []byte("old-seg0"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(hlsDir, "seg-0001.m4s"), []byte("old-seg1"), 0o644); err != nil {
		t.Fatal(err)
	}

	name, err := mgr.StartHLSPrepare(81, int64Ptr(1), src, fake, 2000, 1800)
	if err != nil {
		t.Fatal(err)
	}
	st := waitForHLSState(t, mgr, name, "done", 10*time.Second)
	_ = st
	argv, err := os.ReadFile(filepath.Join(dir, "argv.log"))
	if err != nil {
		t.Fatal(err)
	}
	joined := string(argv)
	for _, want := range []string{"append_list", "-start_number", "2", "-output_ts_offset", "10.000", "-ss", "1810.000"} {
		if !strings.Contains(joined, want) {
			t.Errorf("resume argv missing %q:\n%s", want, joined)
		}
	}
	for seg, want := range map[string]string{"seg-0000.m4s": "old-seg0", "seg-0001.m4s": "old-seg1", "init.mp4": "INIT-A"} {
		got, err := os.ReadFile(filepath.Join(hlsDir, seg))
		if err != nil || string(got) != want {
			t.Errorf("%s = %q (err %v), want %q (preserved/restored)", seg, got, err, want)
		}
	}
}
