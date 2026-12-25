package api

import (
	"net/http"
	"strings"
	"testing"
)

func TestUpdateInstallRefusedOffLinux(t *testing.T) {
	t.Parallel()
	srv, handler, _, _ := settingsTestServer(t)
	srv.deps.Platform = "win32"
	rec := doJSON(handler, http.MethodPost, "/api/settings/update-install", "")
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("POST update-install on win32 = %d (%s), want 422", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "Linux script installs only") {
		t.Errorf("body = %s, want Linux-only explanation", rec.Body.String())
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
