//go:build linux

package downloads

import (
	"fmt"

	"golang.org/x/sys/unix"
)

func diskSpace(path string) (freeBytes, totalBytes int64, err error) {
	var stat unix.Statfs_t
	if err := unix.Statfs(path, &stat); err != nil {
		return 0, 0, fmt.Errorf("statfs %s: %w", path, err)
	}
	return int64(stat.Bavail * uint64(stat.Bsize)),
		int64(stat.Blocks * uint64(stat.Bsize)), nil
}
