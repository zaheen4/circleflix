package streaming

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
)

func TestFrameSlot(t *testing.T) {
	t.Parallel()
	cases := []struct {
		at   float64
		want int64
	}{
		{0, 0},
		{9.99, 0},
		{10, 10},
		{25, 20},
		{1799.9, 1790},
		{-5, 0},
	}
	for _, tc := range cases {
		if got := FrameSlot(tc.at); got != tc.want {
			t.Errorf("FrameSlot(%v) = %d, want %d", tc.at, got, tc.want)
		}
	}
}

// TestEnsureFrameSingleFlightFake: concurrent ensures for the same
// slot share one extraction; a different slot extracts again.
func TestEnsureFrameSingleFlightFake(t *testing.T) {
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
		"sleep 0.25\n" +
		"for last; do :; done\n" +
		"printf 'frame-bytes' > \"$last\"\n"
	fake := writeFakeHLS(t, dir, "ffmpeg-frame", script)

	mgr := NewManager(Options{CacheDir: filepath.Join(dir, "cache"), MaxBytes: 1 << 30})
	defer mgr.Shutdown(context.Background())

	const callers = 6
	paths := make([]string, callers)
	errs := make([]error, callers)
	var wg sync.WaitGroup
	for i := 0; i < callers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			paths[i], errs[i] = mgr.EnsureFrame(context.Background(), 71, src, fake, 25)
		}(i)
	}
	wg.Wait()
	for i := range errs {
		if errs[i] != nil {
			t.Fatalf("caller %d: %v", i, errs[i])
		}
		if paths[i] != paths[0] {
			t.Errorf("caller %d path = %q, want shared %q", i, paths[i], paths[0])
		}
	}
	if filepath.Base(paths[0]) != "frame-20.jpg" {
		t.Errorf("frame path = %q, want slot-quantised frame-20.jpg (25 -> 20)", paths[0])
	}
	if data, err := os.ReadFile(paths[0]); err != nil || string(data) != "frame-bytes" {
		t.Errorf("frame bytes = %q err=%v, want frame-bytes", data, err)
	}
	countInvocations := func() int {
		data, err := os.ReadFile(filepath.Join(dir, "invocations.log"))
		if err != nil {
			return 0
		}
		return strings.Count(strings.TrimSpace(string(data)), "invoke")
	}
	if got := countInvocations(); got != 1 {
		t.Errorf("invocations after concurrent ensures = %d, want 1", got)
	}

	// Cache hit: same slot again, still 1 invocation.
	if _, err := mgr.EnsureFrame(context.Background(), 71, src, fake, 29); err != nil {
		t.Fatal(err)
	}
	if got := countInvocations(); got != 1 {
		t.Errorf("invocations after cache hit = %d, want 1", got)
	}
	// Different slot generates again.
	p30, err := mgr.EnsureFrame(context.Background(), 71, src, fake, 30)
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Base(p30) != "frame-30.jpg" {
		t.Errorf("frame path = %q, want frame-30.jpg", p30)
	}
	if got := countInvocations(); got != 2 {
		t.Errorf("invocations after second slot = %d, want 2", got)
	}
}

// TestEnsureFrameRealFFmpeg extracts a real frame at slot 20 from a
// tiny lavfi clip and checks JPEG magic + scaled dimensions.
func TestEnsureFrameRealFFmpeg(t *testing.T) {
	t.Parallel()
	ffmpeg, ffprobe := requireFFmpeg(t)
	dir := t.TempDir()
	src := filepath.Join(dir, "clip.mkv")
	runCmd(t, ffmpeg, "-y",
		"-f", "lavfi", "-i", "testsrc2=duration=30:size=128x96:rate=10",
		"-f", "lavfi", "-i", "sine=frequency=440:duration=30",
		"-map", "0:v", "-map", "1:a",
		"-c:v", "libx264", "-c:a", "aac",
		src)

	mgr := NewManager(Options{CacheDir: filepath.Join(dir, "cache"), MaxBytes: 1 << 30})
	defer mgr.Shutdown(context.Background())
	dest, err := mgr.EnsureFrame(context.Background(), 72, src, ffmpeg, 25)
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Base(dest) != "frame-20.jpg" {
		t.Errorf("frame path = %q, want frame-20.jpg", dest)
	}
	data, err := os.ReadFile(dest)
	if err != nil {
		t.Fatal(err)
	}
	if len(data) < 3 || data[0] != 0xff || data[1] != 0xd8 || data[2] != 0xff {
		t.Errorf("frame is not JPEG magic: % x", data[:min(8, len(data))])
	}
	w, h, ok := probeImageDims(ffprobe, dest)
	if !ok || w != 320 || h != 240 {
		t.Errorf("frame dims = %dx%d ok=%v, want 320x240", w, h, ok)
	}
}

// TestEnsureExactFrameFake pins exact-mode semantics: millisecond
// seek (no 10s quantisation), no scale filter, content-addressed
// dest name, cache hits per exact timestamp.
func TestEnsureExactFrameFake(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fake ffmpeg is a POSIX shell script")
	}
	dir := t.TempDir()
	src := filepath.Join(dir, "src.mkv")
	if err := os.WriteFile(src, []byte("fake-media"), 0o644); err != nil {
		t.Fatal(err)
	}
	script := "#!/bin/sh\n" +
		"printf '%s\\n' \"$@\" > '" + dir + "/argv.log'\n" +
		"printf 'invoke\\n' >> '" + dir + "/invocations.log'\n" +
		"for last; do :; done\n" +
		"printf 'exact-bytes' > \"$last\"\n"
	fake := writeFakeHLS(t, dir, "ffmpeg-exact", script)
	mgr := NewManager(Options{CacheDir: filepath.Join(dir, "cache"), MaxBytes: 1 << 30})
	defer mgr.Shutdown(context.Background())

	dest, err := mgr.EnsureExactFrame(context.Background(), 73, src, fake, 25.5)
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Base(dest) != "frame-exact-25500.jpg" {
		t.Errorf("exact path = %q, want frame-exact-25500.jpg", dest)
	}
	argv, err := os.ReadFile(filepath.Join(dir, "argv.log"))
	if err != nil {
		t.Fatal(err)
	}
	joined := string(argv)
	if !strings.Contains(joined, "-ss\n25.500\n") {
		t.Errorf("argv missing millisecond seek -ss 25.500:\n%s", joined)
	}
	if strings.Contains(joined, "scale=320") {
		t.Errorf("exact extraction must not scale:\n%s", joined)
	}
	countInvocations := func() int {
		data, err := os.ReadFile(filepath.Join(dir, "invocations.log"))
		if err != nil {
			return 0
		}
		return strings.Count(strings.TrimSpace(string(data)), "invoke")
	}
	// Same exact timestamp: cache hit, no new invocation.
	if _, err := mgr.EnsureExactFrame(context.Background(), 73, src, fake, 25.5); err != nil {
		t.Fatal(err)
	}
	// Millisecond rounding: 25.5004 rounds to the same key.
	if _, err := mgr.EnsureExactFrame(context.Background(), 73, src, fake, 25.5004); err != nil {
		t.Fatal(err)
	}
	if got := countInvocations(); got != 1 {
		t.Errorf("invocations = %d, want 1 (cache hits)", got)
	}
	// A different millisecond extracts again.
	dest2, err := mgr.EnsureExactFrame(context.Background(), 73, src, fake, 25.501)
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Base(dest2) != "frame-exact-25501.jpg" {
		t.Errorf("exact path 2 = %q, want frame-exact-25501.jpg", dest2)
	}
	if got := countInvocations(); got != 2 {
		t.Errorf("invocations = %d, want 2", got)
	}
}

// TestEnsureExactFrameRealFFmpeg: full-resolution JPEG at the exact
// timestamp (no 320px thumbnail scale, no slot rounding).
func TestEnsureExactFrameRealFFmpeg(t *testing.T) {
	t.Parallel()
	ffmpeg, ffprobe := requireFFmpeg(t)
	dir := t.TempDir()
	src := filepath.Join(dir, "clip.mkv")
	runCmd(t, ffmpeg, "-y",
		"-f", "lavfi", "-i", "testsrc2=duration=30:size=128x96:rate=10",
		"-f", "lavfi", "-i", "sine=frequency=440:duration=30",
		"-map", "0:v", "-map", "1:a",
		"-c:v", "libx264", "-c:a", "aac",
		src)
	mgr := NewManager(Options{CacheDir: filepath.Join(dir, "cache"), MaxBytes: 1 << 30})
	defer mgr.Shutdown(context.Background())
	dest, err := mgr.EnsureExactFrame(context.Background(), 74, src, ffmpeg, 25.5)
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Base(dest) != "frame-exact-25500.jpg" {
		t.Errorf("exact path = %q, want frame-exact-25500.jpg", dest)
	}
	data, err := os.ReadFile(dest)
	if err != nil {
		t.Fatal(err)
	}
	if len(data) < 3 || data[0] != 0xff || data[1] != 0xd8 || data[2] != 0xff {
		t.Errorf("frame is not JPEG magic: % x", data[:min(8, len(data))])
	}
	w, h, ok := probeImageDims(ffprobe, dest)
	if !ok || w != 128 || h != 96 {
		t.Errorf("exact frame dims = %dx%d ok=%v, want full-res 128x96", w, h, ok)
	}
}
