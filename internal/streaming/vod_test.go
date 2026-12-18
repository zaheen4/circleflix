package streaming

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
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
		"#EXT-X-DISCONTINUITY",
		`#EXT-X-MAP:URI="init-seg00001.mp4"`,
		"#EXTINF:5.500000,",
		"seg-00001.m4s",
		"#EXT-X-DISCONTINUITY",
		`#EXT-X-MAP:URI="init-seg00002.mp4"`,
		"#EXTINF:5.000000,",
		"seg-00002.m4s",
		"#EXT-X-DISCONTINUITY",
		`#EXT-X-MAP:URI="init-seg00003.mp4"`,
		"#EXTINF:5.000000,",
		"seg-00003.m4s",
		"#EXT-X-ENDLIST",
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
	out, perr := exec.Command(ffprobe, "-v", "error", "-show_entries", "format=duration", "-of", "csv=p=0", concat).Output()
	if perr != nil {
		t.Fatalf("ffprobe segment: %v", perr)
	}
	gotDur, _ := strconv.ParseFloat(strings.TrimSpace(string(out)), 64)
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
	if maps := strings.Count(text, "#EXT-X-MAP:"); maps != len(grid) {
		t.Errorf("playlist MAP count = %d, want %d (one per segment)", maps, len(grid))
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
