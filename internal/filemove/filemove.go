// Package filemove moves media files together with their
// companion sidecar files (subtitles sharing the video's stem),
// returning every move so callers can journal and undo them.
package filemove

import (
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// Pair is one performed file move.
type Pair struct {
	From string `json:"from"`
	To   string `json:"to"`
}

var sidecarExts = map[string]bool{
	".srt": true, ".ass": true, ".ssa": true, ".vtt": true,
	".sub": true, ".idx": true, ".sup": true,
}

// SidecarPathsFor lists companion subtitle files next to a video
// file: same directory, same stem, subtitle extension, allowing
// a short language suffix ("movie.en.srt", "movie.pt-br.ass").
func SidecarPathsFor(videoPath string) []string {
	dir := filepath.Dir(videoPath)
	base := filepath.Base(videoPath)
	stem := strings.TrimSuffix(base, filepath.Ext(base))
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		ext := strings.ToLower(filepath.Ext(name))
		if !sidecarExts[ext] {
			continue
		}
		nameStem := strings.TrimSuffix(name, filepath.Ext(name))
		switch {
		case nameStem == stem:
			out = append(out, filepath.Join(dir, name))
		case strings.HasPrefix(nameStem, stem+"."):
			if validLangSuffix(nameStem[len(stem)+1:]) {
				out = append(out, filepath.Join(dir, name))
			}
		}
	}
	sort.Strings(out)
	return out
}

func validLangSuffix(s string) bool {
	if len(s) < 2 || len(s) > 12 {
		return false
	}
	for i, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z':
		case i > 0 && (r == '-' || r == '_'):
		case i > 0 && r >= '0' && r <= '9':
		default:
			return false
		}
	}
	return true
}

// PruneEmptyDirs removes empty directories from startDir upward,
// stopping at (never removing) root. Both paths must be absolute or
// cleanable to absolute within the same tree; anything outside root,
// a missing/non-directory start, or a symlinked directory stops the
// climb without error. A non-empty directory also stops it (os.Remove
// fails), so siblings with remaining files are preserved.
func PruneEmptyDirs(root, startDir string) error {
	rootAbs, err := filepath.Abs(root)
	if err != nil {
		return err
	}
	dir, err := filepath.Abs(startDir)
	if err != nil {
		return err
	}
	rootAbs = filepath.Clean(rootAbs)
	dir = filepath.Clean(dir)
	for dir != rootAbs {
		rel, rerr := filepath.Rel(rootAbs, dir)
		if rerr != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return nil
		}
		info, lerr := os.Lstat(dir)
		if lerr != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return nil
		}
		if err := os.Remove(dir); err != nil {
			return nil // non-empty: stop climbing, not a failure
		}
		dir = filepath.Dir(dir)
	}
	return nil
}

// MoveOne moves a single file: rename with a cross-device
// copy+remove fallback.
func MoveOne(src, dest string) error {
	if err := os.Rename(src, dest); err == nil {
		return nil
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()
	out, err := os.Create(dest)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		return err
	}
	if err := out.Close(); err != nil {
		return err
	}
	return os.Remove(src)
}

// MoveWithSidecars moves the video file, then each companion
// sidecar under the destination stem. It returns every pair
// actually moved (video first). A sidecar failure does not roll
// back the video: the returned pairs cover what moved and the
// error (wrapped with the sidecar path) lets callers decide.
func MoveWithSidecars(src, dest string) ([]Pair, error) {
	if err := MoveOne(src, dest); err != nil {
		return nil, err
	}
	pairs := []Pair{{From: src, To: dest}}
	srcStem := strings.TrimSuffix(filepath.Base(src), filepath.Ext(src))
	destStem := strings.TrimSuffix(filepath.Base(dest), filepath.Ext(dest))
	destDir := filepath.Dir(dest)
	for _, sidecar := range SidecarPathsFor(src) {
		name := filepath.Base(sidecar)
		destName := destStem + name[len(srcStem):]
		destPath := filepath.Join(destDir, destName)
		if _, err := os.Stat(destPath); err == nil {
			continue // dest collision: leave the sidecar behind
		}
		if err := MoveOne(sidecar, destPath); err != nil {
			return pairs, err
		}
		pairs = append(pairs, Pair{From: sidecar, To: destPath})
	}
	return pairs, nil
}
