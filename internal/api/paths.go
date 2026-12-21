package api

import (
	"os"
	"path/filepath"
	"strings"
)

// resolvePath mirrors Path.resolve() (non-strict): absolute, existing
// prefix symlink-evaluated, remainder cleaned and appended.
func resolvePath(p string) string {
	abs, err := filepath.Abs(p)
	if err != nil {
		abs = filepath.Clean(p)
	}
	// Find longest existing prefix.
	prefix := abs
	suffix := ""
	for {
		if _, err := os.Lstat(prefix); err == nil {
			break
		}
		parent := filepath.Dir(prefix)
		if parent == prefix {
			break
		}
		suffix = filepath.Join(prefix[len(parent):], suffix)
		prefix = parent
	}
	if evaluated, err := filepath.EvalSymlinks(prefix); err == nil {
		if suffix != "" {
			return filepath.Join(evaluated, suffix)
		}
		return evaluated
	}
	return abs
}

// existingAncestor mirrors library._existing_ancestor.
func existingAncestor(p string) string {
	candidate := p
	for {
		if _, err := os.Stat(candidate); err == nil {
			return candidate
		}
		parent := filepath.Dir(candidate)
		if parent == candidate {
			return candidate
		}
		candidate = parent
	}
}

func pathWithin(child, parent string) bool {
	if child == parent {
		return true
	}
	return strings.HasPrefix(child, strings.TrimSuffix(parent, string(filepath.Separator))+string(filepath.Separator))
}

// libraryUsableErr reports why file-writing operations (downloads,
// import commits) cannot proceed because the configured library path
// is not currently usable: its nearest existing ancestor must be a
// writable directory. Empty string means usable.
func libraryUsableErr(libraryPath string) string {
	ancestor := existingAncestor(libraryPath)
	info, err := os.Stat(ancestor)
	if err != nil || !info.IsDir() {
		return "Library folder is not available: the path or its parent is a file or missing"
	}
	if !isWritableDir(ancestor) {
		return "Library folder is not writable: " + ancestor
	}
	return ""
}

// isWritableDir mirrors settings._is_writable_dir's mode-bit signal.
func isWritableDir(p string) bool {
	info, err := os.Stat(p)
	if err != nil || !info.IsDir() {
		return false
	}
	return info.Mode().Perm()&0o200 != 0
}

func expandHome(p string) string {
	if p == "~" {
		if home, err := os.UserHomeDir(); err == nil {
			return home
		}
		return p
	}
	if strings.HasPrefix(p, "~/") || strings.HasPrefix(p, `~\`) {
		if home, err := os.UserHomeDir(); err == nil {
			return filepath.Join(home, p[2:])
		}
	}
	return p
}

// withinResolvedDir reports whether target, after resolving symlinks
// on both paths, lies inside root. A resolution failure reads as not
// contained (fail closed).
func withinResolvedDir(root, target string) bool {
	rroot, err := filepath.EvalSymlinks(root)
	if err != nil {
		return false
	}
	rtarget, err := filepath.EvalSymlinks(target)
	if err != nil {
		return false
	}
	rel, err := filepath.Rel(rroot, rtarget)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}
