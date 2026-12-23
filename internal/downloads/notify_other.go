//go:build !windows

package downloads

import "errors"

// windowsToastPush is unreachable off Windows (dispatch only calls it
// on the windows platform); the stub keeps the symbol defined.
func windowsToastPush(title, message, launch string) error {
	return errors.New("windows toast unsupported on this platform")
}
