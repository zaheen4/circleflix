package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/zaheen4/circleflix/internal/config"
)

func TestUserPrefsRoundTrip(t *testing.T) {
	t.Parallel()
	s := &Server{deps: Deps{Config: &config.Config{StateDir: t.TempDir()}}}

	// GET with no file yet -> empty prefs object.
	rec := httptest.NewRecorder()
	s.userPrefsHandler(rec, httptest.NewRequest(http.MethodGet, "/api/user-prefs", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"prefs":{}`) {
		t.Fatalf("GET empty = %d %s", rec.Code, rec.Body.String())
	}

	// PUT a blob, GET it back verbatim.
	rec = httptest.NewRecorder()
	s.userPrefsHandler(rec, httptest.NewRequest(http.MethodPut, "/api/user-prefs",
		strings.NewReader(`{"prefs":{"volume":0.7,"audioLangPrefs":["eng","auto"]}}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT = %d %s", rec.Code, rec.Body.String())
	}
	rec = httptest.NewRecorder()
	s.userPrefsHandler(rec, httptest.NewRequest(http.MethodGet, "/api/user-prefs", nil))
	body := rec.Body.String()
	if !strings.Contains(body, `"volume":0.7`) || !strings.Contains(body, `"audioLangPrefs":["eng","auto"]`) {
		t.Fatalf("GET after PUT = %s", body)
	}

	// Non-object prefs rejected; wrong method rejected.
	rec = httptest.NewRecorder()
	s.userPrefsHandler(rec, httptest.NewRequest(http.MethodPut, "/api/user-prefs",
		strings.NewReader(`{"prefs":[1,2]}`)))
	if rec.Code != http.StatusUnprocessableEntity {
		t.Errorf("PUT array prefs = %d, want 422", rec.Code)
	}
	rec = httptest.NewRecorder()
	s.userPrefsHandler(rec, httptest.NewRequest(http.MethodDelete, "/api/user-prefs", nil))
	if rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("DELETE = %d, want 405", rec.Code)
	}
}
