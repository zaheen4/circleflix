// Package updateinstall performs opt-in self-updates: fetch the
// latest release asset and its SHA256SUMS entry, verify the checksum
// before touching the installed executable, then either swap the
// binary (Linux: keep the previous binary as a versioned backup and
// restart the user service detached) or launch the downloaded Setup
// installer (Windows Setup installs only; it closes the running app
// and relaunches the new version itself).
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
	// OnProgress reports download progress (bytes so far, total:
	// -1 when the server sent no content length), called as chunks
	// stream in. Nil disables reporting.
	OnProgress func(downloaded, total int64)
	// SetupInstallLocation reports the registered Setup install
	// directory on Windows (tests inject it); nil uses the real
	// uninstall registry key.
	SetupInstallLocation func() (string, bool)
	// LaunchSetup starts the downloaded Windows Setup installer
	// detached (tests observe it); nil uses the platform launcher.
	LaunchSetup func(path string) error
}

func (o Options) withDefaults() Options {
	if o.RepoSlug == "" {
		o.RepoSlug = "zaheen4/circleflix"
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

// AssetNameFor is the published release asset an in-app install
// downloads for this platform: the Linux binary, or the Windows
// Setup installer for version (without the leading v).
func AssetNameFor(goos, version string) string {
	if goos == "windows" {
		return "CircleFlix-Setup-" + version + ".exe"
	}
	return LinuxAssetName
}

var portableTruthy = map[string]bool{"1": true, "true": true, "yes": true, "on": true}

// PortableInstall mirrors the config layer's portable detection: a
// portable.txt marker beside the executable, or the
// CIRCLEFLIX_PORTABLE env switch. Portable builds own their
// directories, so they never take the Setup-installer path.
func PortableInstall(exeDir string) bool {
	if v, ok := os.LookupEnv("CIRCLEFLIX_PORTABLE"); ok && portableTruthy[strings.ToLower(strings.TrimSpace(v))] {
		return true
	}
	if exeDir == "" {
		return false
	}
	_, err := os.Stat(filepath.Join(exeDir, "portable.txt"))
	return err == nil
}

// sameDir compares two directory paths cleaned and case-insensitively
// (Windows paths are case-insensitive; registry values may carry a
// trailing separator).
func sameDir(a, b string) bool {
	return strings.EqualFold(filepath.Clean(a), filepath.Clean(b))
}

// setupInstalled reports whether the running executable sits in the
// directory the Windows Setup installer registered for this app.
func (o Options) setupInstalled() bool {
	loc := ""
	found := false
	if o.SetupInstallLocation != nil {
		loc, found = o.SetupInstallLocation()
	} else {
		loc, found = registrySetupInstallLocation()
	}
	if !found || loc == "" || o.ExePath == "" {
		return false
	}
	return sameDir(loc, filepath.Dir(o.ExePath))
}

// Supported reports whether this build can self-install: Linux
// script installs and Windows Setup installs, stamped version only
// (dev builds never prompt).
func Supported(o Options) error {
	o = o.withDefaults()
	if o.CurrentVersion == "" || o.CurrentVersion == "dev" {
		return fmt.Errorf("dev builds do not check for updates")
	}
	switch o.GOOS {
	case "linux":
		if o.ExePath == "" {
			return fmt.Errorf("cannot locate the running executable to replace")
		}
	case "windows":
		if o.ExePath == "" {
			return fmt.Errorf("cannot locate the running executable")
		}
		if PortableInstall(filepath.Dir(o.ExePath)) {
			return fmt.Errorf("portable installs update by downloading the new portable zip from the release page")
		}
		if !o.setupInstalled() {
			return fmt.Errorf("in-app updates on Windows require a Setup install; download the installer from the release page")
		}
	default:
		return fmt.Errorf("in-app updates are available for Linux script installs and Windows Setup installs only; download the installer for this platform from the release page")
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

// maxAssetBytes caps one downloaded update asset (the Setup
// installer with bundled ffmpeg/mpv is the largest published asset).
const maxAssetBytes = 512 << 20

type progressWriter struct {
	w     io.Writer
	total int64
	cb    func(downloaded, total int64)
	n     int64
}

func (p *progressWriter) Write(b []byte) (int, error) {
	n, err := p.w.Write(b)
	p.n += int64(n)
	if p.cb != nil {
		p.cb(p.n, p.total)
	}
	return n, err
}

// downloadStream GETs url, streaming the body into w while hashing
// it and reporting progress. It returns the hex SHA256 of what was
// downloaded. The response size is capped at maxAssetBytes.
func downloadStream(ctx context.Context, o Options, url string, w io.Writer) (string, error) {
	reqCtx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, url, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", "CircleFlix/"+o.CurrentVersion)
	resp, err := o.client().Do(req)
	if err != nil {
		return "", err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("download failed with HTTP %d: %s", resp.StatusCode, url)
	}
	total := resp.ContentLength // -1 when unknown
	hash := sha256.New()
	pw := &progressWriter{w: io.MultiWriter(w, hash), total: total, cb: o.OnProgress}
	if _, err := io.Copy(pw, io.LimitReader(resp.Body, maxAssetBytes+1)); err != nil {
		return "", err
	}
	if pw.n > maxAssetBytes {
		return "", fmt.Errorf("download exceeds the %d MiB update size limit; refusing to install", maxAssetBytes>>20)
	}
	if o.OnProgress != nil {
		o.OnProgress(pw.n, pw.n)
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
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

// fetchExpectedChecksum downloads SHA256SUMS.txt for the release
// and returns the recorded hash for the asset.
func fetchExpectedChecksum(ctx context.Context, o Options, latest, asset string) (string, error) {
	sums, err := fetchBytes(ctx, o, downloadURL(o, latest, "SHA256SUMS.txt"))
	if err != nil {
		return "", fmt.Errorf("fetch checksums: %w", err)
	}
	expected, ok := ChecksumFor(sums, asset)
	if !ok {
		return "", fmt.Errorf("SHA256SUMS.txt has no entry for %s; refusing to install an unverified binary", asset)
	}
	return expected, nil
}

// Install downloads and verifies the update asset, then dispatches
// per platform: Linux swaps the binary (keeping a versioned backup)
// and restarts the service; Windows launches the downloaded Setup
// installer, which closes the running app and relaunches the new
// version. On any failure before the swap/launch the installed
// executable is untouched; a failed Linux swap restores the backup.
func Install(ctx context.Context, o Options, latest string) (Result, error) {
	o = o.withDefaults()
	if err := Supported(o); err != nil {
		return Result{}, err
	}
	latest = stripLeadingV(latest)
	asset := o.AssetName
	if asset == "" {
		asset = AssetNameFor(o.GOOS, latest)
	}
	res := Result{From: o.CurrentVersion, To: latest, Asset: asset}
	if o.GOOS == "windows" {
		return installWindows(ctx, o, latest, asset, res)
	}
	return installLinux(ctx, o, latest, asset, res)
}

func installLinux(ctx context.Context, o Options, latest, asset string, res Result) (Result, error) {
	exeDir := filepath.Dir(o.ExePath)
	backupPath := filepath.Join(exeDir, "circleflix.bak-"+latest)
	res.BackupPath = backupPath

	expected, err := fetchExpectedChecksum(ctx, o, latest, asset)
	if err != nil {
		return res, err
	}

	// Stage beside the executable so the final rename is atomic;
	// stream straight into the staged file (no in-memory copy).
	tmp, err := os.CreateTemp(exeDir, ".circleflix-update-*")
	if err != nil {
		return res, fmt.Errorf("stage update: %w", err)
	}
	tmpName := tmp.Name()
	defer func() { _ = os.Remove(tmpName) }()

	actual, err := downloadStream(ctx, o, downloadURL(o, latest, asset), tmp)
	if err != nil {
		_ = tmp.Close()
		return res, fmt.Errorf("download update: %w", err)
	}
	if actual != expected {
		_ = tmp.Close()
		return res, fmt.Errorf("checksum mismatch for %s (expected %s, got %s); refusing to install", asset, expected, actual)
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

func installWindows(ctx context.Context, o Options, latest, asset string, res Result) (Result, error) {
	expected, err := fetchExpectedChecksum(ctx, o, latest, asset)
	if err != nil {
		return res, err
	}

	// Stage in the temp directory under a per-version name so
	// repeat updates overwrite rather than accumulate installers.
	tmp, err := os.CreateTemp("", "CircleFlix-Setup-"+latest+"-*.exe")
	if err != nil {
		return res, fmt.Errorf("stage update: %w", err)
	}
	tmpName := tmp.Name()

	actual, err := downloadStream(ctx, o, downloadURL(o, latest, asset), tmp)
	if err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return res, fmt.Errorf("download update: %w", err)
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return res, fmt.Errorf("stage update: %w", err)
	}
	if actual != expected {
		_ = os.Remove(tmpName)
		return res, fmt.Errorf("checksum mismatch for %s (expected %s, got %s); refusing to install", asset, expected, actual)
	}

	launch := o.LaunchSetup
	if launch == nil {
		launch = launchSetupDetached
	}
	if err := launch(tmpName); err != nil {
		_ = os.Remove(tmpName)
		return res, fmt.Errorf("launch installer: %w", err)
	}
	// Best-effort cleanup: the running installer locks the file, so
	// retry briefly; if this process is closed by the installer
	// first, the OS temp sweep reclaims it later.
	go func() {
		for range 60 {
			if err := os.Remove(tmpName); err == nil {
				return
			}
			time.Sleep(time.Second)
		}
	}()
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
	return matches
}
