package shell

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"time"
)

// ProbeStatus classifies what answers on the loopback health port.
type ProbeStatus int

const (
	// ProbeFree means 127.0.0.1:port can be bound right now.
	ProbeFree ProbeStatus = iota
	// ProbeCircleFlix means a CircleFlix health payload for this port
	// answered.
	ProbeCircleFlix
	// ProbeBusy means something else answered (or the answer was
	// inconclusive): never assume the port is free.
	ProbeBusy
)

func (s ProbeStatus) String() string {
	switch s {
	case ProbeFree:
		return "free"
	case ProbeCircleFlix:
		return "circleflix"
	default:
		return "busy"
	}
}

// ProbeFunc classifies the loopback health port. It is the injectable
// seam for tests.
type ProbeFunc func(ctx context.Context, port int) ProbeStatus

const (
	healthPath              = "/api/health"
	healthProbeTimeout      = time.Second
	healthProbeMaxBodyBytes = 64 << 10
)

// CanBind reports whether 127.0.0.1:port can be bound right now.
//
// Bind, not connect, is the free-port test: connect-based refusal
// detection is platform-dependent (closed loopback ports can drop SYNs
// instead of answering RST). Using net.Listen gives exactly the
// shipped server's socket semantics: Go sets SO_REUSEADDR on listener
// sockets on Unix (so a just-closed listener's TIME_WAIT does not read
// as busy) but deliberately does not on Windows (where SO_REUSEADDR
// would let the probe bind a port that already has an active listener,
// reporting a running server as free). This mirrors the Python
// frozen-shell probe, including that pitfall.
func CanBind(port int) bool {
	ln, err := net.Listen("tcp4", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
	if err != nil {
		return false
	}
	_ = ln.Close()
	return true
}

// DefaultProbe mirrors default_health_probe in circleflix_app.py:
// bind-test first (definitive free verdict), then classify whatever
// holds the port over a proxy-free HTTP request. A CircleFlix health
// payload for this port wins; anything else is busy. A privileged port
// that cannot be bound falls through to HTTP and is classified there
// (conservative).
func DefaultProbe(ctx context.Context, port int) ProbeStatus {
	if CanBind(port) {
		return ProbeFree
	}
	return probeHTTP(ctx, port)
}

func probeHTTP(ctx context.Context, port int) ProbeStatus {
	client := &http.Client{
		// No proxy: loopback health must never be hijacked by proxy
		// environment variables (mirrors ProxyHandler({}) in Python).
		Transport: &http.Transport{Proxy: nil},
		Timeout:   healthProbeTimeout,
	}
	url := fmt.Sprintf("http://127.0.0.1:%d%s", port, healthPath)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return ProbeBusy
	}
	resp, err := client.Do(req)
	if err != nil {
		if isConnRefused(err) {
			return ProbeFree
		}
		return ProbeBusy
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return ProbeBusy
	}
	var payload struct {
		Status string `json:"status"`
		Port   *int   `json:"port"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, healthProbeMaxBodyBytes)).Decode(&payload); err != nil {
		return ProbeBusy
	}
	if payload.Status == "ok" && payload.Port != nil && *payload.Port == port {
		return ProbeCircleFlix
	}
	return ProbeBusy
}

// WaitUntilReady polls probe until it reports a healthy CircleFlix for
// port, the timeout elapses, or ctx is done.
func WaitUntilReady(ctx context.Context, port int, probe ProbeFunc, timeout, interval time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for {
		if probe(ctx, port) == ProbeCircleFlix {
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(interval):
		}
	}
}

// PortInUseError is the friendly failure for a port owned by another
// application, mirroring circleflix_app's message.
func PortInUseError(port int, logPath string) error {
	return fmt.Errorf(
		"CircleFlix could not start: port %d is already in use by another application. "+
			"Free that port (or set CIRCLEFLIX_PORT) and try again. Details: %s",
		port, logPath,
	)
}

// Listen binds host:port for the server. net.Listen is used so the
// listener's platform socket options match what CanBind probes.
func Listen(host string, port int) (net.Listener, error) {
	ln, err := net.Listen("tcp", net.JoinHostPort(host, strconv.Itoa(port)))
	if err != nil {
		return nil, fmt.Errorf("listen on %s:%d: %w", host, port, err)
	}
	return ln, nil
}
