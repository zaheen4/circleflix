package streaming

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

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
		name  string
		audio *int64
		in    string
		want  string
	}{
		{
			name: "nil audio identity",
			in:   sample,
			want: sample,
		},
		{
			name:  "map and segments rewritten, rest untouched",
			audio: int64Ptr(2),
			in:    sample,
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
			name:  "no trailing newline preserved",
			audio: int64Ptr(2),
			in:    "#EXTM3U\nseg-0000.m4s",
			want:  "#EXTM3U\nseg-0000.m4s?audio=2",
		},
		{
			name:  "CRLF line endings preserved",
			audio: int64Ptr(2),
			in:    "#EXTM3U\r\n#EXT-X-MAP:URI=\"init.mp4\"\r\nseg-0000.m4s\r\n",
			want:  "#EXTM3U\r\n#EXT-X-MAP:URI=\"init.mp4?audio=2\"\r\nseg-0000.m4s?audio=2\r\n",
		},
		{
			name:  "empty input",
			audio: int64Ptr(2),
			in:    "",
			want:  "",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := string(RewriteHLSPlaylist([]byte(tc.in), tc.audio))
			if got != tc.want {
				t.Errorf("RewriteHLSPlaylist(audio=%v)\n got: %q\nwant: %q", tc.audio, got, tc.want)
			}
		})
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
