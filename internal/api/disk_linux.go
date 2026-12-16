//go:build linux

package api

import (
	"fmt"

	"golang.org/x/sys/unix"
)

// diskUsage mirrors shutil.disk_usage for the ancestor path.
func diskUsage(p string) (free int64, total int64, err error) {
	var stat unix.Statfs_t
	if err := unix.Statfs(p, &stat); err != nil {
		return 0, 0, fmt.Errorf("statfs %s: %w", p, err)
	}
	bsize := uint64(stat.Bsize) //nolint:gosec // filesystem block counts fit int64 on supported targets
	return int64(stat.Bavail * bsize), int64(stat.Blocks * bsize), nil
}
