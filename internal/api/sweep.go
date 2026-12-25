package api

import (
	"os"
	"path/filepath"
	"sort"
	"time"
)

const (
	sweepMaxEmptyDirs  = 10000
	sweepMaxPosters    = 5000
	sweepMaxThumbFiles = 20000
	thumbCacheCapBytes = 256 << 20
)

// StartupSweep runs the once-per-start library hygiene pass in the
// background: prune empty library directories, delete unreferenced
// poster files that predate the sweep, and evict the oldest
// thumbnail-cache entries beyond the 256 MB cap. It is bounded and
// log-only on failure — the server is already serving.
func (s *Server) StartupSweep() {
	if s.deps.Config == nil {
		return
	}
	startedAt := time.Now()

	removedDirs := s.sweepEmptyDirs()
	removedPosters := s.sweepUnreferencedPosters(startedAt)
	evictedThumbs := s.sweepThumbCache()
	if removedDirs > 0 || removedPosters > 0 || evictedThumbs > 0 {
		s.deps.Logger.Info("startup sweep complete",
			"empty_dirs_pruned", removedDirs,
			"unreferenced_posters_removed", removedPosters,
			"thumb_cache_evicted", evictedThumbs)
	}
}

func (s *Server) sweepEmptyDirs() int {
	root := resolvePath(s.deps.Config.LibraryPath)
	if st, err := os.Stat(root); err != nil || !st.IsDir() {
		return 0
	}
	var dirs []string
	_ = filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil || len(dirs) >= sweepMaxEmptyDirs {
			return nil
		}
		if d.IsDir() {
			dirs = append(dirs, path)
		}
		return nil
	})
	// Deepest first so nested empties collapse in one pass.
	sort.Slice(dirs, func(i, j int) bool { return len(dirs[i]) > len(dirs[j]) })
	removed := 0
	for _, dir := range dirs {
		if dir == root {
			continue
		}
		info, err := os.Lstat(dir)
		if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			continue
		}
		if err := os.Remove(dir); err == nil {
			removed++
		}
	}
	return removed
}

func (s *Server) sweepUnreferencedPosters(startedAt time.Time) int {
	if s.deps.DB == nil {
		return 0
	}
	referenced := map[string]bool{}
	collect := func(query string) {
		rows, err := s.deps.DB.Query(query)
		if err != nil {
			return
		}
		defer func() { _ = rows.Close() }()
		for rows.Next() {
			var rel *string
			if err := rows.Scan(&rel); err == nil && rel != nil && *rel != "" {
				referenced[filepath.Base(filepath.FromSlash(*rel))] = true
			}
		}
	}
	collect("SELECT poster_relpath FROM titles WHERE poster_relpath IS NOT NULL")
	collect("SELECT backdrop_relpath FROM titles WHERE backdrop_relpath IS NOT NULL")
	collect("SELECT thumb_relpath FROM episodes WHERE thumb_relpath IS NOT NULL")

	dir := s.deps.Config.PostersDir()
	entries, err := os.ReadDir(dir)
	if err != nil {
		return 0
	}
	removed := 0
	for _, entry := range entries {
		if removed >= sweepMaxPosters || entry.IsDir() || referenced[entry.Name()] {
			continue
		}
		info, err := entry.Info()
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		// Only files that existed before this sweep started: artwork
		// landing concurrently is referenced by the time it matters.
		if !info.ModTime().Before(startedAt) {
			continue
		}
		if err := os.Remove(filepath.Join(dir, entry.Name())); err == nil {
			removed++
		}
	}
	return removed
}

func (s *Server) sweepThumbCache() int {
	dir := s.deps.Config.ThumbCacheDir()
	type item struct {
		path    string
		size    int64
		modTime time.Time
	}
	var items []item
	var total int64
	_ = filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err != nil || len(items) >= sweepMaxThumbFiles {
			return nil
		}
		info, ierr := d.Info()
		if ierr != nil || !info.Mode().IsRegular() {
			return nil
		}
		items = append(items, item{path: path, size: info.Size(), modTime: info.ModTime()})
		total += info.Size()
		return nil
	})
	if total <= thumbCacheCapBytes {
		return 0
	}
	sort.Slice(items, func(i, j int) bool { return items[i].modTime.Before(items[j].modTime) })
	evicted := 0
	for _, it := range items {
		if total <= thumbCacheCapBytes {
			break
		}
		if err := os.Remove(it.path); err == nil {
			total -= it.size
			evicted++
		}
	}
	return evicted
}
