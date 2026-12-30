//go:build !windows

package updateinstall

import "fmt"

// registrySetupInstallLocation has no non-Windows meaning: there is
// no Setup uninstall registry off Windows.
func registrySetupInstallLocation() (string, bool) {
	return "", false
}

// launchSetupDetached is unreachable in production off Windows (the
// Windows branch only runs in a Windows binary); tests inject
// Options.LaunchSetup instead.
func launchSetupDetached(path string) error {
	return fmt.Errorf("windows setup installer cannot launch on this platform: %s", path)
}
