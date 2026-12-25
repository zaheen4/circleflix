package api

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"

	"github.com/danielgtaylor/huma/v2"
)

// ToolStatusOut is one read-only tool probe row for the wizard and
// doctor surfaces: where the tool was found, or why it is missing.
type ToolStatusOut struct {
	Found  bool    `json:"found"`
	Path   *string `json:"path" nullable:"true"`
	Source string  `json:"source"`
	Hint   string  `json:"hint,omitempty"`
}

// ToolsOut mirrors GET /api/settings/tools.
type ToolsOut struct {
	Aria2   ToolStatusOut `json:"aria2"`
	FFmpeg  ToolStatusOut `json:"ffmpeg"`
	FFprobe ToolStatusOut `json:"ffprobe"`
	Player  DetectedOut   `json:"player"`
}

type toolsOutput struct{ Body ToolsOut }

type onboardingPatchInput struct {
	Body struct {
		Onboarded bool `json:"onboarded" doc:"Mark first-run setup complete (true) or rerun it (false)"`
	}
}

type onboardingPatchOutput struct{ Body OnboardingPatchOut }

// OnboardingPatchOut mirrors PATCH /api/settings/onboarding.
type OnboardingPatchOut struct {
	OK        bool `json:"ok"`
	Onboarded bool `json:"onboarded"`
}

func toolExeDir() string {
	exe, err := os.Executable()
	if err != nil {
		return ""
	}
	return filepath.Dir(exe)
}

func exeName(name string) string {
	if runtime.GOOS == "windows" {
		return name + ".exe"
	}
	return name
}

// probeTool reports a configured path first, then a binary bundled
// beside the executable, then PATH. Read-only: nothing is installed.
func probeTool(name, configured, hint string) ToolStatusOut {
	if configured != "" {
		if st, err := os.Stat(configured); err == nil && !st.IsDir() {
			p := configured
			return ToolStatusOut{Found: true, Path: &p, Source: "configured"}
		}
		return ToolStatusOut{Found: false, Source: "configured", Hint: fmt.Sprintf("%s is configured at %s but that file was not found. %s", name, configured, hint)}
	}
	if dir := toolExeDir(); dir != "" {
		candidate := filepath.Join(dir, exeName(name))
		if runtime.GOOS == "windows" {
			// ffmpeg bundles may live in an ffmpeg\ subfolder.
			alt := filepath.Join(dir, "ffmpeg", exeName(name))
			if st, err := os.Stat(alt); err == nil && !st.IsDir() {
				return ToolStatusOut{Found: true, Path: &alt, Source: "bundled"}
			}
		}
		if st, err := os.Stat(candidate); err == nil && !st.IsDir() {
			return ToolStatusOut{Found: true, Path: &candidate, Source: "bundled"}
		}
	}
	if hit, err := exec.LookPath(name); err == nil {
		return ToolStatusOut{Found: true, Path: &hit, Source: "path"}
	}
	return ToolStatusOut{Found: false, Source: "missing", Hint: hint}
}

func distroHint(pkg string) string {
	if runtime.GOOS != "linux" {
		return "Install " + pkg + " or set its path in config.json."
	}
	return "Install it with your distribution's package manager (for example: sudo apt install " + pkg + ", sudo pacman -S " + pkg + ", or sudo dnf install " + pkg + ")."
}

func (s *Server) toolsSnapshot() ToolsOut {
	cfg := s.deps.Config
	detected := s.detectPlayerCached(cfg.PlayerMode, cfg.PlayerPath)
	return ToolsOut{
		Aria2:   probeTool("aria2c", cfg.Aria2cPath, distroHint("aria2")+" Downloads stay unavailable until aria2c is present."),
		FFmpeg:  probeTool("ffmpeg", cfg.FFmpegPath, distroHint("ffmpeg")+" The built-in browser player needs it; external players do not."),
		FFprobe: probeTool("ffprobe", cfg.FFprobePath, distroHint("ffmpeg")+" The built-in browser player needs it; external players do not."),
		Player:  DetectedOut{DefaultPlayer: detected.DefaultPlayer, Tracked: detected.Tracked, Binary: detected.Binary, Source: detected.Source},
	}
}

func registerOnboarding(api huma.API, s *Server) {
	huma.Register(api, huma.Operation{
		OperationID: "get_tools_api_settings_tools_get",
		Method:      http.MethodGet,
		Path:        "/api/settings/tools",
		Summary:     "Get Tool Status",
		Tags:        []string{"settings"},
	}, func(ctx context.Context, _ *struct{}) (*toolsOutput, error) {
		return &toolsOutput{Body: s.toolsSnapshot()}, nil
	})

	huma.Register(api, huma.Operation{
		OperationID: "patch_onboarding_api_settings_onboarding_patch",
		Method:      http.MethodPatch,
		Path:        "/api/settings/onboarding",
		Summary:     "Patch Onboarding",
		Tags:        []string{"settings"},
	}, func(ctx context.Context, in *onboardingPatchInput) (*onboardingPatchOutput, error) {
		s.settingsMu.Lock()
		defer s.settingsMu.Unlock()
		clone := s.configForSave()
		clone.Onboarded = in.Body.Onboarded
		if err := clone.Save(); err != nil {
			s.deps.Logger.Error("save onboarding setting failed", "error", err)
			return nil, httpErr(http.StatusInternalServerError, "Internal Server Error")
		}
		// Applies live (the guard reads the snapshot), like the
		// update-check toggle.
		s.deps.Config.Onboarded = in.Body.Onboarded
		return &onboardingPatchOutput{Body: OnboardingPatchOut{OK: true, Onboarded: in.Body.Onboarded}}, nil
	})
}
