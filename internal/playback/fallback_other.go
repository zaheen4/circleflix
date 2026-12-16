//go:build !windows

package playback

import "context"

// defaultLaunchFallback mirrors _launch_fallback off Windows: xdg-open.
func defaultLaunchFallback(ctx context.Context, path string) error {
	proc, err := defaultSpawn([]string{"xdg-open", path})
	if err != nil {
		return err
	}
	_ = proc
	return nil
}
