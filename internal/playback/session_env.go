package playback

import "strings"

// envMap converts a KEY=VALUE environment slice into a map. Entries
// without "=" are ignored, matching os/exec's handling.
func envMap(env []string) map[string]string {
	vars := make(map[string]string, len(env))
	for _, entry := range env {
		key, value, ok := strings.Cut(entry, "=")
		if !ok || key == "" {
			continue
		}
		vars[key] = value
	}
	return vars
}

// envValue returns the value of key in a KEY=VALUE environment slice.
func envValue(env []string, key string) string {
	prefix := key + "="
	for _, entry := range env {
		if strings.HasPrefix(entry, prefix) {
			return strings.TrimPrefix(entry, prefix)
		}
	}
	return ""
}
