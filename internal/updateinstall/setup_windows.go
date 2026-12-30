//go:build windows

package updateinstall

import (
	"fmt"
	"os/exec"

	"golang.org/x/sys/windows/registry"
)

// setupUninstallKey is the per-user uninstall entry Inno Setup
// registers for this app (same AppId as packaging/windows/circleflix.iss).
const setupUninstallKey = `Software\Microsoft\Windows\CurrentVersion\Uninstall\{4E5B6F77-E334-4421-8BF1-7431518C5637}_is1`

// registrySetupInstallLocation reads the Setup-registered install
// directory from HKCU (per-user installs) then HKLM.
func registrySetupInstallLocation() (string, bool) {
	for _, root := range []registry.Key{registry.CURRENT_USER, registry.LOCAL_MACHINE} {
		k, err := registry.OpenKey(root, setupUninstallKey, registry.QUERY_VALUE)
		if err != nil {
			continue
		}
		v, _, err := k.GetStringValue("InstallLocation")
		_ = k.Close()
		if err == nil && v != "" {
			return v, true
		}
	}
	return "", false
}

// launchSetupDetached starts the downloaded Setup installer as a
// detached GUI process. The installer closes the running app itself
// (PrepareToInstall) and relaunches the new version on completion;
// this process does not wait for it.
func launchSetupDetached(path string) error {
	cmd := exec.Command(path)
	cmd.Stdout = nil
	cmd.Stderr = nil
	cmd.Stdin = nil
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start installer: %w", err)
	}
	go func() { _ = cmd.Wait() }()
	return nil
}
