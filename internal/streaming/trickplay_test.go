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

func TestBuildStoryboardVTT(t *testing.T) {
	t.Parallel()

	t.Run("three cues clamped to duration", func(t *testing.T) {
		t.Parallel()
		got := string(BuildStoryboardVTT(100, 25, 160, 90))
		want := "WEBVTT\n\n" +
			"00:00:00.000 --> 00:00:10.000\nsprite-001.jpg#xywh=0,0,160,90\n\n" +
			"00:00:10.000 --> 00:00:20.000\nsprite-001.jpg#xywh=160,0,160,90\n\n" +
			"00:00:20.000 --> 00:00:25.000\nsprite-001.jpg#xywh=320,0,160,90\n\n"
		if got != want {
			t.Errorf("storyboard:\n got %q\nwant %q", got, want)
		}
	})

	t.Run("row boundary wraps y", func(t *testing.T) {
		t.Parallel()
		got := string(BuildStoryboardVTT(11, 0, 160, 90))
		wantCue := "00:01:40.000 --> 00:01:50.000\nsprite-001.jpg#xywh=0,90,160,90"
		if !strings.Contains(got, wantCue) {
			t.Errorf("storyboard missing row-boundary cue %q:\n%s", wantCue, got)
		}
	})

	t.Run("sprite rollover at frame 100", func(t *testing.T) {
		t.Parallel()
		got := string(BuildStoryboardVTT(101, 0, 160, 90))
		wantCue := "00:16:40.000 --> 00:16:50.000\nsprite-002.jpg#xywh=0,0,160,90"
		if !strings.Contains(got, wantCue) {
			t.Errorf("storyboard missing rollover cue %q", wantCue)
		}
		if n := strings.Count(got, "#xywh="); n != 101 {
			t.Errorf("cue count = %d, want 101 (duration 0 uncapped)", n)
		}
	})

	t.Run("duration zero uses totalFrames exactly", func(t *testing.T) {
		t.Parallel()
		got := string(BuildStoryboardVTT(3, 0, 160, 90))
		if n := strings.Count(got, "#xywh="); n != 3 {
			t.Errorf("cue count = %d, want 3", n)
		}
		if !strings.HasPrefix(got, "WEBVTT\n\n") {
			t.Errorf("storyboard missing WEBVTT header: %q", got[:min(20, len(got))])
		}
	})
}

// TestEnsureTrickplaySingleFlight pins one generation for concurrent
// ensures: 6 goroutines, fake ffmpeg logs invocations and sleeps;
// exactly one invocation runs, all callers get the same dir, and the
// storyboard lands (probe fallback dims: fake sprite is not a real
// image and ffprobe is passed empty).
func TestEnsureTrickplaySingleFlight(t *testing.T) {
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
		"tdir=$(dirname \"$last\")\n" +
		"sleep 0.3\n" +
		"printf 'notajpeg1' > \"$tdir/sprite-001.jpg\"\n" +
		"printf 'notajpeg2' > \"$tdir/sprite-002.jpg\"\n"
	fake := writeFakeHLS(t, dir, "ffmpeg-trick", script)

	mgr := NewManager(Options{CacheDir: filepath.Join(dir, "cache"), MaxBytes: 1 << 30})
	defer mgr.Shutdown(context.Background())

	const callers = 6
	dirs := make([]string, callers)
	errs := make([]error, callers)
	var wg sync.WaitGroup
	for i := 0; i < callers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			dirs[i], errs[i] = mgr.EnsureTrickplay(61, src, fake, "", 30, 1920, 1080)
		}(i)
	}
	wg.Wait()
	for i := range errs {
		if errs[i] != nil {
			t.Fatalf("caller %d: %v", i, errs[i])
		}
		if dirs[i] != dirs[0] {
			t.Errorf("caller %d dir = %q, want shared %q", i, dirs[i], dirs[0])
		}
	}

	storyboardPath := filepath.Join(dirs[0], "storyboard.vtt")
	deadline := time.Now().Add(10 * time.Second)
	var content []byte
	var err error
	for time.Now().Before(deadline) {
		content, err = os.ReadFile(storyboardPath)
		if err == nil {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if err != nil {
		t.Fatalf("storyboard never appeared: %v", err)
	}
	if !strings.Contains(string(content), "sprite-001.jpg#xywh=0,0,160,90") {
		t.Errorf("storyboard first cue wrong (fallback dims 1920x1080 -> 160x90):\n%s", content)
	}
	if n := strings.Count(string(content), "#xywh="); n != 3 {
		t.Errorf("cue count = %d, want 3 (duration 30 clamps)", n)
	}

	// Second ensure after completion: no new invocation.
	if _, err := mgr.EnsureTrickplay(61, src, fake, "", 30, 1920, 1080); err != nil {
		t.Fatal(err)
	}
	logData, err := os.ReadFile(filepath.Join(dir, "invocations.log"))
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Count(strings.TrimSpace(string(logData)), "invoke"); got != 1 {
		t.Errorf("ffmpeg invocations = %d, want exactly 1 (log %q)", got, logData)
	}
}
