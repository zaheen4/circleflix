package downloads

import (
	"os"
	"path/filepath"
)

// FreeBytesForPath returns free bytes for path's filesystem (platform impls).
func FreeBytesForPath(path string) (int64, error) {
	free, _, err := diskSpace(path)
	return free, err
}

// ExistingAncestorPath walks up to the nearest existing ancestor.
func ExistingAncestorPath(p string) string {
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
