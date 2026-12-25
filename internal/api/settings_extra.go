package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/danielgtaylor/huma/v2"
)

// githubAPIBase is the GitHub API root (tests override with httptest).
var githubAPIBase = "https://api.github.com"

// githubWebBase is the github.com web root used for the
// /releases/latest redirect probe (tests override with httptest).
var githubWebBase = "https://github.com"

// pickerMu serializes folder pickers process-wide: only one native
// dialog may be open at a time.
var pickerMu sync.Mutex

// PlayerTestOut mirrors api/settings.test_player's response dict.
type PlayerTestOut struct {
	OK               bool    `json:"ok"`
	Binary           *string `json:"binary"`
	VersionFirstLine *string `json:"version_first_line"`
	Error            *string `json:"error"`
	Detail           *string `json:"detail"`
}

// PickFolderOut mirrors the picker endpoint's response dict.
type PickFolderOut struct {
	Path      *string `json:"path"`
	Cancelled bool    `json:"cancelled"`
}

type pickFolderOutput struct{ Body PickFolderOut }

type pickFolderInput struct {
	Body struct {
		Start *string `json:"start,omitempty" nullable:"true"`
	}
}
type playerTestOutput struct{ Body PlayerTestOut }

type playerTestInput struct {
	Body struct {
		Mode       *string `json:"mode,omitempty" nullable:"true"`
		PlayerPath *string `json:"player_path,omitempty" nullable:"true"`
	}
}

func registerSettingsExtra(api huma.API, s *Server) {
	huma.Register(api, huma.Operation{
		OperationID: "pick_library_folder_api_settings_library_pick_post",
		Middlewares: huma.Middlewares{remoteAddrMiddleware},
		Method:      http.MethodPost,
		Path:        "/api/settings/library/pick",
		Summary:     "Pick Library Folder",
		Tags:        []string{"settings"},
	}, func(ctx context.Context, in *pickFolderInput) (*pickFolderOutput, error) {
		if err := s.openGuards(remoteAddrFromCtx(ctx)); err != nil {
			return nil, err
		}
		if !pickerMu.TryLock() {
			return nil, httpErr(http.StatusConflict, "Folder picker is already open")
		}
		defer pickerMu.Unlock()
		start := ""
		if in.Body.Start != nil {
			start = *in.Body.Start
		}
		chosen, err := s.pickFolder(ctx, start)
		if err != nil {
			var derr *detailError
			if errorsAsDetail(err, &derr) {
				return nil, err
			}
			return nil, httpErr(http.StatusBadGateway, err.Error())
		}
		return &pickFolderOutput{Body: PickFolderOut{Path: chosen, Cancelled: chosen == nil}}, nil
	})

	huma.Register(api, huma.Operation{
		OperationID: "test_player_api_settings_player_test_post",
		Middlewares: huma.Middlewares{remoteAddrMiddleware},
		Method:      http.MethodPost,
		Path:        "/api/settings/player/test",
		Summary:     "Test Player",
		Tags:        []string{"settings"},
	}, func(ctx context.Context, in *playerTestInput) (*playerTestOutput, error) {
		if err := s.openGuards(remoteAddrFromCtx(ctx)); err != nil {
			return nil, err
		}
		mode := ""
		if in.Body.Mode != nil {
			mode = *in.Body.Mode
		}
		playerPath := ""
		if in.Body.PlayerPath != nil {
			playerPath = *in.Body.PlayerPath
		}
		return &playerTestOutput{Body: s.testPlayer(ctx, mode, playerPath)}, nil
	})

	huma.Register(api, huma.Operation{
		OperationID: "check_update_now_api_settings_update_check_now_post",
		Method:      http.MethodPost,
		Path:        "/api/settings/update-check/now",
		Summary:     "Check Update Now",
		Tags:        []string{"settings"},
	}, func(ctx context.Context, _ *struct{}) (*updateCheckOutput, error) {
		out := s.performUpdateCheck(ctx)
		return &updateCheckOutput{Body: out}, nil
	})
}

func playbackStrp(v string) *string { return &v }

func errorsAsDetail(err error, target **detailError) bool {
	for err != nil {
		if v, ok := err.(*detailError); ok {
			*target = v
			return true
		}
		type unwrapper interface{ Unwrap() error }
		u, ok := err.(unwrapper)
		if !ok {
			return false
		}
		err = u.Unwrap()
	}
	return false
}

// ---- folder picker -----------------------------------------------------

func (s *Server) pickFolder(ctx context.Context, start string) (*string, error) {
	resolved := s.resolvePickStart(start)
	if s.deps.PickFolder != nil {
		return s.deps.PickFolder(resolved)
	}
	return defaultPickFolder(ctx, resolved)
}

// resolvePickStart picks the directory the dialog opens in: the
// requested start when it is an existing directory, else the
// configured library path when usable, else the user's home.
func (s *Server) resolvePickStart(start string) string {
	homeDir, _ := os.UserHomeDir()
	start = pathFromUser(start, homeDir)
	if isExistingDir(start) {
		return start
	}
	if s.deps.Config != nil && isExistingDir(s.deps.Config.LibraryPath) {
		return s.deps.Config.LibraryPath
	}
	home, _ := os.UserHomeDir()
	return home
}

func isExistingDir(path string) bool {
	if path == "" {
		return false
	}
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

const pickerUnavailableDetail = "No folder picker available on this system — type the path manually"

const pickerTimeout = 600 * time.Second

// pickerError carries Python's exact user-facing picker messages (the
// capitalization is parity text, not a formatted error string).
type pickerError struct{ msg string }

func (e *pickerError) Error() string { return e.msg }

// runPicker mirrors _run_picker: bounded subprocess with captured output.
func runPicker(ctx context.Context, argv []string) (stdout, stderr string, exitCode int, err error) {
	ctx, cancel := context.WithTimeout(ctx, pickerTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	hideConsoleWindow(cmd)
	var outBuf, errBuf strings.Builder
	cmd.Stdout = &outBuf
	cmd.Stderr = &errBuf
	runErr := cmd.Run()
	if ctx.Err() != nil {
		return "", "", -1, &pickerError{msg: "Folder picker timed out"}
	}
	if runErr != nil {
		var exitErr *exec.ExitError
		if !errorsAsExit(runErr, &exitErr) {
			return "", "", -1, &pickerError{msg: fmt.Sprintf("Could not launch folder picker: %v", runErr)}
		}
		return outBuf.String(), errBuf.String(), exitErr.ExitCode(), nil
	}
	return outBuf.String(), errBuf.String(), 0, nil
}

func errorsAsExit(err error, target **exec.ExitError) bool {
	for err != nil {
		if v, ok := err.(*exec.ExitError); ok {
			*target = v
			return true
		}
		type unwrapper interface{ Unwrap() error }
		u, ok := err.(unwrapper)
		if !ok {
			return false
		}
		err = u.Unwrap()
	}
	return false
}

// pickerChoice mirrors _picker_choice.
func pickerChoice(stdout, stderr string, exitCode int, cancelCodes []int) (*string, error) {
	chosen := strings.TrimSpace(stdout)
	if chosen != "" {
		return &chosen, nil
	}
	for _, code := range cancelCodes {
		if exitCode == code {
			return nil, nil
		}
	}
	firstLine := ""
	if lines := strings.Split(strings.TrimSpace(stderr), "\n"); len(lines) > 0 {
		firstLine = strings.TrimSpace(lines[0])
	}
	suffix := ""
	if firstLine != "" {
		suffix = ": " + firstLine
	}
	return nil, &pickerError{msg: fmt.Sprintf("Folder picker failed (exit %d)%s", exitCode, suffix)}
}

func defaultPickFolder(ctx context.Context, startDir string) (*string, error) {
	if runtimeGOOS() == "windows" {
		return pickFolderWindows(ctx, startDir)
	}
	return pickFolderLinux(ctx, startDir)
}

func pickFolderLinux(ctx context.Context, startDir string) (*string, error) {
	if os.Getenv("DISPLAY") == "" && os.Getenv("WAYLAND_DISPLAY") == "" {
		return nil, httpErr(http.StatusNotImplemented, pickerUnavailableDetail)
	}
	if zenity, err := exec.LookPath("zenity"); err == nil {
		stdout, stderr, code, err := runPicker(ctx, []string{zenity, "--file-selection", "--directory"})
		if err != nil {
			return nil, err
		}
		return pickerChoice(stdout, stderr, code, []int{0, 1})
	}
	if kdialog, err := exec.LookPath("kdialog"); err == nil {
		home := startDir
		if home == "" {
			home, _ = os.UserHomeDir()
		}
		stdout, stderr, code, err := runPicker(ctx, []string{kdialog, "--getexistingdirectory", home})
		if err != nil {
			return nil, err
		}
		return pickerChoice(stdout, stderr, code, []int{0, 1})
	}
	return nil, httpErr(http.StatusNotImplemented, pickerUnavailableDetail)
}

// ---- player test -------------------------------------------------------

// testPlayer mirrors settings.test_player: probe a candidate player with
// `--version` (no shell, 3s timeout); never fails the request.
func (s *Server) testPlayer(ctx context.Context, mode, playerPath string) PlayerTestOut {
	fail := func(msg string) PlayerTestOut {
		return PlayerTestOut{OK: false, Error: &msg}
	}
	normalized := ""
	if strings.TrimSpace(mode) != "" {
		m := strings.ToLower(strings.TrimSpace(mode))
		if !allowedModes[m] {
			return fail(fmt.Sprintf("Invalid player mode %s: expected one of ['auto', 'mpv', 'none', 'vlc']", pythonRepr(mode)))
		}
		normalized = m
	}
	if normalized == "none" {
		return fail("player is disabled (mode=none); nothing to probe")
	}
	detected := s.detectPlayerFresh
	var binary *string
	if strings.TrimSpace(playerPath) != "" {
		raw := expandUserPath(strings.TrimSpace(playerPath))
		if info, err := os.Stat(raw); err == nil && !info.IsDir() {
			binary = &raw
		} else if !strings.Contains(raw, "/") && !strings.Contains(raw, "\\") {
			if hit, err := exec.LookPath(raw); err == nil {
				binary = &hit
			}
		}
		if binary == nil {
			return fail(fmt.Sprintf("player binary not found: %s", pythonRepr(playerPath)))
		}
	} else if modeForDetection := normalized; modeForDetection == "vlc" || modeForDetection == "mpv" {
		d := detected(modeForDetection, "")
		binary = d.Binary
		if binary == nil {
			return fail(fmt.Sprintf("no %s binary found by discovery", modeForDetection))
		}
	} else {
		d := detected(mode, "")
		binary = d.Binary
		if binary == nil {
			return fail("no trackable player binary found by discovery")
		}
	}
	// Windows VLC is a GUI binary whose `--version` may never
	// exit promptly; read the stamped PE version instead of executing.
	// An MPC binary can still arrive via a custom player path test,
	// so keep the same guard for it by filename.
	baseLower := strings.ToLower(filepath.Base(*binary))
	if normalized == "vlc" ||
		strings.Contains(baseLower, "vlc") || strings.Contains(baseLower, "mpc") {
		if v := windowsFileVersion(*binary); v != "" {
			label := "Player"
			switch {
			case normalized == "vlc" || strings.Contains(baseLower, "vlc"):
				label = "VLC"
			case strings.Contains(baseLower, "mpc"):
				label = "MPC"
			}
			line := label + " " + strings.ReplaceAll(v, ",", ".")
			return PlayerTestOut{OK: true, Binary: binary, VersionFirstLine: &line}
		}
	}
	stdout, stderr, exitCode, err := s.runPlayerVersion(ctx, *binary)
	if err != nil {
		if strings.Contains(err.Error(), "timed out") {
			return PlayerTestOut{OK: false, Binary: binary, Detail: stderrTail(stderr),
				Error: playbackStrp("timed out after 3s running --version")}
		}
		return PlayerTestOut{OK: false, Binary: binary, Error: playbackStrp(fmt.Sprintf("could not execute %s: %v", pythonRepr(*binary), err))}
	}
	output := stdout
	if output == "" {
		output = stderr
	}
	var firstLine *string
	if trimmed := strings.TrimSpace(output); trimmed != "" {
		line := strings.TrimSpace(strings.Split(trimmed, "\n")[0])
		firstLine = &line
	}
	if exitCode != 0 || firstLine == nil {
		var errorText string
		if firstLine == nil {
			errorText = fmt.Sprintf("--version exited %d without output", exitCode)
		} else {
			errorText = fmt.Sprintf("--version exited %d", exitCode)
		}
		tail := stderrTail(stderr)
		if tail != nil {
			errorText = errorText + ": " + *tail
		}
		return PlayerTestOut{OK: false, Binary: binary, VersionFirstLine: firstLine, Error: &errorText, Detail: tail}
	}
	return PlayerTestOut{OK: true, Binary: binary, VersionFirstLine: firstLine}
}

func (s *Server) runPlayerVersion(ctx context.Context, binary string) (stdout, stderr string, exitCode int, err error) {
	if s.deps.PlayerTestRunner != nil {
		return s.deps.PlayerTestRunner(binary)
	}
	runCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	cmd := exec.CommandContext(runCtx, binary, "--version")
	hideConsoleWindow(cmd)
	var outBuf, errBuf strings.Builder
	cmd.Stdout = &outBuf
	cmd.Stderr = &errBuf
	runErr := cmd.Run()
	if runCtx.Err() == context.DeadlineExceeded {
		return outBuf.String(), errBuf.String(), -1, fmt.Errorf("timed out")
	}
	if runErr != nil {
		var exitErr *exec.ExitError
		if errorsAsExit(runErr, &exitErr) {
			return outBuf.String(), errBuf.String(), exitErr.ExitCode(), nil
		}
		return outBuf.String(), errBuf.String(), -1, runErr
	}
	return outBuf.String(), errBuf.String(), 0, nil
}

// stderrTail mirrors _stderr_tail: last ~300 chars stripped.
func stderrTail(stderr string) *string {
	text := strings.TrimSpace(stderr)
	if text == "" {
		return nil
	}
	if len(text) > 300 {
		text = text[len(text)-300:]
	}
	return &text
}

func expandUserPath(p string) string {
	if p == "~" || strings.HasPrefix(p, "~/") {
		if home, err := os.UserHomeDir(); err == nil {
			if p == "~" {
				return home
			}
			return filepath.Join(home, p[2:])
		}
	}
	return p
}

// ---- update check now ----------------------------------------------------

// stripLeadingV mirrors update_check._strip_leading_v.
func stripLeadingV(version string) string {
	text := strings.TrimSpace(version)
	if strings.HasPrefix(strings.ToLower(text), "v") {
		return text[1:]
	}
	return text
}

// performUpdateCheck mirrors update_check.perform_check: fetch, persist,
// return the payload; failures never 500 and record the attempt.
func (s *Server) performUpdateCheck(ctx context.Context) UpdateCheckOut {
	cfg := s.deps.Config
	path := cfg.UpdateCheckPath()
	checkedAt := time.Now().UTC().Format("2006-01-02T15:04:05.999999+00:00")
	if s.deps.AppVersion == "dev" {
		// Dev builds never touch the network for update checks.
		out := s.updateCheckPayload()
		out.CheckedAt = &checkedAt
		return out
	}
	priorLatest, _ := readUpdateCheckState(path)
	latest, releaseURL, err := s.fetchLatestRelease(ctx)
	if err != nil {
		if writeErr := writeUpdateCheckState(path, checkedAt, priorLatest); writeErr != nil {
			s.deps.Logger.Warn("could not persist update-check attempt", "error", writeErr)
		}
		out := s.updateCheckPayload()
		out.CheckedAt = &checkedAt
		out.LatestVersion = priorLatest
		out.UpdateAvailable = isNewerVersion(priorLatest, s.deps.AppVersion)
		errText := fmt.Sprintf("Update check failed: %v", err)
		out.Error = &errText
		return out
	}
	if writeErr := writeUpdateCheckState(path, checkedAt, &latest); writeErr != nil {
		s.deps.Logger.Warn("could not persist update-check state", "error", writeErr)
	}
	out := s.updateCheckPayload()
	out.CheckedAt = &checkedAt
	out.LatestVersion = &latest
	out.UpdateAvailable = isNewerVersion(&latest, s.deps.AppVersion)
	if releaseURL != nil {
		out.ReleaseURL = releaseURL
	}
	return out
}

// AutoUpdateCheck is the startup path for the weekly check: when
// enabled, fetch at most once a week, gated on the persisted
// last-checked time. The manual "Check now" handler bypasses the
// gate via performUpdateCheck directly. Callers run this in a
// goroutine; it never blocks startup.
func (s *Server) AutoUpdateCheck(ctx context.Context) {
	cfg := s.deps.Config
	if cfg == nil || !cfg.UpdateCheckEnabled {
		return
	}
	_, lastChecked := readUpdateCheckState(cfg.UpdateCheckPath())
	if dueForUpdateCheck(lastChecked, time.Now()) {
		s.performUpdateCheck(ctx)
	}
}

func dueForUpdateCheck(lastChecked string, now time.Time) bool {
	if strings.TrimSpace(lastChecked) == "" {
		return true
	}
	t, err := time.Parse(time.RFC3339Nano, lastChecked)
	if err != nil {
		return true
	}
	return now.Sub(t) >= 7*24*time.Hour
}

func readUpdateCheckState(path string) (*string, string) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, ""
	}
	var raw map[string]any
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, ""
	}
	latest := ""
	if v, ok := raw["latest_version"].(string); ok && v != "" {
		latest = v
	}
	checked := ""
	if v, ok := raw["last_checked_at"].(string); ok {
		checked = v
	}
	if latest == "" {
		return nil, checked
	}
	return &latest, checked
}

func writeUpdateCheckState(path, checkedAt string, latest *string) error {
	state := map[string]any{"last_checked_at": checkedAt, "latest_version": nil}
	if latest != nil {
		state["latest_version"] = *latest
	}
	data, err := json.MarshalIndent(state, "", "  ")
	if err != nil {
		return err
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".update-check.tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer func() { _ = os.Remove(tmpName) }()
	if _, err := tmp.Write(append(data, '\n')); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpName, path)
}

// fetchLatestViaRedirect resolves the latest release tag from the
// /releases/latest redirect (302 -> /releases/tag/<tag>) without
// spending GitHub API quota — unauthenticated API limits are per-IP
// and shared/NAT addresses exhaust them quickly (observed HTTP 403
// with remaining=0 in normal use).
func fetchLatestViaRedirect(ctx context.Context, slug, version string) (string, *string, error) {
	reqCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, githubWebBase+"/"+slug+"/releases/latest", nil)
	if err != nil {
		return "", nil, err
	}
	req.Header.Set("User-Agent", "CircleFlix/"+version)
	client := &http.Client{
		Transport: http.DefaultTransport,
		CheckRedirect: func(_req *http.Request, _via []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	switch resp.StatusCode {
	case http.StatusMovedPermanently, http.StatusFound, http.StatusSeeOther,
		http.StatusTemporaryRedirect, http.StatusPermanentRedirect:
	default:
		return "", nil, fmt.Errorf("GitHub release redirect failed with HTTP %d", resp.StatusCode)
	}
	loc := resp.Header.Get("Location")
	base, err := url.Parse(strings.TrimSuffix(githubWebBase, "/") + "/" + slug + "/releases/latest")
	if err != nil {
		return "", nil, err
	}
	ref, err := url.Parse(loc)
	if err != nil {
		return "", nil, fmt.Errorf("GitHub release redirect invalid location: %w", err)
	}
	resolved := base.ResolveReference(ref)
	if resolved.Scheme != base.Scheme || !strings.EqualFold(resolved.Host, base.Host) {
		return "", nil, fmt.Errorf("GitHub release redirect escaped expected host: %q", loc)
	}
	idx := strings.LastIndex(resolved.Path, "/tag/")
	if idx < 0 {
		return "", nil, fmt.Errorf("GitHub release redirect missing tag: %q", loc)
	}
	tag := strings.TrimSuffix(resolved.Path[idx+len("/tag/"):], "/")
	if unq, err := url.PathUnescape(tag); err == nil {
		tag = unq
	}
	if tag == "" {
		return "", nil, fmt.Errorf("GitHub release redirect missing tag: %q", loc)
	}
	releaseURL := resolved.String()
	return stripLeadingV(tag), &releaseURL, nil
}

// fetchLatestRelease mirrors update_check.fetch_latest_release.
func (s *Server) fetchLatestRelease(ctx context.Context) (string, *string, error) {
	slug := updateRepoSlug()
	if latest, releaseURL, err := fetchLatestViaRedirect(ctx, slug, s.deps.AppVersion); err == nil {
		return latest, releaseURL, nil
	} else {
		s.deps.Logger.Debug("release redirect probe failed; falling back to API", "error", err)
	}
	reqCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, githubAPIBase+"/repos/"+slug+"/releases/latest", nil)
	if err != nil {
		return "", nil, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "CircleFlix/"+s.deps.AppVersion)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return "", nil, fmt.Errorf("GitHub release fetch failed with HTTP %d", resp.StatusCode)
	}
	var payload struct {
		TagName string `json:"tag_name"`
		HTMLURL string `json:"html_url"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		return "", nil, err
	}
	if payload.TagName == "" {
		return "", nil, fmt.Errorf("GitHub release payload missing tag_name")
	}
	latest := stripLeadingV(payload.TagName)
	var releaseURL *string
	if payload.HTMLURL != "" {
		u := payload.HTMLURL
		releaseURL = &u
	}
	return latest, releaseURL, nil
}
