package api

import (
	"encoding/json"
	"net/http"
	"testing"
)

func TestOnboardingPatchRoundTrip(t *testing.T) {
	t.Parallel()
	_, handler, cfg, _ := settingsTestServer(t)

	cases := []struct {
		name string
		body string
		want bool
	}{
		{name: "finish", body: `{"onboarded":true}`, want: true},
		{name: "rerun", body: `{"onboarded":false}`, want: false},
		{name: "finish again", body: `{"onboarded":true}`, want: true},
	}
	for _, tc := range cases {
		rec := doJSON(handler, http.MethodPatch, "/api/settings/onboarding", tc.body)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: PATCH onboarding = %d (%s)", tc.name, rec.Code, rec.Body.String())
		}
		var out OnboardingPatchOut
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("%s: decode: %v", tc.name, err)
		}
		if !out.OK || out.Onboarded != tc.want {
			t.Errorf("%s: out = %+v, want onboarded=%v", tc.name, out, tc.want)
		}
		if cfg.Onboarded != tc.want {
			t.Errorf("%s: live config onboarded = %v, want %v", tc.name, cfg.Onboarded, tc.want)
		}
		rec = doJSON(handler, http.MethodGet, "/api/settings", "")
		var settings SettingsOut
		if err := json.Unmarshal(rec.Body.Bytes(), &settings); err != nil {
			t.Fatalf("%s: decode settings: %v", tc.name, err)
		}
		if settings.Onboarded != tc.want {
			t.Errorf("%s: GET settings onboarded = %v, want %v", tc.name, settings.Onboarded, tc.want)
		}
	}
}

func TestDistroCommand(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name      string
		osRelease string
		pkg       string
		want      string
	}{
		{name: "debian", osRelease: "ID=debian\nID_LIKE=posix\n", pkg: "aria2", want: "sudo apt install aria2"},
		{name: "ubuntu derivative via ID", osRelease: "ID=ubuntu\nID_LIKE=debian\n", pkg: "ffmpeg", want: "sudo apt install ffmpeg"},
		{name: "derivative via ID_LIKE", osRelease: "ID=endeavouros\nID_LIKE=arch\n", pkg: "aria2", want: "sudo pacman -S aria2"},
		{name: "fedora", osRelease: "ID=fedora\n", pkg: "ffmpeg", want: "sudo dnf install ffmpeg"},
		{name: "rhel derivative", osRelease: "ID=rocky\nID_LIKE=\"rhel centos fedora\"\n", pkg: "aria2", want: "sudo dnf install aria2"},
		{name: "opensuse", osRelease: "ID=opensuse-tumbleweed\n", pkg: "ffmpeg", want: "sudo zypper install ffmpeg"},
		{name: "alpine", osRelease: "ID=alpine\n", pkg: "aria2", want: "sudo apk add aria2"},
		{name: "void", osRelease: "ID=void\n", pkg: "ffmpeg", want: "sudo xbps-install ffmpeg"},
		{name: "nixos declarative", osRelease: "ID=nixos\n", pkg: "aria2", want: ""},
		{name: "unknown", osRelease: "ID=someos\n", pkg: "aria2", want: ""},
		{name: "empty", osRelease: "", pkg: "ffmpeg", want: ""},
	}
	for _, tc := range cases {
		if got := distroCommand(tc.pkg, tc.osRelease); got != tc.want {
			t.Errorf("%s: distroCommand(%q) = %q, want %q", tc.name, tc.pkg, got, tc.want)
		}
	}
	if !isNixOS("ID=nixos\n") || isNixOS("ID=debian\n") {
		t.Error("isNixOS detection wrong")
	}
}

func TestToolsStatusShape(t *testing.T) {
	t.Parallel()
	_, handler, _, _ := settingsTestServer(t)
	rec := doJSON(handler, http.MethodGet, "/api/settings/tools", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET tools = %d (%s)", rec.Code, rec.Body.String())
	}
	var out ToolsOut
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	// Every row must say where it looked, found or not.
	for name, tool := range map[string]ToolStatusOut{"aria2": out.Aria2, "ffmpeg": out.FFmpeg, "ffprobe": out.FFprobe} {
		if tool.Source == "" {
			t.Errorf("%s: empty source", name)
		}
		if tool.Found && tool.Path == nil {
			t.Errorf("%s: found without path", name)
		}
		if !tool.Found && tool.Hint == "" {
			t.Errorf("%s: missing without hint", name)
		}
	}
}
