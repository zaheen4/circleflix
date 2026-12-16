//go:build linux

package downloads

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// ReadBattery mirrors worker.read_battery on Linux sysfs.
func ReadBattery(root string) (*int, bool) {
	if root == "" {
		root = "/sys/class/power_supply"
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil, false
	}
	var batteries []string
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "BAT") {
			batteries = append(batteries, e.Name())
		}
	}
	sort.Strings(batteries)
	for _, name := range batteries {
		dir := filepath.Join(root, name)
		capacityFile := filepath.Join(dir, "capacity")
		if !fileExistsForBattery(capacityFile) {
			continue
		}
		data, err := os.ReadFile(capacityFile)
		if err != nil {
			continue
		}
		capacity, err := parseIntLoose(string(data))
		if err != nil {
			continue
		}
		discharging := false
		if statusData, err := os.ReadFile(filepath.Join(dir, "status")); err == nil {
			discharging = strings.EqualFold(strings.TrimSpace(string(statusData)), "discharging")
		}
		return &capacity, discharging
	}
	return nil, false
}
