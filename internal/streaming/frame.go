package streaming

import (
	"context"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
)

// FrameSlot quantises a timestamp to its 10s slot (floor). Negative
// or NaN inputs clamp to 0; handlers reject them before this point.
func FrameSlot(at float64) int64 {
	if at <= 0 || math.IsNaN(at) || math.IsInf(at, 0) {
		return 0
	}
	return int64(math.Floor(at/10)) * 10
}

// FrameLayout resolves the on-demand frame dir for a source file:
// <CacheDir>/frames/<stem>/ where the stem is the audio-independent
// trickplay-style name (CacheName minus .mp4), so all audio
// selections share one frame cache.
func (m *Manager) FrameLayout(episodeID int64, sourcePath string) (string, string, error) {
	return m.stemLayout(episodeID, sourcePath, "frames")
}

// stemLayout is the shared audio-independent layout behind
// TrickplayLayout and FrameLayout.
func (m *Manager) stemLayout(episodeID int64, sourcePath, subdir string) (string, string, error) {
	info, err := os.Stat(sourcePath)
	if err != nil {
		return "", "", httpError(404, "Downloaded file not found on disk")
	}
	name := strings.TrimSuffix(CacheName(episodeID, nil, info.ModTime().UnixNano(), info.Size()), ".mp4")
	return name, filepath.Join(m.CacheDir, subdir, name), nil
}

// acquireFrameSlot bounds concurrent frame extractions to the
// frameSem capacity (2-wide; nil sem on literal-constructed
// managers means unbounded, mirroring trickplay's nil handling).
func (m *Manager) acquireFrameSlot(ctx context.Context) bool {
	if m.frameSem == nil {
		return true
	}
	select {
	case m.frameSem <- struct{}{}:
		return true
	case <-ctx.Done():
		return false
	}
}

func (m *Manager) releaseFrameSlot() {
	if m.frameSem == nil {
		return
	}
	select {
	case <-m.frameSem:
	default:
	}
}

// EnsureFrame returns the cached frame file for (source, slot),
// extracting it synchronously on a cache miss. Concurrent requests
// for the same slot single-flight on one ffmpeg run (keyed by the
// destination path); followers wait for the leader and then serve
// the file, or re-claim if the leader failed. Extraction failure
// returns a 502 streaming error and caches nothing.
func (m *Manager) EnsureFrame(ctx context.Context, episodeID int64, sourcePath, ffmpeg string, slot int64) (string, error) {
	if slot > 0 {
		slot = (slot / 10) * 10
	} else {
		slot = 0
	}
	name, dir, err := m.FrameLayout(episodeID, sourcePath)
	if err != nil {
		return "", err
	}
	dest := filepath.Join(dir, fmt.Sprintf("frame-%d.jpg", slot))
	if _, err := os.Stat(dest); err == nil {
		return dest, nil
	}
	for {
		m.frameMu.Lock()
		if m.frameInflight == nil {
			m.frameInflight = map[string]chan struct{}{}
		}
		if done, running := m.frameInflight[dest]; running {
			m.frameMu.Unlock()
			select {
			case <-done:
				if _, err := os.Stat(dest); err == nil {
					return dest, nil
				}
				continue // leader failed; re-claim as the next leader
			case <-ctx.Done():
				return "", ctx.Err()
			}
		}
		done := make(chan struct{})
		m.frameInflight[dest] = done
		m.frameMu.Unlock()

		if !m.acquireFrameSlot(ctx) {
			m.frameMu.Lock()
			delete(m.frameInflight, dest)
			m.frameMu.Unlock()
			close(done)
			return "", ctx.Err()
		}
		err := m.extractFrame(ctx, name, dir, dest, sourcePath, ffmpeg, slot)
		m.releaseFrameSlot()

		m.frameMu.Lock()
		delete(m.frameInflight, dest)
		m.frameMu.Unlock()
		close(done)
		if err != nil {
			return "", err
		}
		return dest, nil
	}
}

// EnsureExactFrame returns the cached full-resolution frame at an
// exact timestamp (millisecond precision, for user-saved screenshots)
// , extracting it synchronously on a miss. Unlike EnsureFrame it
// does not quantise to 10s slots and applies no scale filter; the
// file is content-addressed by its millisecond timestamp
// (frame-exact-<ms>.jpg), so repeat captures of the same frame hit
// the cache. Same single-flight + failure semantics as EnsureFrame.
func (m *Manager) EnsureExactFrame(ctx context.Context, episodeID int64, sourcePath, ffmpeg string, atSeconds float64) (string, error) {
	if atSeconds < 0 || math.IsNaN(atSeconds) || math.IsInf(atSeconds, 0) {
		atSeconds = 0
	}
	ms := int64(math.Round(atSeconds * 1000))
	name, dir, err := m.FrameLayout(episodeID, sourcePath)
	if err != nil {
		return "", err
	}
	dest := filepath.Join(dir, fmt.Sprintf("frame-exact-%d.jpg", ms))
	if _, err := os.Stat(dest); err == nil {
		return dest, nil
	}
	for {
		m.frameMu.Lock()
		if m.frameInflight == nil {
			m.frameInflight = map[string]chan struct{}{}
		}
		if done, running := m.frameInflight[dest]; running {
			m.frameMu.Unlock()
			select {
			case <-done:
				if _, err := os.Stat(dest); err == nil {
					return dest, nil
				}
				continue
			case <-ctx.Done():
				return "", ctx.Err()
			}
		}
		done := make(chan struct{})
		m.frameInflight[dest] = done
		m.frameMu.Unlock()

		if !m.acquireFrameSlot(ctx) {
			m.frameMu.Lock()
			delete(m.frameInflight, dest)
			m.frameMu.Unlock()
			close(done)
			return "", ctx.Err()
		}
		err := m.extractFrameFile(ctx, name, dir, dest, sourcePath, ffmpeg,
			fmt.Sprintf("%.3f", float64(ms)/1000), false, fmt.Sprintf("frame-exact:%s:%d", name, ms))
		m.releaseFrameSlot()

		m.frameMu.Lock()
		delete(m.frameInflight, dest)
		m.frameMu.Unlock()
		close(done)
		if err != nil {
			return "", err
		}
		return dest, nil
	}
}

// extractFrame runs one input-seek single-frame extraction into a
// temp file in dir, then renames it into place atomically. seekArg
// is the -ss argument (whole seconds for slots, millisecond
// precision for exact frames); scale320 applies the trickplay
// thumbnail filter instead of full-resolution output.
func (m *Manager) extractFrame(ctx context.Context, name, dir, dest, sourcePath, ffmpeg string, slot int64) error {
	return m.extractFrameFile(ctx, name, dir, dest, sourcePath, ffmpeg,
		fmt.Sprintf("%d", slot), true, fmt.Sprintf("frame:%s:%d", name, slot))
}

func (m *Manager) extractFrameFile(ctx context.Context, name, dir, dest, sourcePath, ffmpeg, seekArg string, scale320 bool, token string) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return httpError(502, "Could not extract frame")
	}
	m.MarkActive(name)
	defer m.UnmarkActive(name)

	tmp, err := os.CreateTemp(dir, ".frame-*.jpg")
	if err != nil {
		return httpError(502, "Could not extract frame")
	}
	tmpPath := tmp.Name()
	_ = tmp.Close()
	defer func() { _ = os.Remove(tmpPath) }()

	argv := []string{ffmpeg, "-y", "-ss", seekArg, "-i", sourcePath, "-frames:v", "1"}
	if scale320 {
		argv = append(argv, "-vf", "scale=320:-2", "-q:v", "6")
	} else {
		argv = append(argv, "-q:v", "2")
	}
	argv = append(argv, tmpPath)
	rc, err := m.execFFmpeg(ctx, argv, token, nil)
	if err != nil || rc != 0 {
		m.log().Warn("frame extraction failed", "name", name, "seek", seekArg, "exit_code", rc, "error", err)
		return httpError(502, "Could not extract frame")
	}
	st, err := os.Stat(tmpPath)
	if err != nil || st.Size() == 0 {
		m.log().Warn("frame extraction produced no output", "name", name, "seek", seekArg)
		return httpError(502, "Could not extract frame")
	}
	if err := os.Rename(tmpPath, dest); err != nil {
		return httpError(502, "Could not extract frame")
	}
	return nil
}
