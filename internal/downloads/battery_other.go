//go:build !linux

package downloads

// ReadBattery is unsupported off Linux (Python reads sysfs only);
// the battery guard never blocks there.
func ReadBattery(root string) (*int, bool) {
	return nil, false
}
