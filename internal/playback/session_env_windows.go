//go:build windows

package playback

// launchEnv passes the environment through on Windows, where GUI
// children inherit the user's desktop session directly.
func launchEnv(base []string) []string {
	return base
}
