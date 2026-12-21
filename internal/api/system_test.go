package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zaheen4/circleflix/internal/config"
)

func TestSystemStatusAndRestart(t *testing.T) {
	t.Parallel()
	var restarts atomic.Int32
	s := &Server{deps: Deps{
		Config:  &config.Config{StateDir: t.TempDir()},
		Restart: func() { restarts.Add(1) },
	}}

	rec := httptest.NewRecorder()
	s.systemStatusHandler(rec, httptest.NewRequest(http.MethodGet, "/api/system/status", nil))
	if rec.Code != http.StatusOK ||
		!strings.Contains(rec.Body.String(), `"restart_required":false`) ||
		!strings.Contains(rec.Body.String(), `"restart_available":true`) {
		t.Fatalf("status = %d %s", rec.Code, rec.Body.String())
	}

	s.markRestartRequired()
	rec = httptest.NewRecorder()
	s.systemStatusHandler(rec, httptest.NewRequest(http.MethodGet, "/api/system/status", nil))
	if !strings.Contains(rec.Body.String(), `"restart_required":true`) {
		t.Fatalf("status after save = %s, want restart_required true", rec.Body.String())
	}

	rec = httptest.NewRecorder()
	s.systemRestartHandler(rec, httptest.NewRequest(http.MethodPost, "/api/system/restart", nil))
	if rec.Code != http.StatusAccepted {
		t.Fatalf("restart = %d (%s), want 202", rec.Code, rec.Body.String())
	}
	deadline := time.Now().Add(2 * time.Second)
	for restarts.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if restarts.Load() != 1 {
		t.Fatalf("restart func calls = %d, want 1", restarts.Load())
	}

	// Wrong methods.
	rec = httptest.NewRecorder()
	s.systemStatusHandler(rec, httptest.NewRequest(http.MethodPost, "/api/system/status", nil))
	if rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("POST status = %d, want 405", rec.Code)
	}
}

func TestSystemRestartUnavailable(t *testing.T) {
	t.Parallel()
	s := &Server{deps: Deps{Config: &config.Config{StateDir: t.TempDir()}}}
	rec := httptest.NewRecorder()
	s.systemRestartHandler(rec, httptest.NewRequest(http.MethodPost, "/api/system/restart", nil))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("restart without wiring = %d (%s), want 503", rec.Code, rec.Body.String())
	}
}
