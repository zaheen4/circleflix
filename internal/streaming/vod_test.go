package streaming

import (
	"context"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestSegmentIndexForTime(t *testing.T) {
	grid := []float64{0, 4.5, 10, 15}
	cases := []struct {
		at   float64
		want int
	}{
		{-1, 0}, {0, 0}, {4.49, 0}, {4.5, 1}, {9.99, 1}, {10, 2}, {14.99, 2}, {15, 3}, {9999, 3},
	}
	for _, tc := range cases {
		if got := segmentIndexForTime(grid, tc.at); got != tc.want {
			t.Errorf("segmentIndexForTime(%v) = %d, want %d", tc.at, got, tc.want)
		}
	}
	if got := segmentIndexForTime(nil, 5); got != 0 {
		t.Errorf("empty grid = %d, want 0", got)
	}
}

func TestBuildVODPlaylist(t *testing.T) {
	grid := []float64{0, 4.5, 10, 15}
	out := string(buildVODPlaylist(grid, 20))
	wantLines := []string{
		"#EXTM3U",
		"#EXT-X-VERSION:7",
		"#EXT-X-TARGETDURATION:6",
		"#EXT-X-PLAYLIST-TYPE:VOD",
		`#EXT-X-MAP:URI="init-seg00000.mp4"`,
		"#EXTINF:4.500000,",
		"seg-00000.m4s",
		"#EXTINF:5.500000,",
		"seg-00001.m4s",
		"#EXTINF:5.000000,",
		"seg-00002.m4s",
		"#EXTINF:5.000000,",
		"seg-00003.m4s",
		"#EXT-X-ENDLIST",
	}
	if strings.Contains(out, "#EXT-X-DISCONTINUITY") || strings.Count(out, "#EXT-X-MAP") != 1 {
		t.Errorf("playlist must use a single shared init MAP with no discontinuities:\n%s", out)
	}
	pos := 0
	for _, want := range wantLines {
		idx := strings.Index(out[pos:], want)
		if idx < 0 {
			t.Errorf("playlist missing %q after offset %d:\n%s", want, pos, out)
			break
		}
		pos += idx + len(want)
	}
}

// vodTestClip builds a 60s clip with a 5s GOP (keyframes at 0,5,10,…
// at 10fps) so the grid walk lands on every keyframe.
func vodTestClip(t *testing.T, ffmpeg string) string {
	t.Helper()
	dir := t.TempDir()
	src := filepath.Join(dir, "clip.mkv")
	runCmd(t, ffmpeg, "-y",
		"-f", "lavfi", "-i", "testsrc2=duration=60:size=128x96:rate=10",
		"-f", "lavfi", "-i", "sine=frequency=440:duration=60",
		"-map", "0:v", "-map", "1:a",
		"-c:v", "libx264", "-preset", "ultrafast", "-g", "50", "-sc_threshold", "0", "-c:a", "aac",
		src)
	return src
}

func TestVODSegmentRealFFmpeg(t *testing.T) {
	ffmpeg, ffprobe := requireFFmpeg(t)
	src := vodTestClip(t, ffmpeg)
	mgr := NewManager(Options{CacheDir: filepath.Join(filepath.Dir(src), "cache"), MaxBytes: 1 << 30})
	defer mgr.Shutdown(context.Background())

	audioIdx := int64(1)
	name, err := mgr.StartVODPrepare(7, &audioIdx, src, ffmpeg, 60)
	if err != nil {
		t.Fatalf("StartVODPrepare: %v", err)
	}
	if st := mgr.StatusForName(name); st.State != "done" || st.StartPTS == nil || *st.StartPTS != 0 {
		t.Fatalf("status after prepare = %+v, want done with start_pts 0", st)
	}
	s := mgr.vodSessionForName(name)
	grid := s.gridSlice()
	if len(grid) < 5 {
		t.Fatalf("grid = %v, want at least 5 boundaries for 30s/5s-GOP clip", grid)
	}

	// On-demand encode of a middle segment.
	ready, err := mgr.EnsureVODSegment(7, &audioIdx, src, ffmpeg, 60, 2, 60*time.Second)
	if err != nil || !ready {
		t.Fatalf("EnsureVODSegment(2) = %v, %v", ready, err)
	}
	initPath := filepath.Join(s.dir, "init-seg00002.mp4")
	if _, err := os.Stat(initPath); err != nil {
		t.Fatalf("init segment missing: %v", err)
	}
	// The segment media must span its grid window (within a frame
	// or two of packet granularity).
	concat := filepath.Join(t.TempDir(), "seg2.mp4")
	f, err := os.Create(concat)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{initPath, s.segPath(2)} {
		b, rerr := os.ReadFile(p)
		if rerr != nil {
			t.Fatal(rerr)
		}
		if _, werr := f.Write(b); werr != nil {
			t.Fatal(werr)
		}
	}
	_ = f.Close()
	// Packet presentation span (last-first): segment timestamps now
	// sit on the absolute grid timeline, so format=duration would
	// read the absolute end time instead of the window length.
	out, perr := exec.Command(ffprobe, "-v", "error", "-select_streams", "v:0", "-show_packets", "-show_entries", "packet=pts_time", "-of", "csv=p=0", concat).Output()
	if perr != nil {
		t.Fatalf("ffprobe segment: %v", perr)
	}
	var ptsList []float64
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		if v, perr := strconv.ParseFloat(strings.TrimSpace(line), 64); perr == nil {
			ptsList = append(ptsList, v)
		}
	}
	if len(ptsList) < 2 {
		t.Fatalf("segment 2 packets = %d, want many", len(ptsList))
	}
	sort.Float64s(ptsList)
	gotDur := ptsList[len(ptsList)-1] - ptsList[0]
	wantDur := grid[3] - grid[2]
	if gotDur < wantDur-0.6 || gotDur > wantDur+0.6 {
		t.Errorf("segment 2 media duration = %v, want ~%v (grid window)", gotDur, wantDur)
	}

	// Playlist: full grid, per-segment MAP, EXTINF sums to duration.
	_, playlist, err := mgr.VODPlaylist(7, &audioIdx, src, ffmpeg, 60)
	if err != nil {
		t.Fatalf("VODPlaylist: %v", err)
	}
	text := string(playlist)
	if !strings.Contains(text, "#EXT-X-ENDLIST") {
		t.Errorf("playlist missing ENDLIST:\n%s", text)
	}
	if maps := strings.Count(text, "#EXT-X-MAP:"); maps != 1 {
		t.Errorf("playlist MAP count = %d, want 1 (single shared init)", maps)
	}
	if strings.Contains(text, "#EXT-X-DISCONTINUITY") {
		t.Errorf("playlist must not contain discontinuities:\n%s", text)
	}
	var sum float64
	for _, line := range strings.Split(text, "\n") {
		if strings.HasPrefix(line, "#EXTINF:") {
			d, _ := strconv.ParseFloat(strings.TrimSuffix(strings.TrimPrefix(line, "#EXTINF:"), ","), 64)
			sum += d
		}
	}
	if sum < 59.5 || sum > 60.5 {
		t.Errorf("playlist EXTINF sum = %v, want ~60", sum)
	}

	// Anchored regime: a segment past the 30s input-seek window
	// (grid[7]=35) must still span exactly its grid window after
	// fragment trimming, regardless of timestamp anchoring.
	ready, err = mgr.EnsureVODSegment(7, &audioIdx, src, ffmpeg, 60, 7, 60*time.Second)
	if err != nil || !ready {
		t.Fatalf("EnsureVODSegment(7) = %v, %v", ready, err)
	}
	concat7 := filepath.Join(t.TempDir(), "seg7.mp4")
	f7, err := os.Create(concat7)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{filepath.Join(s.dir, "init-seg00007.mp4"), s.segPath(7)} {
		b, rerr := os.ReadFile(p)
		if rerr != nil {
			t.Fatal(rerr)
		}
		if _, werr := f7.Write(b); werr != nil {
			t.Fatal(werr)
		}
	}
	_ = f7.Close()
	out7, perr := exec.Command(ffprobe, "-v", "error", "-select_streams", "v:0", "-show_entries", "packet=pts_time", "-of", "csv=p=0", concat7).Output()
	if perr != nil {
		t.Fatalf("ffprobe segment 7: %v", perr)
	}
	var minPTS, maxPTS float64
	first := true
	for _, line := range strings.Split(strings.TrimSpace(string(out7)), "\n") {
		v, ferr := strconv.ParseFloat(strings.TrimSpace(line), 64)
		if ferr != nil {
			continue
		}
		if first || v < minPTS {
			minPTS = v
		}
		if first || v > maxPTS {
			maxPTS = v
		}
		first = false
	}
	wantSpan := grid[8] - grid[7]
	if span := maxPTS - minPTS; span < wantSpan-0.6 || span > wantSpan+0.6 {
		t.Errorf("segment 7 video span = %v (pts %v..%v), want ~%v", span, minPTS, maxPTS, wantSpan)
	}
	_ = minPTS
}

func TestVODPrefetchEncodesAhead(t *testing.T) {
	ffmpeg, _ := requireFFmpeg(t)
	src := vodTestClip(t, ffmpeg)
	mgr := NewManager(Options{CacheDir: filepath.Join(filepath.Dir(src), "cache"), MaxBytes: 1 << 30})
	defer mgr.Shutdown(context.Background())

	audioIdx := int64(1)
	name, err := mgr.StartVODPrepare(13, &audioIdx, src, ffmpeg, 60)
	if err != nil {
		t.Fatal(err)
	}
	s := mgr.vodSessionForName(name)
	grid := s.gridSlice()
	if len(grid) < 5 {
		t.Fatalf("grid = %v, want at least 5 boundaries", grid)
	}
	// No demand ensures: the prefetch worker (kicked by prepare,
	// lead cap 120s > this 60s clip) should encode the whole
	// timeline in the background.
	deadline := time.Now().Add(90 * time.Second)
	for {
		ready := 0
		for i := range grid {
			if s.segmentReady(i) {
				ready++
			}
		}
		if ready == len(grid) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("prefetch encoded %d/%d segments by deadline", ready, len(grid))
		}
		time.Sleep(200 * time.Millisecond)
	}
}

func TestAlignKfOffset(t *testing.T) {
	// Irregular source keyframes: unique alignment.
	src := []float64{0, 11.929, 16.516, 26.193, 27.736, 30.572, 44.253}
	off := -11.845
	fileKf := []float64{11.929 + off, 16.516 + off, 26.193 + off, 27.736 + off}
	gotOff, m, ok := alignKfOffset(fileKf, src, 16.516)
	if !ok || m != 1 || math.Abs(gotOff-off) > 0.01 {
		t.Errorf("align irregular = (%v, %d, %v), want (%v, 1, true)", gotOff, m, ok, off)
	}
	// Uniform GOP: every offset by a multiple of 5s scores equal;
	// seekIn disambiguates to the candidate starting at-or-before it.
	srcU := []float64{0, 5, 10, 15, 20, 25, 30}
	fileU := []float64{0, 5, 10} // encoded from seek at 10s, rebased to 0
	gotOff, m, ok = alignKfOffset(fileU, srcU, 10)
	if !ok || m != 2 || gotOff != -10 {
		t.Errorf("align uniform = (%v, %d, %v), want (-10, 2, true)", gotOff, m, ok)
	}
	// Drift: file diffs trail by growing amounts (spread up to ~2s
	// over many fragments) still aligns (threshold 4s), median offset.
	fileDrift := []float64{0.1, 5.05, 10.2, 15.9}
	srcD := []float64{0, 5, 10, 16, 21}
	if _, _, ok := alignKfOffset(fileDrift, srcD, 0); !ok {
		t.Errorf("align drift: expected ok with spread %v", 0.9)
	}
	// No alignment: unrelated diffs.
	if _, _, ok := alignKfOffset([]float64{0, 3, 100}, src, 0); ok {
		t.Errorf("align unrelated: expected ok=false")
	}
	// Empty inputs.
	if _, _, ok := alignKfOffset(nil, src, 0); ok {
		t.Errorf("align empty file list: expected ok=false")
	}
	if _, _, ok := alignKfOffset(fileKf, nil, 0); ok {
		t.Errorf("align empty source list: expected ok=false")
	}
}

// TestVODSegmentReadyRejectsOvershootCache plants an overshooting
// segment (20s of media in a 5s window) in the session dir and
// verifies it is treated as not-ready and self-heals via encode.
func TestVODSegmentReadyRejectsOvershootCache(t *testing.T) {
	ffmpeg, _ := requireFFmpeg(t)
	src := vodTestClip(t, ffmpeg)
	mgr := NewManager(Options{CacheDir: filepath.Join(filepath.Dir(src), "cache"), MaxBytes: 1 << 30})
	defer mgr.Shutdown(context.Background())

	audioIdx := int64(1)
	_, dir, err := mgr.VODLayout(21, &audioIdx, src)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	// Plant overshoot: generous 20s encode as seg0 (window is 5s).
	runCmd(t, ffmpeg, "-y", "-i", src, "-t", "20",
		"-map", "0:v:0", "-map", "0:1", "-c:v", "copy", "-c:a", "aac", "-b:a", "160k", "-ac", "2", "-threads", "1",
		"-f", "segment", "-segment_format", "mp4",
		"-segment_format_options", "movflags=frag_keyframe+empty_moov+default_base_moof",
		"-segment_header_filename", filepath.Join(dir, "init-seg00000.mp4"),
		"-individual_header_trailer", "0", "-reset_timestamps", "0",
		"-segment_time", "86400", "-segment_start_number", "0",
		filepath.Join(dir, "seg-%05d.m4s"))
	name, err := mgr.StartVODPrepare(21, &audioIdx, src, ffmpeg, 60)
	if err != nil {
		t.Fatal(err)
	}
	s := mgr.vodSessionForName(name)
	if s.segmentReady(0) {
		t.Fatal("overshoot cached segment reported ready")
	}
	ready, err := mgr.EnsureVODSegment(21, &audioIdx, src, ffmpeg, 60, 0, 60*time.Second)
	if err != nil || !ready {
		t.Fatalf("EnsureVODSegment(0) after overshoot plant = %v, %v", ready, err)
	}
	if !s.segmentReady(0) {
		t.Fatal("segment 0 still not ready after self-healing encode")
	}
}

// TestVODInitMissingSelfHeals: a cached segment whose init file
// was deleted must report not-ready and re-encode (previously a
// permanent 503 wedge for init-seg requests).
func TestVODInitMissingSelfHeals(t *testing.T) {
	ffmpeg, _ := requireFFmpeg(t)
	src := vodTestClip(t, ffmpeg)
	mgr := NewManager(Options{CacheDir: filepath.Join(filepath.Dir(src), "cache"), MaxBytes: 1 << 30})
	defer mgr.Shutdown(context.Background())

	audioIdx := int64(1)
	name, err := mgr.StartVODPrepare(31, &audioIdx, src, ffmpeg, 60)
	if err != nil {
		t.Fatal(err)
	}
	s := mgr.vodSessionForName(name)
	ready, err := mgr.EnsureVODSegment(31, &audioIdx, src, ffmpeg, 60, 0, 60*time.Second)
	if err != nil || !ready {
		t.Fatalf("initial ensure = %v, %v", ready, err)
	}
	initPath := filepath.Join(s.dir, "init-seg00000.mp4")
	if _, err := os.Stat(initPath); err != nil {
		t.Fatalf("init missing after encode: %v", err)
	}
	if err := os.Remove(initPath); err != nil {
		t.Fatal(err)
	}
	s.forgetSpan(0)
	if s.segmentReady(0) {
		t.Fatal("segment with missing init reported ready")
	}
	ready, err = mgr.EnsureVODSegment(31, &audioIdx, src, ffmpeg, 60, 0, 60*time.Second)
	if err != nil || !ready {
		t.Fatalf("ensure after init deletion = %v, %v", ready, err)
	}
	if _, err := os.Stat(initPath); err != nil {
		t.Fatalf("init not restored after re-encode: %v", err)
	}
}

func TestVODSegmentConcurrentEnsure(t *testing.T) {
	ffmpeg, _ := requireFFmpeg(t)
	src := vodTestClip(t, ffmpeg)
	mgr := NewManager(Options{CacheDir: filepath.Join(filepath.Dir(src), "cache"), MaxBytes: 1 << 30})
	defer mgr.Shutdown(context.Background())

	audioIdx := int64(1)
	if _, err := mgr.StartVODPrepare(9, &audioIdx, src, ffmpeg, 30); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for k := 0; k < 8; k++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ready, err := mgr.EnsureVODSegment(9, &audioIdx, src, ffmpeg, 30, 3, 60*time.Second)
			if err != nil {
				errs <- err
				return
			}
			if !ready {
				errs <- fmt.Errorf("segment 3 not ready")
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
}
