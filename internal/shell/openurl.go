package shell

import "net/url"

// isLoopbackURL reports whether target points at this machine's
// CircleFlix server (the only URLs eligible for focus-or-open: a
// duplicate tab is only a problem for our own UI, and focusing by
// window title is only sound for our own title).
func isLoopbackURL(target string) bool {
	u, err := url.Parse(target)
	if err != nil {
		return false
	}
	switch u.Hostname() {
	case "127.0.0.1", "localhost", "::1":
		return true
	}
	return false
}
