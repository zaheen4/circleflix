package api

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"time"

	"github.com/zaheen4/circleflix/internal/filemove"
)

// pruneEmptyDirs removes directories emptied by a file delete or
// move-back, climbing from startDir to (but never removing) root.
// Containment and symlink safety live in filemove.PruneEmptyDirs.
func pruneEmptyDirs(root, startDir string) {
	_ = filemove.PruneEmptyDirs(root, startDir)
}

// registerOrphansRoutes exposes the library hygiene endpoints:
// files present under the library root that no download job tracks
// (e.g. left behind when a title was removed without deleting its
// files). Both endpoints are user-triggered on demand — scanning
// only happens when the settings page asks.
func registerOrphansRoutes(mux *http.ServeMux, s *Server) {
	mux.HandleFunc("/api/library/orphans", s.orphansHandler)
	mux.HandleFunc("/api/library/orphans/delete", s.orphansDeleteHandler)
}

type orphanFile struct {
	Path       string `json:"path"`
	SizeBytes  int64  `json:"size_bytes"`
	ModifiedAt string `json:"modified_at"`
}

type orphansOut struct {
	Root       string       `json:"root"`
	TotalBytes int64        `json:"total_bytes"`
	Files      []orphanFile `json:"files"`
}

// trackedDestSet returns the cleaned absolute destination of every
// download job (any status: queued/active destinations are intended
// files, complete ones are library files), plus each destination's
// aria2 control file.
func (s *Server) trackedDestSet(ctx context.Context) (map[string]bool, error) {
	dests, err := s.deps.Queries.ListAllJobDestPaths(ctx)
	if err != nil {
		return nil, err
	}
	set := make(map[string]bool, len(dests)*2)
	for _, d := range dests {
		abs := resolvePath(d)
		set[abs] = true
		set[abs+".aria2"] = true
	}
	return set, nil
}

func (s *Server) orphansHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		notFoundStdlib(w, r)
		return
	}
	root := resolvePath(s.deps.Config.LibraryPath)
	out := orphansOut{Root: root, Files: []orphanFile{}}
	info, err := os.Stat(root)
	if err != nil || !info.IsDir() {
		writeJSON(w, http.StatusOK, out)
		return
	}
	tracked, err := s.trackedDestSet(r.Context())
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, notFoundBody{Detail: "Internal Server Error"})
		return
	}
	_ = filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		abs, cerr := filepath.Abs(path)
		if cerr != nil || tracked[abs] {
			return nil
		}
		fi, serr := d.Info()
		if serr != nil || !fi.Mode().IsRegular() {
			return nil
		}
		rel, rerr := filepath.Rel(root, abs)
		if rerr != nil {
			return nil
		}
		out.Files = append(out.Files, orphanFile{
			Path:       filepath.ToSlash(rel),
			SizeBytes:  fi.Size(),
			ModifiedAt: fi.ModTime().UTC().Format(time.RFC3339),
		})
		out.TotalBytes += fi.Size()
		return nil
	})
	sort.Slice(out.Files, func(i, j int) bool { return out.Files[i].Path < out.Files[j].Path })
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, out)
}

type orphansDeleteIn struct {
	Paths []string `json:"paths"`
}

type orphansDeleteOut struct {
	DeletedFiles int64 `json:"deleted_files"`
	DeletedBytes int64 `json:"deleted_bytes"`
}

func (s *Server) orphansDeleteHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		notFoundStdlib(w, r)
		return
	}
	var in orphansDeleteIn
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeJSON(w, http.StatusBadRequest, notFoundBody{Detail: "Invalid request body"})
		return
	}
	root := resolvePath(s.deps.Config.LibraryPath)
	// Re-validate against the CURRENT tracked set at delete time:
	// a file listed by an earlier scan may have become tracked
	// since (download created/adopted), and must never be deleted.
	tracked, err := s.trackedDestSet(r.Context())
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, notFoundBody{Detail: "Internal Server Error"})
		return
	}
	out := orphansDeleteOut{}
	for _, rel := range in.Paths {
		if rel == "" || filepath.IsAbs(rel) {
			continue
		}
		abs := filepath.Join(root, filepath.FromSlash(rel))
		if !pathWithin(abs, root) || abs == root {
			continue
		}
		// Containment on the symlink-resolved path: a symlinked
		// directory inside the library must not let delete escape
		// the root (lexical pathWithin alone is insufficient).
		resolved := resolvePath(abs)
		if tracked[resolved] {
			continue
		}
		if !pathWithin(resolved, root) || resolved == root {
			continue
		}
		info, err := os.Stat(abs)
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		if err := os.Remove(abs); err != nil {
			continue
		}
		out.DeletedFiles++
		out.DeletedBytes += info.Size()
		pruneEmptyDirs(root, filepath.Dir(abs))
	}
	writeJSON(w, http.StatusOK, out)
}
