package api

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"sync"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/zaheen4/circleflix/internal/updateinstall"
)

// updateInstallOut mirrors POST /api/settings/update-install: the
// prompt-to-install path (verify, then swap+restart on Linux or
// launch the Setup installer on Windows). The install itself runs
// in the background; this response only accepts it.
type updateInstallOut struct {
	State      string `json:"state"`
	From       string `json:"from"`
	To         string `json:"to"`
	BackupPath string `json:"backup_path"`
}

type updateInstallOutput struct{ Body updateInstallOut }

// UpdateInstallStatusOut mirrors GET
// /api/settings/update-install/status: the tracked progress of the
// single in-flight install. State is one of idle, downloading,
// installing, restarting (Linux swap done, service restarting),
// launched (Windows installer started), or failed.
type UpdateInstallStatusOut struct {
	State           string `json:"state"`
	Percent         int64  `json:"percent"` // -1 when the total size is unknown
	DownloadedBytes int64  `json:"downloaded_bytes"`
	TotalBytes      int64  `json:"total_bytes"` // 0 when unknown
	FromVersion     string `json:"from_version"`
	ToVersion       string `json:"to_version"`
	Error           string `json:"error,omitempty"`
}

type updateInstallStatusOutput struct{ Body UpdateInstallStatusOut }

// updateInstallTracker holds the one in-flight install's progress.
// The download is long-running, so it cannot ride the POST request:
// the handler accepts, a goroutine installs, and the frontend polls
// this state only while an install is active.
type updateInstallTracker struct {
	mu      sync.Mutex
	running bool
	status  UpdateInstallStatusOut
}

func (t *updateInstallTracker) begin(from, to string) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.running {
		return false
	}
	t.running = true
	t.status = UpdateInstallStatusOut{
		State: "downloading", Percent: 0, FromVersion: from, ToVersion: to,
	}
	return true
}

func (t *updateInstallTracker) progress(downloaded, total int64) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if !t.running {
		return
	}
	t.status.State = "downloading"
	t.status.DownloadedBytes = downloaded
	t.status.TotalBytes = total
	if total > 0 {
		pct := downloaded * 100 / total
		if pct > 100 {
			pct = 100
		}
		t.status.Percent = pct
		if downloaded >= total {
			// Download complete; verification/swap/launch follows.
			t.status.State = "installing"
		}
	} else {
		t.status.Percent = -1
	}
}

func (t *updateInstallTracker) finish(state string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.running = false
	t.status.State = state
	t.status.Error = ""
	if t.status.Percent < 0 {
		t.status.Percent = 100
	}
}

func (t *updateInstallTracker) fail(err error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.running = false
	t.status.State = "failed"
	t.status.Error = err.Error()
}

func (t *updateInstallTracker) snapshot() UpdateInstallStatusOut {
	t.mu.Lock()
	defer t.mu.Unlock()
	st := t.status
	if st.State == "" {
		st.State = "idle"
		st.Percent = -1
	}
	return st
}

// updateInstallGOOS maps the settings platform name ("win32" on
// Windows) to the GOOS vocabulary updateinstall speaks.
func updateInstallGOOS(platform string) string {
	switch platform {
	case "win32":
		return "windows"
	default:
		return platform
	}
}

// canInstallUpdate reports whether this install kind can take the
// in-app install path (stamped version, Linux script install or
// Windows Setup install). The banner uses it to choose between the
// Download update button and the plain View release link.
func (s *Server) canInstallUpdate() bool {
	goos := updateInstallGOOS(s.deps.Platform)
	if goos != "linux" && goos != "windows" {
		return false
	}
	exe, _ := os.Executable()
	return updateinstall.Supported(updateinstall.Options{
		CurrentVersion: s.deps.AppVersion,
		ExePath:        exe,
		GOOS:           goos,
	}) == nil
}

func registerUpdateInstall(api huma.API, s *Server) {
	huma.Register(api, huma.Operation{
		OperationID: "install_update_api_settings_update_install_post",
		Method:      http.MethodPost,
		Path:        "/api/settings/update-install",
		Summary:     "Install Available Update (Linux script installs and Windows Setup installs)",
		Tags:        []string{"settings"},
	}, func(ctx context.Context, _ *struct{}) (*updateInstallOutput, error) {
		goos := updateInstallGOOS(s.deps.Platform)
		if goos != "linux" && goos != "windows" {
			return nil, errUnprocessable("In-app updates are available for Linux script installs and Windows Setup installs only; use the installer for this platform.")
		}
		exe, err := os.Executable()
		if err != nil {
			return nil, internalErr(s, "locate executable for update", err)
		}
		opts := updateinstall.Options{
			RepoSlug:       updateRepoSlug(),
			CurrentVersion: s.deps.AppVersion,
			ExePath:        exe,
			GOOS:           goos,
		}
		if err := updateinstall.Supported(opts); err != nil {
			return nil, errUnprocessable(err.Error())
		}
		latest, _, err := s.fetchLatestRelease(ctx)
		if err != nil {
			return nil, httpErr(http.StatusBadGateway, "Could not check for updates: "+err.Error())
		}
		if !s.installer.begin(s.deps.AppVersion, latest) {
			return nil, httpErr(http.StatusConflict, "An update installation is already in progress")
		}
		hadConfig := false
		if s.deps.Config != nil {
			_, statErr := os.Stat(s.deps.Config.ConfigDir + "/config.json")
			hadConfig = statErr == nil
		}
		go s.runUpdateInstall(opts, latest, hadConfig)
		return &updateInstallOutput{Body: updateInstallOut{
			State: "updating", From: s.deps.AppVersion, To: latest, BackupPath: "",
		}}, nil
	})

	huma.Register(api, huma.Operation{
		OperationID: "get_update_install_status_api_settings_update_install_status_get",
		Method:      http.MethodGet,
		Path:        "/api/settings/update-install/status",
		Summary:     "Get Update Install Status",
		Tags:        []string{"settings"},
	}, func(ctx context.Context, _ *struct{}) (*updateInstallStatusOutput, error) {
		return &updateInstallStatusOutput{Body: s.installer.snapshot()}, nil
	})
}

// runUpdateInstall executes one accepted install in the background
// and records its outcome on the tracker. It never rides the POST
// request context (the client may disconnect; the install must
// finish) and recovers panics into a failed state.
func (s *Server) runUpdateInstall(opts updateinstall.Options, latest string, hadConfig bool) {
	defer func() {
		if r := recover(); r != nil {
			s.deps.Logger.Error("update install panicked", "panic", r)
			s.installer.fail(fmt.Errorf("update installation failed unexpectedly"))
		}
	}()
	opts.OnProgress = s.installer.progress
	bgCtx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	defer cancel()
	res, err := updateinstall.Install(bgCtx, opts, latest)
	if err != nil {
		s.deps.Logger.Warn("update install failed", "error", err)
		s.installer.fail(err)
		return
	}
	if hadConfig && s.deps.Config != nil {
		// Existing installs never see the wizard after an
		// in-app upgrade.
		s.settingsMu.Lock()
		clone := s.configForSave()
		clone.Onboarded = true
		_ = clone.Save()
		s.deps.Config.Onboarded = true
		s.settingsMu.Unlock()
	}
	if opts.GOOS == "windows" {
		s.installer.finish("launched")
	} else {
		s.installer.finish("restarting")
	}
	_ = res
}
