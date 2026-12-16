//go:build !linux && !windows

package api

import "fmt"

// diskUsage is unsupported on this platform (macOS is unsupported by
// CircleFlix; see CONTRIBUTING.md). Callers degrade free_bytes to 0.
func diskUsage(p string) (int64, int64, error) {
	return 0, 0, fmt.Errorf("disk usage unsupported for path %s", p)
}
