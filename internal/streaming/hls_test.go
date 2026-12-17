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

	name, err := mgr.StartHLSPrepare(11, int64Ptr(1), src, fake, 3)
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
	_, hlsDir, err := mgr.HLSLayout(11, int64Ptr(1), src)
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
	again, err := mgr.StartHLSPrepare(11, int64Ptr(1), src, fake, 3)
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
		"touch \"" + work + "/active/$$\"\n" +
		"ls \"" + work + "/active\" | wc -l >> \"" + work + "/log\"\n" +
		"sleep 0.3\n" +
		"printf 'init' > \"$hlsdir/init.mp4\"\n" +
		"printf 'seg' > \"$hlsdir/seg-0000.m4s\"\n" +
		"printf '#EXTM3U\\n#EXT-X-VERSION:7\\n#EXT-X-MAP:URI=\"init.mp4\"\\n#EXTINF:1.000000,\\nseg-0000.m4s\\n#EXT-X-ENDLIST\\n' > \"$hlsdir/index.m3u8\"\n" +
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
		name, err := mgr.StartHLSPrepare(int64(i), nil, src, fake, 100)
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
	name, err := mgr.StartHLSPrepare(21, int64Ptr(1), src, ffmpeg, 3)
	if err != nil {
		t.Fatal(err)
	}
	waitForHLSState(t, mgr, name, "done", 15*time.Second)

	_, hlsDir, err := mgr.HLSLayout(21, int64Ptr(1), src)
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
