//go:build !linux && !windows

package downloads

import "fmt"

func diskFreeBytes(path string) (int64, error) {
	return 0, fmt.Errorf("disk usage unsupported for path %s", path)
}
