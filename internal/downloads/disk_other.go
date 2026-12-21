//go:build !linux && !windows

package downloads

import "fmt"

func diskSpace(path string) (int64, int64, error) {
	return 0, 0, fmt.Errorf("disk usage unsupported for path %s", path)
}
