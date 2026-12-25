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
