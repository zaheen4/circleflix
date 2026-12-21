package playback

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

// TestRealMPVSpawnIPCResponsive spawns a real mpv via defaultSpawn and
// verifies its IPC socket answers get_property promptly. Guards the
// held-open stdin pipe: with /dev/null stdin mpv stalls at startup
// and never replies. Opt-in because it needs a display (Xvfb works):
//
//	RUN_REAL_MPV_TEST=1 DISPLAY=:99 go test ./internal/playback/ -run TestRealMPVSpawnIPCResponsive
func TestRealMPVSpawnIPCResponsive(t *testing.T) {
	if os.Getenv("RUN_REAL_MPV_TEST") != "1" {
		t.Skip("set RUN_REAL_MPV_TEST=1 to run against a real mpv binary")
	}
	mpv, err := exec.LookPath("mpv")
	if err != nil {
		t.Skipf("mpv not on PATH: %v", err)
	}
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skipf("ffmpeg not on PATH: %v", err)
	}
	root := t.TempDir()
	media := filepath.Join(root, "clip.mkv")
	gen := exec.Command(ffmpeg, "-y", "-v", "error",
		"-f", "lavfi", "-i", "testsrc2=size=320x180:rate=10:duration=6",
		"-f", "lavfi", "-i", "sine=frequency=440:sample_rate=48000:duration=6",
		"-map", "0:v:0", "-map", "1:a:0",
		"-c:v", "libx264", "-preset", "ultrafast", "-pix_fmt", "yuv420p",
		"-c:a", "aac", "-shortest", media)
	if out, err := gen.CombinedOutput(); err != nil {
		t.Fatalf("generating clip: %v\n%s", err, out)
	}

	sock, err := MPVSocketPath()
	if err != nil {
		t.Fatal(err)
	}
	proc, err := defaultSpawn([]string{mpv, "--input-ipc-server=" + sock, "--start=2", media})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = proc.Terminate()
		done := make(chan struct{})
		go func() {
			_ = proc.Wait()
			close(done)
		}()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			_ = proc.Kill()
			<-done
		}
	}()

	client := &MPVClient{SocketPath: sock}
	deadline := time.Now().Add(20 * time.Second)
	for {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		pos, err := client.Position(ctx)
		cancel()
		if err == nil && pos.Position != nil {
			if *pos.Position < 1.5 {
				t.Fatalf("time-pos = %v, want playback near --start=2", *pos.Position)
			}
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("mpv IPC never answered time-pos (last err: %v)", err)
		}
		time.Sleep(500 * time.Millisecond)
	}
}
