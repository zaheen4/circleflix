package api

import (
	"context"
	"net/http"
	"os"

	"github.com/danielgtaylor/huma/v2"

	"github.com/zaheen4/circleflix/internal/updateinstall"
)

// updateInstallOut mirrors POST /api/settings/update-install: the
// prompt-to-install Linux path (verify, backup, swap, restart).
type updateInstallOut struct {
	State      string `json:"state"`
	From       string `json:"from"`
	To         string `json:"to"`
	BackupPath string `json:"backup_path"`
}

type updateInstallOutput struct{ Body updateInstallOut }

func registerUpdateInstall(api huma.API, s *Server) {
	huma.Register(api, huma.Operation{
		OperationID: "install_update_api_settings_update_install_post",
		Method:      http.MethodPost,
		Path:        "/api/settings/update-install",
		Summary:     "Install Available Update (Linux script installs)",
		Tags:        []string{"settings"},
	}, func(ctx context.Context, _ *struct{}) (*updateInstallOutput, error) {
		if s.deps.Platform != "linux" {
			return nil, errUnprocessable("In-app updates are available for Linux script installs only; use the installer for this platform.")
		}
		exe, err := os.Executable()
		if err != nil {
			return nil, internalErr(s, "locate executable for update", err)
		}
		opts := updateinstall.Options{
			RepoSlug:       updateRepoSlug(),
			CurrentVersion: s.deps.AppVersion,
			ExePath:        exe,
			GOOS:           "linux",
		}
		if err := updateinstall.Supported(opts); err != nil {
			return nil, errUnprocessable(err.Error())
		}
		latest, _, err := s.fetchLatestRelease(ctx)
		if err != nil {
			return nil, httpErr(http.StatusBadGateway, "Could not check for updates: "+err.Error())
		}
		hadConfig := false
		if s.deps.Config != nil {
			_, statErr := os.Stat(s.deps.Config.ConfigDir + "/config.json")
			hadConfig = statErr == nil
		}
		res, err := updateinstall.Install(ctx, opts, latest)
		if err != nil {
			return nil, httpErr(http.StatusBadGateway, err.Error())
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
		return &updateInstallOutput{Body: updateInstallOut{
			State: "updating", From: res.From, To: res.To, BackupPath: res.BackupPath,
		}}, nil
	})
}
