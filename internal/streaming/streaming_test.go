package streaming

import (
	"context"
	"syscall"

	"fmt"

	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func requireFFmpeg(t *testing.T) (ffmpeg, ffprobe string) {
	t.Helper()
	ffmpegPath, err1 := exec.LookPath("ffmpeg")
	ffprobePath, err2 := exec.LookPath("ffprobe")
	if err1 != nil || err2 != nil {
		t.Skip("ffmpeg/ffprobe not available")
	}
	return ffmpegPath, ffprobePath
}

func runCmd(t *testing.T, name string, args ...string) {
	t.Helper()
	cmd := exec.Command(name, args...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%s %v: %v\n%s", name, args, err, out)
	}
}

// makeMKV creates an h264+aac+subrip clip via lavfi.
func makeMKV(t *testing.T, dir string) string {
	t.Helper()
	ffmpeg, _ := requireFFmpeg(t)
	srtPath := filepath.Join(dir, "subs.srt")
	if err := os.WriteFile(srtPath, []byte("1\n00:00:00,100 --> 00:00:00,900\nHello forced sub\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dir, "clip.mkv")
	runCmd(t, ffmpeg, "-y",
		"-f", "lavfi", "-i", "testsrc=duration=1:size=128x96:rate=5",
		"-f", "lavfi", "-i", "sine=frequency=440:duration=1",
		"-f", "srt", "-i", srtPath,
		"-map", "0:v", "-map", "1:a", "-map", "2:s",
		"-c:v", "libx264", "-c:a", "aac", "-c:s", "srt",
		"-metadata:s:s:0", "language=eng",
		"-metadata:s:s:0", "title=English forced test",
		out)
	return out
}

func makeNativeMP4(t *testing.T, dir string) string {
	t.Helper()
	ffmpeg, _ := requireFFmpeg(t)
	out := filepath.Join(dir, "clip.mp4")
	runCmd(t, ffmpeg, "-y",
		"-f", "lavfi", "-i", "testsrc=duration=1:size=128x96:rate=5",
		"-f", "lavfi", "-i", "sine=frequency=440:duration=1",
		"-map", "0:v", "-map", "1:a",
		"-c:v", "libx264", "-c:a", "aac", out)
	return out
}

func TestProbeTracksAndNative(t *testing.T) {
	t.Parallel()
	ffmpeg, ffprobe := requireFFmpeg(t)
	_ = ffmpeg
	dir := t.TempDir()
	mkv := makeMKV(t, dir)
	probe, err := ProbeDefault(context.Background(), &ffprobe, mkv)
	if err != nil {
		t.Fatal(err)
	}
	tracks := probe.Tracks()
	if len(tracks.Audio) != 1 || tracks.Audio[0].Codec != "aac" {
		t.Errorf("audio = %+v, want one aac", tracks.Audio)
	}
	if len(tracks.Subtitles) != 1 {
		t.Fatalf("subtitles = %+v, want 1", tracks.Subtitles)
	}
	sub := tracks.Subtitles[0]
	if sub.Language == nil || *sub.Language != "eng" {
		t.Errorf("sub language = %v, want eng", sub.Language)
	}
	if sub.Title == nil || *sub.Title != "English forced test" {
		t.Errorf("sub title = %v", sub.Title)
	}
	if sub.Convertible == nil || !*sub.Convertible {
		t.Errorf("sub convertible = %v, want true for srt", sub.Convertible)
	}
	if tracks.VideoCodec == nil || *tracks.VideoCodec != "h264" {
		t.Errorf("video codec = %v", tracks.VideoCodec)
	}
	if tracks.Container == nil || *tracks.Container != "mkv" {
		t.Errorf("container = %v, want mkv", tracks.Container)
	}
	if probe.IsBrowserNative() {
		t.Error("mkv reported browser-native")
	}
	native := makeNativeMP4(t, dir)
	probe2, err := ProbeDefault(context.Background(), &ffprobe, native)
	if err != nil {
		t.Fatal(err)
	}
	if !probe2.IsBrowserNative() {
		t.Error("h264+aac mp4 not reported browser-native")
	}
	if probe2.Container() == nil || *probe2.Container() != "mp4" {
		t.Errorf("container = %v, want mp4", probe2.Container())
	}
}

func TestEnsureRemuxProducesPlayableMP4(t *testing.T) {
	t.Parallel()
	ffmpeg, ffprobe := requireFFmpeg(t)
	dir := t.TempDir()
	src := makeMKV(t, dir)
	mgr := NewManager(Options{CacheDir: filepath.Join(dir, "cache"), MaxBytes: 100 * 1024 * 1024})
	probe, err := ProbeDefault(context.Background(), &ffprobe, src)
	if err != nil {
		t.Fatal(err)
	}
	audio, err := probe.PickAudio(nil)
	if err != nil || audio == nil {
		t.Fatalf("pick audio = %v, %v", audio, err)
	}
	final, err := mgr.EnsureRemux(context.Background(), 7, &audio.Index, src, ffmpeg, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(final); err != nil {
		t.Fatalf("remux output missing: %v", err)
	}
	remuxed, err := ProbeDefault(context.Background(), &ffprobe, final)
	if err != nil {
		t.Fatal(err)
	}
	if remuxed.Container() == nil || *remuxed.Container() != "mp4" {
		t.Errorf("remuxed container = %v, want mp4", remuxed.Container())
	}
	if vc := remuxed.VideoCodec(); vc == nil || *vc != "h264" {
		t.Errorf("remuxed video codec = %v, want h264 (stream copy)", vc)
	}
	audios := remuxed.Tracks().Audio
	if len(audios) != 1 || audios[0].Codec != "aac" {
		t.Errorf("remuxed audio = %+v, want one aac", audios)
	}
	// Cache hit: second ensure returns same path without error.
	again, err := mgr.EnsureRemux(context.Background(), 7, &audio.Index, src, ffmpeg, nil)
	if err != nil || again != final {
		t.Errorf("cache hit = %q, %v; want %q", again, err, final)
	}
	// Invalid audio index -> 422.
	if _, err := probe.PickAudio(int64Ptr(9999)); err == nil {
		t.Error("pick missing audio: want error")
	} else if herr, ok := err.(*Error); !ok || herr.Status != 422 {
		t.Errorf("pick missing audio err = %v, want 422", err)
	}
}

func TestManagerCapEvictionWatchedFirst(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	cacheDir := filepath.Join(dir, "cache")
	if err := os.MkdirAll(cacheDir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeSized := func(name string, size int, age time.Duration) {
		p := filepath.Join(cacheDir, name)
		if err := os.WriteFile(p, make([]byte, size), 0o644); err != nil {
			t.Fatal(err)
		}
		mtime := time.Now().Add(-age)
		_ = os.Chtimes(p, mtime, mtime)
	}
	writeSized("ep1-a1-111-60.mp4", 60, time.Hour)
	writeSized("ep2-a1-111-60.mp4", 60, 2*time.Hour)
	writeSized("ep3-a1-111-60.mp4", 60, time.Minute)
	mgr := NewManager(Options{CacheDir: cacheDir, MaxBytes: 100, MaxAgeSeconds: 365 * 24 * 3600})
	// Total 180 > cap 100: watched ep1 evicted first, then LRU ep2.
	mgr.EnforceCap("ep3-a1-111-60.mp4", []int64{1})
	if _, err := os.Stat(filepath.Join(cacheDir, "ep1-a1-111-60.mp4")); !os.IsNotExist(err) {
		t.Error("watched ep1 cache should be evicted first")
	}
	if _, err := os.Stat(filepath.Join(cacheDir, "ep2-a1-111-60.mp4")); !os.IsNotExist(err) {
		t.Error("LRU ep2 cache should be evicted second")
	}
	if _, err := os.Stat(filepath.Join(cacheDir, "ep3-a1-111-60.mp4")); err != nil {
		t.Error("keep file must survive cap enforcement")
	}
}

func TestManagerSweepExpiredAndPartials(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	cacheDir := filepath.Join(dir, "cache")
	if err := os.MkdirAll(cacheDir, 0o755); err != nil {
		t.Fatal(err)
	}
	old := filepath.Join(cacheDir, "ep9-a1-1-10.mp4")
	if err := os.WriteFile(old, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	oldTime := time.Now().Add(-2 * time.Hour)
	_ = os.Chtimes(old, oldTime, oldTime)
	partial := filepath.Join(cacheDir, "ep9-a1-1-10.mp4.partial")
	if err := os.WriteFile(partial, []byte("partial"), 0o644); err != nil {
		t.Fatal(err)
	}
	mgr := NewManager(Options{CacheDir: cacheDir, MaxBytes: 1 << 30, MaxAgeSeconds: 3600})
	if _, err := os.Stat(partial); !os.IsNotExist(err) {
		t.Error("startup sweep must remove .partial files")
	}
	if _, err := os.Stat(old); !os.IsNotExist(err) {
		t.Error("expired cache file must be swept at startup")
	}
	_ = mgr
}

func TestPrepareFlowAndCancel(t *testing.T) {
	t.Parallel()
	ffmpeg, _ := requireFFmpeg(t)
	dir := t.TempDir()
	src := makeMKV(t, dir)
	mgr := NewManager(Options{CacheDir: filepath.Join(dir, "cache"), MaxBytes: 100 * 1024 * 1024})
	defer mgr.Shutdown(context.Background())
	name, err := mgr.StartPrepare(5, int64Ptr(1), src, ffmpeg, 1)
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		st := mgr.StatusForName(name)
		if st.State == "done" {
			break
		}
		if st.State == "error" {
			t.Fatalf("prepare error state: %+v", st)
		}
		time.Sleep(20 * time.Millisecond)
	}
	st := mgr.StatusForName(name)
	if st.State != "done" || st.Percent == nil || *st.Percent != 100 {
		t.Errorf("final prepare status = %+v, want done/100", st)
	}
	// Cancel a freshly started prepare for a different key.
	name2, err := mgr.StartPrepare(6, int64Ptr(1), src, ffmpeg, 1)
	if err != nil {
		t.Fatal(err)
	}
	cancelled := mgr.CancelPrepareName(context.Background(), name2)
	if cancelled.State != "done" && cancelled.State != "cancelled" {
		t.Errorf("cancelled prepare state = %+v, want settled cancelled/done", cancelled)
	}
	partials, _ := filepath.Glob(filepath.Join(mgr.CacheDir, "*.partial"))
	if len(partials) != 0 {
		t.Errorf("partial files remain after prepare/cancel: %v", partials)
	}
}

func TestSubtitleExtraction(t *testing.T) {
	t.Parallel()
	ffmpeg, ffprobe := requireFFmpeg(t)
	dir := t.TempDir()
	src := makeMKV(t, dir)
	probe, err := ProbeDefault(context.Background(), &ffprobe, src)
	if err != nil {
		t.Fatal(err)
	}
	var subIndex int64 = -1
	for _, st := range probe.Streams {
		if st.CodecType == "subtitle" {
			subIndex = st.Index
		}
	}
	if subIndex < 0 {
		t.Fatal("no subtitle stream in fixture")
	}
	mgr := NewManager(Options{CacheDir: filepath.Join(dir, "cache")})
	body, err := mgr.ExtractSubtitles(context.Background(), ffmpeg, src, subIndex, 3)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(strings.TrimLeft(string(body), " \t\r\n"), "WEBVTT") {
		t.Errorf("vtt body = %q, want WEBVTT header", body[:min(40, len(body))])
	}
	if !strings.Contains(string(body), "Hello forced sub") {
		t.Errorf("vtt body missing cue text: %q", body)
	}
	// Audio index extraction must fail as 422 (not WEBVTT).
	if _, err := mgr.ExtractSubtitles(context.Background(), ffmpeg, src, 1, 3); err == nil {
		t.Error("extract audio as subtitles: want error")
	}
}

func TestMachineDefaultCapBounds(t *testing.T) {
	t.Parallel()
	cap := MachineDefaultCap(t.TempDir())
	if cap < 0 || cap > DefaultCapCeiling {
		t.Errorf("machine cap = %d outside [0,%d]", cap, DefaultCapCeiling)
	}
	if cap == 0 {
		t.Error("machine cap must be positive on a real filesystem")
	}
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}

func TestExtractSubtitlesOversizeTerminatesChild(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fake ffmpeg is a POSIX shell script")
	}
	t.Parallel()
	dir := t.TempDir()
	pidFile := filepath.Join(dir, "ffmpeg.pid")
	script := filepath.Join(dir, "fake-ffmpeg")
	content := "#!/bin/sh\necho $$ > " + pidFile + "\nexec head -c 3000000 /dev/zero\n"
	if err := os.WriteFile(script, []byte(content), 0o755); err != nil {
		t.Fatal(err)
	}
	src := filepath.Join(dir, "in.mkv")
	if err := os.WriteFile(src, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	mgr := NewManager(Options{CacheDir: filepath.Join(dir, "cache")})
	start := time.Now()
	_, err := mgr.ExtractSubtitles(context.Background(), script, src, 2, 9)
	elapsed := time.Since(start)
	if err == nil {
		t.Fatal("oversize extraction: want error, got nil")
	}
	herr, ok := err.(*Error)
	if !ok || herr.Status != 422 || herr.Detail != "Could not convert subtitle track to WebVTT" {
		t.Fatalf("oversize err = %v, want 422 convert detail", err)
	}
	if elapsed > 5*time.Second {
		t.Errorf("oversize extraction took %v, want prompt termination", elapsed)
	}
	mgr.mu.Lock()
	procs := len(mgr.procs)
	mgr.mu.Unlock()
	if procs != 0 {
		t.Errorf("child registry holds %d procs after oversize abort, want 0", procs)
	}
	if data, err := os.ReadFile(pidFile); err == nil {
		var pid int
		if _, err := fmt.Sscanf(strings.TrimSpace(string(data)), "%d", &pid); err == nil && pid > 0 {
			if procAlive(pid) {
				t.Errorf("ffmpeg child pid %d still alive after oversize abort", pid)
			}
		}
	}
}

func TestExtractSubtitlesTimeoutTerminatesChild(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fake ffmpeg is a POSIX shell script")
	}
	t.Parallel()
	dir := t.TempDir()
	script := filepath.Join(dir, "fake-ffmpeg-slow")
	content := "#!/bin/sh\nexec sleep 30\n"
	if err := os.WriteFile(script, []byte(content), 0o755); err != nil {
		t.Fatal(err)
	}
	src := filepath.Join(dir, "in.mkv")
	if err := os.WriteFile(src, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	mgr := NewManager(Options{CacheDir: filepath.Join(dir, "cache")})
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := mgr.ExtractSubtitles(ctx, script, src, 2, 9)
	if err == nil {
		t.Fatal("timeout extraction: want error, got nil")
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Errorf("timeout extraction took %v, want prompt return", elapsed)
	}
	mgr.mu.Lock()
	procs := len(mgr.procs)
	mgr.mu.Unlock()
	if procs != 0 {
		t.Errorf("child registry holds %d procs after timeout, want 0", procs)
	}
}

func procAlive(pid int) bool {
	proc, err := os.FindProcess(pid)
	if err != nil {
		return false
	}
	return proc.Signal(syscall.Signal(0)) == nil
}

// TestStartPrepareBoundsConcurrency pins the background-remux
// semaphore: with 4 prepares queued and a 300ms fake ffmpeg, at
// most maxConcurrentPrepares remuxes run at once, and all four
// still complete.
func TestStartPrepareBoundsConcurrency(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fake ffmpeg is a POSIX shell script")
	}
	dir := t.TempDir()
	workDir := filepath.Join(dir, "fakeff")
	if err := os.MkdirAll(filepath.Join(workDir, "active"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FAKEFF_DIR", workDir)
	script := "#!/bin/sh\n" +
		"mkdir -p \"$FAKEFF_DIR/active\"\n" +
		"touch \"$FAKEFF_DIR/active/$$\"\n" +
		"ls \"$FAKEFF_DIR/active\" | wc -l >> \"$FAKEFF_DIR/log\"\n" +
		"sleep 0.3\n" +
		"for last; do :; done\n" +
		"printf 'x' > \"$last\"\n" +
		"rm -f \"$FAKEFF_DIR/active/$$\"\n"
	fake := filepath.Join(dir, "ffmpeg-fake")
	if err := os.WriteFile(fake, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	mgr := NewManager(Options{CacheDir: filepath.Join(dir, "cache"), MaxBytes: 1 << 30})
	names := make([]string, 0, 4)
	for i := 1; i <= 4; i++ {
		src := filepath.Join(dir, fmt.Sprintf("src%d.bin", i))
		if err := os.WriteFile(src, []byte(strings.Repeat("v", i)), 0o644); err != nil {
			t.Fatal(err)
		}
		name, err := mgr.StartPrepare(int64(i), nil, src, fake, 100)
		if err != nil {
			t.Fatal(err)
		}
		names = append(names, name)
	}

	deadline := time.Now().Add(10 * time.Second)
	for {
		done := 0
		mgr.mu.Lock()
		for _, name := range names {
			if st := mgr.state[name]; st != nil && st.State == "done" {
				done++
			}
		}
		mgr.mu.Unlock()
		if done == len(names) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("only %d/%d prepares done by deadline", done, len(names))
		}
		time.Sleep(50 * time.Millisecond)
	}

	logData, err := os.ReadFile(filepath.Join(workDir, "log"))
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
		t.Errorf("max concurrent remuxes = %d, want <= %d", maxSeen, maxConcurrentPrepares)
	}
	if maxSeen < 2 {
		t.Errorf("max concurrent remuxes = %d, want >= 2 (pool should overlap)", maxSeen)
	}
}

// TestManagerServedGraceLease pins the post-serve lease: an HLS dir
// touched within the grace window (actively being played between
// segment requests) survives cap enforcement AND expiry sweep even
// though it is the oldest/LRU candidate and past MaxAge, while an
// unserved older entry is evicted/swept as before.
func TestManagerServedGraceLease(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	cacheDir := filepath.Join(dir, "cache")
	hlsDir := filepath.Join(cacheDir, "hls", "ep9-anone-111-60.hls")
	if err := os.MkdirAll(hlsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeAged := func(p string, size int, age time.Duration) {
		if err := os.WriteFile(p, make([]byte, size), 0o644); err != nil {
			t.Fatal(err)
		}
		mtime := time.Now().Add(-age)
		_ = os.Chtimes(p, mtime, mtime)
	}
	// Played 5 minutes ago (inside the 10-minute grace), but the
	// OLDEST entry overall and past a 60s MaxAge.
	writeAged(filepath.Join(hlsDir, "seg-0000.m4s"), 60, 5*time.Minute)
	writeAged(filepath.Join(cacheDir, "ep8-a1-111-60.mp4"), 60, time.Hour)
	writeAged(filepath.Join(cacheDir, "ep7-a1-111-60.mp4"), 60, 3*time.Minute)
	mgr := NewManager(Options{CacheDir: cacheDir, MaxBytes: 100, MaxAgeSeconds: 60})
	defer mgr.Shutdown(context.Background())

	// Cap: total 180 > 100. Without the lease the HLS dir (oldest)
	// would be evicted first; with it, ep8 (1h, unleased) goes and
	// the loop stops (total 120... still >100, then ep7 at 3min is
	// ALSO inside grace, so nothing more can go this round).
	mgr.EnforceCap("ep7-a1-111-60.mp4", nil)
	if _, err := os.Stat(hlsDir); err != nil {
		t.Error("recently-served HLS dir must survive cap enforcement (lease)")
	}
	if _, err := os.Stat(filepath.Join(cacheDir, "ep8-a1-111-60.mp4")); !os.IsNotExist(err) {
		t.Error("unleased expired ep8 should be evicted/swept")
	}

	// Sweep with a tiny MaxAge must also lease-protect the HLS dir
	// (5min old > 60s age limit, but inside the serve grace).
	mgr.SweepExpired("")
	if _, err := os.Stat(hlsDir); err != nil {
		t.Error("recently-served HLS dir must survive expiry sweep (lease)")
	}
}
