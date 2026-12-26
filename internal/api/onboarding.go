package api

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/danielgtaylor/huma/v2"
)

// ToolStatusOut is one read-only tool probe row for the wizard and
// doctor surfaces: where the tool was found, or why it is missing.
type ToolStatusOut struct {
	Found  bool    `json:"found"`
	Path   *string `json:"path" nullable:"true"`
	Source string  `json:"source"`
	Hint   string  `json:"hint,omitempty"`
	// Command is the exact install command for this machine's
	// distribution when one can be determined; empty when the fix
	// is not a shell command (broken configured path, Windows
	// Setup component, declarative systems).
	Command string `json:"command,omitempty"`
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
// command is the distro install command for the not-found case; a
// broken configured path gets fix-the-path guidance instead.
func probeTool(name, configured, hint, command string) ToolStatusOut {
	if configured != "" {
		if st, err := os.Stat(configured); err == nil && !st.IsDir() {
			p := configured
			return ToolStatusOut{Found: true, Path: &p, Source: "configured"}
		}
		return ToolStatusOut{Found: false, Source: "configured", Hint: fmt.Sprintf("%s is configured at %s but that file was not found. Fix or remove that path in config.json, then re-check.", name, configured)}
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
	return ToolStatusOut{Found: false, Source: "missing", Hint: hint, Command: command}
}

// distroCommand returns the exact install command for pkg on the
// distribution described by os-release content, or "" when the
// distro is unknown or installs declaratively (NixOS). ID_LIKE
// chains are honored: a derivative inherits its parent's manager.
func distroCommand(pkg, osRelease string) string {
	fields := map[string]string{}
	for _, line := range strings.Split(osRelease, "\n") {
		key, value, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		fields[strings.TrimSpace(key)] = strings.Trim(strings.TrimSpace(value), "\"'")
	}
	candidates := []string{fields["ID"]}
	candidates = append(candidates, strings.Fields(fields["ID_LIKE"])...)
	for _, id := range candidates {
		switch id {
		case "debian", "ubuntu", "linuxmint", "pop", "elementary", "zorin", "kali":
			return "sudo apt install " + pkg
		case "arch", "archlinux", "endeavouros", "manjaro", "cachyos", "artix", "garuda":
			return "sudo pacman -S " + pkg
		case "fedora", "rhel", "centos", "rocky", "almalinux", "oracle":
			return "sudo dnf install " + pkg
		case "opensuse", "opensuse-leap", "opensuse-tumbleweed", "sles":
			return "sudo zypper install " + pkg
		case "alpine":
			return "sudo apk add " + pkg
		case "void":
			return "sudo xbps-install " + pkg
		}
	}
	return ""
}

func isNixOS(osRelease string) bool {
	for _, line := range strings.Split(osRelease, "\n") {
		if strings.TrimSpace(line) == "ID=nixos" {
			return true
		}
	}
	return false
}

// toolGuidance returns the missing-tool hint and install command
// for one tool on this platform.
func toolGuidance(name, pkg string) (string, string) {
	if runtime.GOOS == "windows" {
		if name == "aria2c" {
			return "Reinstall CircleFlix including the bundled download engine, or set aria2c_path in config.json to an aria2c.exe.", ""
		}
		return "Re-run Setup and enable the bundled FFmpeg component, or install FFmpeg and restart CircleFlix.", ""
	}
	if runtime.GOOS != "linux" {
		return "Install " + pkg + " or set its path in config.json.", ""
	}
	data, _ := os.ReadFile("/etc/os-release")
	release := string(data)
	if cmd := distroCommand(pkg, release); cmd != "" {
		return "Install it with your distribution's package manager:", cmd
	}
	if isNixOS(release) {
		return "Add " + pkg + " to environment.systemPackages in your NixOS configuration and rebuild.", ""
	}
	return "Install it with your distribution's package manager (for example: sudo apt install " + pkg + ", sudo pacman -S " + pkg + ", or sudo dnf install " + pkg + ").", ""
}

func (s *Server) toolsSnapshot() ToolsOut {
	cfg := s.deps.Config
	detected := s.detectPlayerCached(cfg.PlayerMode, cfg.PlayerPath)
	ariaHint, ariaCmd := toolGuidance("aria2c", "aria2")
	ffmpegHint, ffmpegCmd := toolGuidance("ffmpeg", "ffmpeg")
	return ToolsOut{
		Aria2:   probeTool("aria2c", cfg.Aria2cPath, ariaHint, ariaCmd),
		FFmpeg:  probeTool("ffmpeg", cfg.FFmpegPath, ffmpegHint, ffmpegCmd),
		FFprobe: probeTool("ffprobe", cfg.FFprobePath, ffmpegHint, ffmpegCmd),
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
