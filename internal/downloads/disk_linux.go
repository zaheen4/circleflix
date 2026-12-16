//go:build linux

package downloads

import (
	"fmt"

	"golang.org/x/sys/unix"
)

func diskFreeBytes(path string) (int64, error) {
	var stat unix.Statfs_t
	if err := unix.Statfs(path, &stat); err != nil {
		return 0, fmt.Errorf("statfs %s: %w", path, err)
	}
	return int64(stat.Bavail * uint64(stat.Bsize)), nil
}
