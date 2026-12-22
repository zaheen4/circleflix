package api

import (
	"net/http"
	"net/netip"
	"net/url"
	"strings"
)

// Port of main.py's mutating-request origin guard. The unauthenticated
// loopback API must not be drivable by a browser on another origin
// (DNS rebinding / cross-origin simple requests). Requests without an
// Origin header (curl/native/tests) and non-mutating methods pass.

var mutatingMethods = map[string]bool{
	http.MethodPost: true, http.MethodPut: true,
	http.MethodPatch: true, http.MethodDelete: true,
}

const originBlockedDetail = "Request blocked: mutating requests with an " +
	"Origin header must come from a loopback origin matching the Host header"

var privateLANPrefixes = []netip.Prefix{
	netip.MustParsePrefix("10.0.0.0/8"),
	netip.MustParsePrefix("172.16.0.0/12"),
	netip.MustParsePrefix("192.168.0.0/16"),
}

// hostnameOf mirrors main.py _hostname_of.
func hostnameOf(netlocOrHost string) string {
	value := strings.TrimSpace(netlocOrHost)
	if value == "" {
		return ""
	}
	u, err := url.Parse("//" + value)
	if err != nil {
		return ""
	}
	return strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
}

func isLoopbackHostname(hostname string) bool {
	if hostname == "localhost" || hostname == "testserver" {
		return true
	}
	addr, err := netip.ParseAddr(hostname)
	if err != nil {
		return false
	}
	return addr.IsLoopback()
}

func isAllowedHostname(hostname string, lan bool) bool {
	if isLoopbackHostname(hostname) {
		return true
	}
	if !lan {
		return false
	}
	addr, err := netip.ParseAddr(hostname)
	if err != nil {
		return false
	}
	for _, p := range privateLANPrefixes {
		if p.Contains(addr) {
			return true
		}
	}
	return false
}

// originAllowed mirrors main.py _origin_allowed: both hostnames must be
// allowed (loopback always; private-literal IPs only in LAN mode) AND
// the Origin netloc must equal the Host netloc, or both must be
// loopback-class on any port (the Vite dev-proxy shape).
func originAllowed(origin, host string, lan bool) bool {
	originValue := strings.TrimSpace(origin)
	var originNetloc, originHost string
	if strings.Contains(originValue, "://") {
		u, err := url.Parse(originValue)
		if err != nil {
			return false
		}
		originNetloc = u.Host
		originHost = strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	} else {
		originNetloc = originValue
		originHost = hostnameOf(originValue)
	}
	hostValue := strings.TrimSpace(host)
	hostHost := hostnameOf(hostValue)
	if originHost == "" || hostHost == "" {
		return false
	}
	if !isAllowedHostname(originHost, lan) || !isAllowedHostname(hostHost, lan) {
		return false
	}
	if strings.EqualFold(originNetloc, hostValue) {
		return true
	}
	return isLoopbackHostname(originHost) && isLoopbackHostname(hostHost)
}

// hostGuard rejects requests whose Host is not a loopback name
// when LAN mode is off. This is the DNS-rebinding defense: a hostile
// page whose domain rebinds to 127.0.0.1 arrives with its own domain
// as Host (and browsers then treat the app as same-origin with the
// attacker). LAN mode passes everything (accepted no-auth risk,
// tracked separately).
func hostGuard(lan bool, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !lan && !isLoopbackHostname(hostnameOf(r.Host)) {
			writeJSON(w, http.StatusForbidden, notFoundBody{Detail: "Invalid Host header"})
			return
		}
		next.ServeHTTP(w, r)
	})
}

// originGuard wraps next with the mutating-origin check. lan mirrors
// Settings.lan (LAN bind mode).
func originGuard(lan bool, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if mutatingMethods[r.Method] {
			if _, present := r.Header["Origin"]; present {
				origin := r.Header.Get("Origin")
				if !originAllowed(origin, r.Host, lan) {
					writeJSON(w, http.StatusForbidden, notFoundBody{Detail: originBlockedDetail})
					return
				}
			}
		}
		next.ServeHTTP(w, r)
	})
}
