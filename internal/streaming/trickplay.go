package streaming

import (
	"context"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
)

// TrickplayLayout resolves the trickplay name + dir for a source
// file. The name is audio-independent (CacheName with nil audio,
// .mp4 trimmed) so all audio selections share one sprite set.
func (m *Manager) TrickplayLayout(episodeID int64, sourcePath string) (string, string, error) {
	info, err := os.Stat(sourcePath)
	if err != nil {
		return "", "", httpError(404, "Downloaded file not found on disk")
	}
	name := strings.TrimSuffix(CacheName(episodeID, nil, info.ModTime().UnixNano(), info.Size()), ".mp4")
	return name, filepath.Join(m.CacheDir, "trickplay", name), nil
}

func (m *Manager) acquireTrickSlot(ctx context.Context) bool {
	if m.trickSem == nil {
		return true
	}
	select {
	case m.trickSem <- struct{}{}:
		return true
	case <-ctx.Done():
		return false
	}
}

func (m *Manager) releaseTrickSlot() {
	if m.trickSem == nil {
		return
	}
	select {
	case <-m.trickSem:
	default:
	}
}

// EnsureTrickplay starts background sprite generation for the
// episode's source unless a finished storyboard already exists or
// generation is already in flight (single-flight per name), and
// returns the trickplay dir. It never blocks on generation: callers
// serve 503 until storyboard.vtt appears (written atomically only
// on successful completion).
func (m *Manager) EnsureTrickplay(episodeID int64, sourcePath, ffmpeg, ffprobe string, durationSeconds float64, videoWidth, videoHeight int) (string, error) {
	name, dir, err := m.TrickplayLayout(episodeID, sourcePath)
	if err != nil {
		return "", err
	}
	if _, err := os.Stat(filepath.Join(dir, "storyboard.vtt")); err == nil {
		return dir, nil
	}
	m.trickMu.Lock()
	if m.trickInflight == nil {
		m.trickInflight = map[string]struct{}{}
	}
	if _, running := m.trickInflight[name]; running {
		m.trickMu.Unlock()
		return dir, nil
	}
	m.trickInflight[name] = struct{}{}
	m.trickMu.Unlock()

	ctx := m.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	go m.runTrickplay(ctx, name, dir, sourcePath, ffmpeg, ffprobe, durationSeconds, videoWidth, videoHeight)
	return dir, nil
}

func (m *Manager) finishTrickplay(name string) {
	m.trickMu.Lock()
	delete(m.trickInflight, name)
	m.trickMu.Unlock()
}

// runTrickplay is the single-flight generation goroutine: acquires
// the 1-wide trick semaphore, cleans stale partials, runs ffmpeg
// tile extraction, then builds + atomically writes the storyboard.
func (m *Manager) runTrickplay(ctx context.Context, name, dir, sourcePath, ffmpeg, ffprobe string, durationSeconds float64, videoWidth, videoHeight int) {
	defer m.finishTrickplay(name)
	if !m.acquireTrickSlot(ctx) {
		return
	}
	defer m.releaseTrickSlot()
	m.MarkActive(name)
	defer m.UnmarkActive(name)

	if err := os.RemoveAll(dir); err != nil {
		m.log().Warn("trickplay: could not clean dir", "name", name, "error", err)
		return
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		m.log().Warn("trickplay: could not create dir", "name", name, "error", err)
		return
	}
	capSprites := 9999
	if durationSeconds > 0 {
		capSprites = int(math.Ceil(durationSeconds/1000)) + 1
	}
	argv := []string{ffmpeg, "-y", "-i", sourcePath, "-an",
		"-vf", "fps=1/10,scale=160:-1,tile=10x10",
		"-frames:v", strconv.Itoa(capSprites),
		filepath.Join(dir, "sprite-%03d.jpg")}
	rc, err := m.execFFmpeg(ctx, argv, "trickplay:"+name, nil)
	if err != nil || rc != 0 {
		m.log().Warn("trickplay generation failed", "name", name, "exit_code", rc, "error", err)
		return
	}
	sprites, err := countSprites(dir)
	if err != nil || sprites == 0 {
		m.log().Warn("trickplay: no sprites produced", "name", name, "error", err)
		return
	}
	thumbW, thumbH := m.trickThumbDims(dir, ffprobe, videoWidth, videoHeight)
	storyboard := BuildStoryboardVTT(sprites*100, durationSeconds, thumbW, thumbH)
	storyboardPath := filepath.Join(dir, "storyboard.vtt")
	if err := writeStoryboardAtomic(storyboardPath, storyboard); err != nil {
		m.log().Warn("trickplay: could not write storyboard", "name", name, "error", err)
		return
	}
	m.log().Info("trickplay generated", "name", name, "sprites", sprites)
}

// writeStoryboardAtomic writes via temp file in the same dir +
// rename, so readers only ever see a complete storyboard or none.
func writeStoryboardAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".storyboard-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer func() { _ = os.Remove(tmpName) }()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpName, path)
}

func countSprites(dir string) (int, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return 0, err
	}
	n := 0
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "sprite-") && strings.HasSuffix(e.Name(), ".jpg") {
			n++
		}
	}
	return n, nil
}

// trickThumbDims probes sprite-001.jpg for tile dimensions
// (sprite is 10x10 tiles); any probe failure falls back to the
// source dimensions scaled to 160 wide (even-rounded height).
func (m *Manager) trickThumbDims(dir, ffprobe string, videoWidth, videoHeight int) (int, int) {
	if ffprobe != "" {
		if w, h, ok := probeImageDims(ffprobe, filepath.Join(dir, "sprite-001.jpg")); ok && w >= 10 && h >= 10 {
			return w / 10, h / 10
		}
	}
	thumbH := 90
	if videoWidth > 0 && videoHeight > 0 {
		thumbH = int(float64(videoHeight)*160/float64(videoWidth) + 0.5)
		thumbH = (thumbH / 2) * 2
		if thumbH < 2 {
			thumbH = 2
		}
	}
	return 160, thumbH
}

func probeImageDims(ffprobe, path string) (int, int, bool) {
	cmd := exec.Command(ffprobe, "-v", "error", "-select_streams", "v:0",
		"-show_entries", "stream=width,height", "-of", "csv=p=0", path)
	out, err := cmd.Output()
	if err != nil {
		return 0, 0, false
	}
	parts := strings.Split(strings.TrimSpace(string(out)), ",")
	if len(parts) != 2 {
		return 0, 0, false
	}
	w, err1 := strconv.Atoi(strings.TrimSpace(parts[0]))
	h, err2 := strconv.Atoi(strings.TrimSpace(parts[1]))
	if err1 != nil || err2 != nil || w <= 0 || h <= 0 {
		return 0, 0, false
	}
	return w, h, true
}

// BuildStoryboardVTT renders the seek-preview storyboard: one cue
// per sampled frame (every 10s), sprite rollover every 100 tiles.
// ffmpeg tile output names sprites sprite-001.jpg, sprite-002.jpg,
// ... so cue i references sprite-(i/100+1). With duration > 0 cues
// stop at start >= duration and the last cue clamps to duration;
// with duration == 0 exactly totalFrames cues are emitted.
func BuildStoryboardVTT(totalFrames int, durationSeconds float64, thumbW, thumbH int) []byte {
	var b strings.Builder
	b.WriteString("WEBVTT\n\n")
	for i := 0; i < totalFrames; i++ {
		start := float64(i * 10)
		if durationSeconds > 0 && start >= durationSeconds {
			break
		}
		end := start + 10
		if durationSeconds > 0 && end > durationSeconds {
			end = durationSeconds
		}
		pos := i % 100
		x := (pos % 10) * thumbW
		y := (pos / 10) * thumbH
		fmt.Fprintf(&b, "%s --> %s\n", formatVTTTimestampSec(start), formatVTTTimestampSec(end))
		fmt.Fprintf(&b, "sprite-%03d.jpg#xywh=%d,%d,%d,%d\n\n", i/100+1, x, y, thumbW, thumbH)
	}
	return []byte(b.String())
}

// formatVTTTimestampSec formats fractional seconds as HH:MM:SS.mmm
// by way of the millisecond helper used by ShiftWebVTT.
func formatVTTTimestampSec(sec float64) string {
	return formatVTTTimestamp(int64(math.Round(sec * 1000)))
}
