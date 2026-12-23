package downloads

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Aria2Unavailable mirrors aria2_client.Aria2Unavailable.
type Aria2Unavailable struct{ msg string }

func (e *Aria2Unavailable) Error() string { return e.msg }

// Aria2Error mirrors aria2_client.Aria2Error.
type Aria2Error struct{ msg string }

func (e *Aria2Error) Error() string { return e.msg }

// Process is the spawned aria2c handle (exec.Cmd-backed in production,
// faked in tests).
type Process interface {
	Terminate() error
	Wait() error
	Kill() error
}

type execProcess struct{ cmd *exec.Cmd }

func (p *execProcess) Terminate() error {
	if p.cmd.Process == nil {
		return nil
	}
	return p.cmd.Process.Signal(os.Interrupt)
}

func (p *execProcess) Wait() error { return p.cmd.Wait() }

func (p *execProcess) Kill() error {
	if p.cmd.Process == nil {
		return nil
	}
	return p.cmd.Process.Kill()
}

// ProcessFactory replaces process spawning (argv[0] is informational).
type ProcessFactory func(argv []string) (Process, error)

func defaultProcessFactory(argv []string) (Process, error) {
	cmd := exec.Command(argv[0], argv[1:]...)
	hideConsoleWindow(cmd)
	cmd.Stdout = nil
	cmd.Stderr = nil
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	return &execProcess{cmd: cmd}, nil
}

// StatusResult mirrors aria2_client.status normalization: total is nil
// when aria2 reports 0 (unknown); error_code nil when 0/absent.
type StatusResult struct {
	Status        string
	Completed     int64
	Total         *int64
	DownloadSpeed int64
	Error         *string
	ErrorCode     *int64
}

// Engine is the worker's view of the aria2 engine.
// *Client is the production implementation.
type Engine interface {
	Running() bool
	Start(ctx context.Context) error
	Stop(ctx context.Context) error
	AddURI(ctx context.Context, url, dir, out string, extra map[string]string) (string, error)
	Pause(ctx context.Context, gid string) error
	Unpause(ctx context.Context, gid string) error
	Remove(ctx context.Context, gid string) error
	PauseAll(ctx context.Context) error
	UnpauseAll(ctx context.Context) error
	ChangeGlobalOption(ctx context.Context, options map[string]string) error
	Status(ctx context.Context, gid string) (StatusResult, error)
}

// Client drives a locally spawned aria2c over JSON-RPC on an ephemeral
// loopback port. No RPC secret is used (Python parity: the endpoint is
// loopback-only on a fresh ephemeral port). Tests inject a
// ProcessFactory and a Transport; no real aria2c is required.
type Client struct {
	Aria2cPath     string
	ProcessFactory ProcessFactory
	Transport      http.RoundTripper
	StartupTimeout time.Duration

	mu      sync.Mutex
	startMu sync.Mutex
	secret  string
	confDir string
	proc    Process
	http    *http.Client
	rpcURL  string
	port    int
	argv    []string
	reqID   int64
	running bool
}

var _ Engine = (*Client)(nil)

// NewClient builds a production client for the given configured binary.
func NewClient(aria2cPath string) *Client {
	return &Client{Aria2cPath: aria2cPath, StartupTimeout: 5 * time.Second}
}

// Running reports whether a process + HTTP client are live.
func (c *Client) Running() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.running
}

// Port returns the ephemeral RPC port (0 when not started).
func (c *Client) Port() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.port
}

// Argv returns the spawn argv of the current/last start.
func (c *Client) Argv() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]string, len(c.argv))
	copy(out, c.argv)
	return out
}

func pythonQuote(s string) string {
	return "'" + strings.ReplaceAll(strings.ReplaceAll(s, "\\", "\\\\"), "'", "\\'") + "'"
}

func (c *Client) resolveBinary() (string, error) {
	if c.ProcessFactory != nil {
		if c.Aria2cPath != "" {
			return c.Aria2cPath, nil
		}
		return "aria2c", nil
	}
	if c.Aria2cPath != "" {
		candidate := c.Aria2cPath
		if strings.Contains(candidate, "/") || strings.Contains(candidate, "\\") {
			expanded := expandHomePath(candidate)
			if fileExists(expanded) {
				return candidate, nil
			}
			return "", &Aria2Unavailable{msg: fmt.Sprintf("aria2c is not installed at %s (set CIRCLEFLIX_ARIA2C_PATH or install aria2)", pythonQuote(candidate))}
		}
		if resolved, err := exec.LookPath(candidate); err == nil {
			return resolved, nil
		}
		return "", &Aria2Unavailable{msg: fmt.Sprintf("aria2c is not installed (%s not on PATH); install aria2 to enable downloads", pythonQuote(candidate))}
	}
	if bundled := bundledAria2cPath(); bundled != "" {
		return bundled, nil
	}
	resolved, err := exec.LookPath("aria2c")
	if err != nil {
		return "", &Aria2Unavailable{msg: aria2MissingHint()}
	}
	return resolved, nil
}

// executableDir is the running binary's directory (a var so tests can
// point bundled-binary discovery at a temp install layout).
var executableDir = func() string {
	exe, err := os.Executable()
	if err != nil {
		return ""
	}
	return filepath.Dir(exe)
}

// aria2MissingHint is the platform-appropriate remedy shown when no
// aria2c can be found anywhere. The bundled copy ships with the
// Windows installer/portable builds, so on Windows a missing binary
// means a broken install — never suggest Linux package managers there.
func aria2MissingHint() string {
	switch runtime.GOOS {
	case "windows":
		return "aria2c is not installed; reinstall CircleFlix or set CIRCLEFLIX_ARIA2C_PATH to enable downloads"
	case "darwin":
		return "aria2c is not installed; install aria2 (e.g. `brew install aria2`) to enable downloads"
	default:
		return "aria2c is not installed; install aria2 (e.g. `pacman -S aria2` or `apt install aria2`) to enable downloads"
	}
}

// bundledAria2cPath returns the aria2c shipped beside the executable
// (Windows installer/portable layouts place aria2c.exe at the app
// root), or "" when no bundled copy exists. The Python frozen build
// found its bundled binary this way; without it a packaged Windows
// install cannot download at all unless aria2 is separately on PATH.
func bundledAria2cPath() string {
	dir := executableDir()
	if dir == "" {
		return ""
	}
	name := "aria2c"
	if runtime.GOOS == "windows" {
		name = "aria2c.exe"
	}
	candidate := filepath.Join(dir, name)
	if fileExists(candidate) {
		return candidate
	}
	return ""
}

func expandHomePath(p string) string {
	if p == "~" {
		if home, err := os.UserHomeDir(); err == nil {
			return home
		}
		return p
	}
	if strings.HasPrefix(p, "~/") || strings.HasPrefix(p, `~\`) {
		if home, err := os.UserHomeDir(); err == nil {
			return filepath.Join(home, p[2:])
		}
	}
	return p
}

func fileExists(p string) bool {
	info, err := os.Stat(p)
	return err == nil && !info.IsDir()
}

func freePort() (int, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	defer func() { _ = ln.Close() }()
	return ln.Addr().(*net.TCPAddr).Port, nil
}

// Start spawns aria2c (lazily, on first job) and waits for RPC readiness.
// Serialized so concurrent starts cannot spawn twice and orphan a process.
func (c *Client) Start(ctx context.Context) error {
	c.startMu.Lock()
	defer c.startMu.Unlock()
	c.mu.Lock()
	if c.running {
		c.mu.Unlock()
		return nil
	}
	c.mu.Unlock()

	binary, err := c.resolveBinary()
	if err != nil {
		return err
	}
	port, err := freePort()
	if err != nil {
		return fmt.Errorf("pick aria2 rpc port: %w", err)
	}
	// RPC secret lives in a 0600 conf file, never in argv (visible
	// in /proc/<pid>/cmdline to every local user). The port is
	// loopback-only, but unauthenticated RPC would let any local
	// process drive arbitrary downloads.
	secretBytes := make([]byte, 32)
	if _, err := rand.Read(secretBytes); err != nil {
		return fmt.Errorf("generate aria2 rpc secret: %w", err)
	}
	secret := hex.EncodeToString(secretBytes)
	confDir, err := os.MkdirTemp("", "circleflix-aria2-*")
	if err != nil {
		return fmt.Errorf("create aria2 conf dir: %w", err)
	}
	confPath := filepath.Join(confDir, "aria2.conf")
	confBody := fmt.Sprintf("enable-rpc=true\nrpc-listen-port=%d\nrpc-listen-all=false\nrpc-secret=%s\nmax-connection-per-server=8\ncontinue=true\n", port, secret)
	if err := os.WriteFile(confPath, []byte(confBody), 0o600); err != nil {
		_ = os.RemoveAll(confDir)
		return fmt.Errorf("write aria2 conf: %w", err)
	}
	argv := []string{
		binary,
		"--conf-path=" + confPath,
		"-x8",
		"-s8",
	}
	factory := c.ProcessFactory
	if factory == nil {
		factory = defaultProcessFactory
	}
	proc, err := factory(argv)
	if err != nil {
		_ = os.RemoveAll(confDir)
		return fmt.Errorf("spawn aria2c: %w", err)
	}
	httpClient := &http.Client{Timeout: 5 * time.Second}
	if c.Transport != nil {
		httpClient.Transport = c.Transport
	}
	c.mu.Lock()
	c.secret = secret
	c.confDir = confDir
	c.port = port
	c.argv = argv
	c.rpcURL = fmt.Sprintf("http://127.0.0.1:%d/jsonrpc", port)
	c.proc = proc
	c.http = httpClient
	c.running = true
	c.mu.Unlock()

	if err := c.waitUntilReady(ctx); err != nil {
		_ = c.terminateProcess()
		c.mu.Lock()
		c.running = false
		c.http = nil
		c.proc = nil
		c.mu.Unlock()
		return err
	}
	return nil
}

func (c *Client) waitUntilReady(ctx context.Context) error {
	timeout := c.StartupTimeout
	if timeout <= 0 {
		timeout = 5 * time.Second
	}
	deadline := time.Now().Add(timeout)
	var lastErr error
	for time.Now().Before(deadline) {
		if _, err := c.rpc(ctx, "aria2.getVersion", nil); err == nil {
			return nil
		} else {
			lastErr = err
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("aria2c RPC did not become ready: %w", ctx.Err())
		case <-time.After(50 * time.Millisecond):
		}
	}
	return &Aria2Error{msg: fmt.Sprintf("aria2c RPC did not become ready: %v", lastErr)}
}

func (c *Client) terminateProcess() error {
	c.mu.Lock()
	proc := c.proc
	confDir := c.confDir
	c.confDir = ""
	c.secret = ""
	c.proc = nil
	c.running = false
	c.mu.Unlock()
	defer func() {
		if confDir != "" {
			_ = os.RemoveAll(confDir)
		}
	}()
	if proc == nil {
		return nil
	}
	_ = proc.Terminate()
	done := make(chan error, 1)
	go func() { done <- proc.Wait() }()
	select {
	case waitErr := <-done:
		_ = waitErr
		return nil
	case <-time.After(5 * time.Second):
		_ = proc.Kill()
		waitErr := <-done
		_ = waitErr
		return nil
	}
}

// Stop shuts aria2 down over RPC (best effort), then terminates the
// process. Idempotent.
func (c *Client) Stop(ctx context.Context) error {
	c.startMu.Lock()
	defer c.startMu.Unlock()
	c.mu.Lock()
	running := c.running
	c.mu.Unlock()
	if running {
		_, _ = c.rpc(ctx, "aria2.shutdown", nil)
	}
	c.mu.Lock()
	c.http = nil
	c.mu.Unlock()
	return c.terminateProcess()
}

type rpcRequest struct {
	JSONRPC string `json:"jsonrpc"`
	ID      int64  `json:"id"`
	Method  string `json:"method"`
	Params  []any  `json:"params"`
}

type rpcErrorBody struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type rpcResponse struct {
	Result json.RawMessage `json:"result"`
	Error  *rpcErrorBody   `json:"error"`
}

func (c *Client) rpc(ctx context.Context, method string, params []any) (json.RawMessage, error) {
	c.mu.Lock()
	httpClient := c.http
	rpcURL := c.rpcURL
	c.reqID++
	id := c.reqID
	c.mu.Unlock()
	if httpClient == nil || rpcURL == "" {
		return nil, &Aria2Error{msg: "aria2c client is not started"}
	}
	if params == nil {
		params = []any{}
	}
	c.mu.Lock()
	secret := c.secret
	c.mu.Unlock()
	if secret != "" {
		params = append([]any{"token:" + secret}, params...)
	}
	body, err := json.Marshal(rpcRequest{JSONRPC: "2.0", ID: id, Method: method, Params: params})
	if err != nil {
		return nil, fmt.Errorf("marshal aria2 rpc %s: %w", method, err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, rpcURL, bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("build aria2 rpc %s: %w", method, err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("aria2 rpc %s: %w", method, err)
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("read aria2 rpc %s response: %w", method, err)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, &Aria2Error{msg: fmt.Sprintf("aria2 RPC %s failed with HTTP %d", method, resp.StatusCode)}
	}
	var payload rpcResponse
	if err := json.Unmarshal(data, &payload); err != nil {
		return nil, &Aria2Error{msg: fmt.Sprintf("aria2 RPC %s returned invalid response", method)}
	}
	if payload.Error != nil {
		msg := payload.Error.Message
		if msg == "" {
			msg = "aria2 RPC error"
		}
		return nil, &Aria2Error{msg: msg}
	}
	return payload.Result, nil
}

// AddURI mirrors aria2.addUri with dir/out options.
func (c *Client) AddURI(ctx context.Context, rawurl, dir, out string, extra map[string]string) (string, error) {
	options := map[string]any{"dir": dir, "out": out}
	for k, v := range extra {
		options[k] = v
	}
	result, err := c.rpc(ctx, "aria2.addUri", []any{[]string{rawurl}, options})
	if err != nil {
		return "", err
	}
	var gid string
	if err := json.Unmarshal(result, &gid); err != nil {
		return "", &Aria2Error{msg: fmt.Sprintf("unexpected addUri result: %s", result)}
	}
	return gid, nil
}

// Pause mirrors aria2.pause.
func (c *Client) Pause(ctx context.Context, gid string) error {
	_, err := c.rpc(ctx, "aria2.pause", []any{gid})
	return err
}

// Unpause mirrors aria2.unpause.
func (c *Client) Unpause(ctx context.Context, gid string) error {
	_, err := c.rpc(ctx, "aria2.unpause", []any{gid})
	return err
}

// Remove mirrors aria2.remove.
func (c *Client) Remove(ctx context.Context, gid string) error {
	_, err := c.rpc(ctx, "aria2.remove", []any{gid})
	return err
}

// PauseAll mirrors aria2.pauseAll.
func (c *Client) PauseAll(ctx context.Context) error {
	_, err := c.rpc(ctx, "aria2.pauseAll", nil)
	return err
}

// UnpauseAll mirrors aria2.unpauseAll (exposed for completeness; the
// worker's resume-all deliberately goes through the scheduler instead).
func (c *Client) UnpauseAll(ctx context.Context) error {
	_, err := c.rpc(ctx, "aria2.unpauseAll", nil)
	return err
}

// ChangeGlobalOption mirrors aria2.changeGlobalOption.
func (c *Client) ChangeGlobalOption(ctx context.Context, options map[string]string) error {
	converted := make(map[string]any, len(options))
	for k, v := range options {
		converted[k] = v
	}
	_, err := c.rpc(ctx, "aria2.changeGlobalOption", []any{converted})
	return err
}

func atoiLoose(v any) int64 {
	switch t := v.(type) {
	case float64:
		return int64(t)
	case string:
		n, _ := strconv.ParseInt(strings.TrimSpace(t), 10, 64)
		return n
	case json.Number:
		n, _ := t.Int64()
		return n
	default:
		return 0
	}
}

// Status mirrors aria2.tellStatus normalization.
func (c *Client) Status(ctx context.Context, gid string) (StatusResult, error) {
	keys := []string{"status", "totalLength", "completedLength", "downloadSpeed", "errorMessage", "errorCode"}
	result, err := c.rpc(ctx, "aria2.tellStatus", []any{gid, keys})
	if err != nil {
		return StatusResult{}, err
	}
	var m map[string]any
	if err := json.Unmarshal(result, &m); err != nil {
		return StatusResult{}, &Aria2Error{msg: fmt.Sprintf("unexpected tellStatus result for %s: %s", gid, result)}
	}
	out := StatusResult{
		Status:        stringVal(m["status"]),
		Completed:     atoiLoose(m["completedLength"]),
		DownloadSpeed: atoiLoose(m["downloadSpeed"]),
	}
	if total := atoiLoose(m["totalLength"]); total > 0 {
		out.Total = &total
	}
	if s, ok := m["errorMessage"].(string); ok && s != "" {
		out.Error = &s
	}
	if code := atoiLoose(m["errorCode"]); code > 0 {
		out.ErrorCode = &code
	}
	return out, nil
}

func stringVal(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return ""
}
