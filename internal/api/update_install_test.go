package api

import (
	"net/http"
	"strings"
	"testing"
)

func TestUpdateInstallRefusedOffLinuxAndWindows(t *testing.T) {
	t.Parallel()
	srv, handler, _, _ := settingsTestServer(t)
	srv.deps.Platform = "darwin"
	rec := doJSON(handler, http.MethodPost, "/api/settings/update-install", "")
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("POST update-install on darwin = %d (%s), want 422", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "Linux script installs and Windows Setup installs only") {
		t.Errorf("body = %s, want platform explanation", rec.Body.String())
	}
}

func TestUpdateInstallRefusedForNonSetupWindows(t *testing.T) {
	t.Parallel()
	srv, handler, _, _ := settingsTestServer(t)
	srv.deps.Platform = "win32"
	srv.deps.AppVersion = "0.6.1"
	if srv.canInstallUpdate() {
		t.Skip("test host has a registered Setup install; nothing to refuse")
	}
	rec := doJSON(handler, http.MethodPost, "/api/settings/update-install", "")
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("POST update-install on non-Setup win32 = %d (%s), want 422", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "Setup install") {
		t.Errorf("body = %s, want Setup-install explanation", rec.Body.String())
	}
}

func TestUpdateInstallRefusedForDevBuilds(t *testing.T) {
	t.Parallel()
	srv, handler, _, _ := settingsTestServer(t)
	srv.deps.Platform = "linux"
	srv.deps.AppVersion = "dev"
	rec := doJSON(handler, http.MethodPost, "/api/settings/update-install", "")
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("POST update-install on dev build = %d (%s), want 422", rec.Code, rec.Body.String())
	}
}

func TestUpdateInstallStatusIdle(t *testing.T) {
	t.Parallel()
	_, handler, _, _ := settingsTestServer(t)
	rec := doJSON(handler, http.MethodGet, "/api/settings/update-install/status", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET update-install status = %d (%s), want 200", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"state":"idle"`) {
		t.Errorf("body = %s, want idle state", rec.Body.String())
	}
}
