// Package updateinstall performs opt-in Linux self-updates: fetch the
// latest release binary and its SHA256SUMS entry, verify the checksum
// before touching the installed executable, keep the previous binary
// as a versioned backup, and restart the user service detached.
// Callers own consent (button click, --yes) and version comparison.
package updateinstall

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

// LinuxAssetName is the published release binary install.sh fetches.
const LinuxAssetName = "CircleFlix-linux-amd64"

// Options parameterizes one install. Zero values take production
// defaults; tests inject a local server and a temp executable.
type Options struct {
	RepoSlug       string
	CurrentVersion string
	AssetName      string
	// BaseURL is the github.com web root (tests point it at httptest).
	BaseURL    string
	HTTPClient *http.Client
	ExePath    string
	GOOS       string
	// RestartCmd overrides the detached service-restart command
	// (tests observe it); nil uses systemd-run/systemctl on Linux.
	RestartCmd []string
}

func (o Options) withDefaults() Options {
	if o.RepoSlug == "" {
		o.RepoSlug = "zaheen4/circleflix"
	}
	if o.AssetName == "" {
		o.AssetName = LinuxAssetName
	}
	if o.BaseURL == "" {
		o.BaseURL = "https://github.com"
	}
	o.BaseURL = strings.TrimSuffix(o.BaseURL, "/")
	if o.GOOS == "" {
		o.GOOS = runtime.GOOS
	}
	if o.ExePath == "" {
		if exe, err := os.Executable(); err == nil {
			o.ExePath = exe
		}
	}
	return o
}

func (o Options) client() *http.Client {
	if o.HTTPClient != nil {
		return o.HTTPClient
	}
	return &http.Client{Timeout: 10 * time.Minute}
}

func stripLeadingV(v string) string {
	v = strings.TrimSpace(v)
	if strings.HasPrefix(strings.ToLower(v), "v") {
		return v[1:]
	}
	return v
}

// Supported reports whether this build can self-install: Linux only,
// stamped version (dev builds never prompt).
func Supported(o Options) error {
	o = o.withDefaults()
	if o.GOOS != "linux" {
		return fmt.Errorf("in-app updates are available for Linux script installs only; download the installer for this platform from the release page")
	}
	if o.CurrentVersion == "" || o.CurrentVersion == "dev" {
		return fmt.Errorf("dev builds do not check for updates")
	}
	if o.ExePath == "" {
		return fmt.Errorf("cannot locate the running executable to replace")
	}
	return nil
}

// ResolveLatest finds the latest release tag via the /releases/latest
// redirect, without GitHub API quota.
func ResolveLatest(ctx context.Context, o Options) (string, error) {
	o = o.withDefaults()
	reqCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, o.BaseURL+"/"+o.RepoSlug+"/releases/latest", nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", "CircleFlix/"+o.CurrentVersion)
	client := *o.client()
	client.CheckRedirect = func(_ *http.Request, _ []*http.Request) error {
		return http.ErrUseLastResponse
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("latest release probe failed: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	switch resp.StatusCode {
	case http.StatusMovedPermanently, http.StatusFound, http.StatusSeeOther,
		http.StatusTemporaryRedirect, http.StatusPermanentRedirect:
	default:
		return "", fmt.Errorf("latest release probe failed with HTTP %d", resp.StatusCode)
	}
	loc := resp.Header.Get("Location")
	base, err := url.Parse(o.BaseURL + "/" + o.RepoSlug + "/releases/latest")
	if err != nil {
		return "", err
	}
	ref, err := url.Parse(loc)
	if err != nil {
		return "", fmt.Errorf("latest release redirect invalid: %w", err)
	}
	resolved := base.ResolveReference(ref)
	if resolved.Scheme != base.Scheme || !strings.EqualFold(resolved.Host, base.Host) {
		return "", fmt.Errorf("latest release redirect escaped expected host: %q", loc)
	}
	idx := strings.LastIndex(resolved.Path, "/tag/")
	if idx < 0 {
		return "", fmt.Errorf("latest release redirect missing tag: %q", loc)
	}
	tag := strings.TrimSuffix(resolved.Path[idx+len("/tag/"):], "/")
	if unq, err := url.PathUnescape(tag); err == nil {
		tag = unq
	}
	if tag == "" {
		return "", fmt.Errorf("latest release redirect missing tag: %q", loc)
	}
	return stripLeadingV(tag), nil
}

func downloadURL(o Options, version, asset string) string {
	return o.BaseURL + "/" + o.RepoSlug + "/releases/download/v" + version + "/" + asset
}

func fetchBytes(ctx context.Context, o Options, url string) ([]byte, error) {
	reqCtx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "CircleFlix/"+o.CurrentVersion)
	resp, err := o.client().Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("download failed with HTTP %d: %s", resp.StatusCode, url)
	}
	return io.ReadAll(io.LimitReader(resp.Body, 512<<20))
}

// ChecksumFor extracts the SHA256SUMS entry for asset.
func ChecksumFor(sums []byte, asset string) (string, bool) {
	for _, line := range strings.Split(string(sums), "\n") {
		fields := strings.Fields(line)
		if len(fields) == 2 && fields[1] == asset {
			return strings.ToLower(fields[0]), true
		}
		if len(fields) == 3 && fields[2] == asset { // "*asset" binary marker split
			return strings.ToLower(fields[0]), true
		}
	}
	return "", false
}

// Result describes a completed install.
type Result struct {
	From       string `json:"from"`
	To         string `json:"to"`
	Asset      string `json:"asset"`
	BackupPath string `json:"backup_path"`
}

// Install downloads, verifies, swaps, and restarts. On any failure
// before the swap the installed executable is untouched; a failed
// swap restores the backup.
func Install(ctx context.Context, o Options, latest string) (Result, error) {
	o = o.withDefaults()
	if err := Supported(o); err != nil {
		return Result{}, err
	}
	latest = stripLeadingV(latest)
	res := Result{From: o.CurrentVersion, To: latest, Asset: o.AssetName}
	exeDir := filepath.Dir(o.ExePath)
	backupPath := filepath.Join(exeDir, "circleflix.bak-"+latest)
	res.BackupPath = backupPath

	sums, err := fetchBytes(ctx, o, downloadURL(o, latest, "SHA256SUMS.txt"))
	if err != nil {
		return res, fmt.Errorf("fetch checksums: %w", err)
	}
	expected, ok := ChecksumFor(sums, o.AssetName)
	if !ok {
		return res, fmt.Errorf("SHA256SUMS.txt has no entry for %s; refusing to install an unverified binary", o.AssetName)
	}
	assetBytes, err := fetchBytes(ctx, o, downloadURL(o, latest, o.AssetName))
	if err != nil {
		return res, fmt.Errorf("download update: %w", err)
	}
	sum := sha256.Sum256(assetBytes)
	actual := hex.EncodeToString(sum[:])
	if actual != expected {
		return res, fmt.Errorf("checksum mismatch for %s (expected %s, got %s); refusing to install", o.AssetName, expected, actual)
	}

	// Stage beside the executable so the final rename is atomic.
	tmp, err := os.CreateTemp(exeDir, ".circleflix-update-*")
	if err != nil {
		return res, fmt.Errorf("stage update: %w", err)
	}
	tmpName := tmp.Name()
	defer func() { _ = os.Remove(tmpName) }()
	if _, err := tmp.Write(assetBytes); err != nil {
		_ = tmp.Close()
		return res, fmt.Errorf("stage update: %w", err)
	}
	if err := tmp.Chmod(0o755); err != nil {
		_ = tmp.Close()
		return res, fmt.Errorf("stage update: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return res, fmt.Errorf("stage update: %w", err)
	}

	// Keep the old binary first, then swap; restore on failure.
	if err := os.Rename(o.ExePath, backupPath); err != nil {
		return res, fmt.Errorf("back up current binary: %w", err)
	}
	if err := os.Rename(tmpName, o.ExePath); err != nil {
		_ = os.Rename(backupPath, o.ExePath)
		return res, fmt.Errorf("install new binary: %w", err)
	}
	if err := RestartService(ctx, o); err != nil {
		return res, fmt.Errorf("update installed to %s (backup at %s) but restart failed: %w", latest, backupPath, err)
	}
	return res, nil
}

// RestartServiceDetached restarts the user service detached from this
// process so the swap survives. Exported wrapper for tests/callers
// that install without Install.
func RestartService(ctx context.Context, o Options) error {
	o = o.withDefaults()
	argv := o.RestartCmd
	if len(argv) == 0 {
		systemctl, sysErr := exec.LookPath("systemctl")
		if sysErr != nil {
			return fmt.Errorf("systemctl not found; restart manually: systemctl --user restart circleflix")
		}
		if runner, err := exec.LookPath("systemd-run"); err == nil {
			argv = []string{runner, "--user", "--collect", "--unit=circleflix-update", systemctl, "--user", "restart", "circleflix"}
		} else {
			argv = []string{systemctl, "--user", "restart", "circleflix"}
		}
	}
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Stdout = nil
	cmd.Stderr = nil
	cmd.Stdin = nil
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start service restart: %w", err)
	}
	// Detached: do not Wait (systemd-run returns immediately; a bare
	// systemctl child is reparented when we exit under restart).
	go func() { _ = cmd.Wait() }()
	return nil
}

// BackupVersions lists versioned backups beside the executable
// (doctor reporting / manual rollback).
func BackupVersions(exePath string) []string {
	if exePath == "" {
		if exe, err := os.Executable(); err == nil {
			exePath = exe
		} else {
			return nil
		}
	}
	matches, _ := filepath.Glob(filepath.Join(filepath.Dir(exePath), "circleflix.bak-*"))
	out := []string{}
	for _, m := range matches {
		out = append(out, m)
	}
	return out
}
