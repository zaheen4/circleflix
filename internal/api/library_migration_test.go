package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zaheen4/circleflix/internal/downloads"
)

func TestLibraryMigrationEndpoints(t *testing.T) {
	t.Parallel()
	env := newDownloadsEnv(t, downloads.Options{})

	// Idle before any plan.
	rec := doJSON(env.handler, http.MethodGet, "/api/library/migration", "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"state":"idle"`) {
		t.Fatalf("GET idle = %d %s", rec.Code, rec.Body.String())
	}

	// Same from/to is rejected.
	rec = doJSON(env.handler, http.MethodPost, "/api/library/migration",
		`{"from_path":"/same","to_path":"/same"}`)
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("same paths = %d (%s), want 422", rec.Code, rec.Body.String())
	}

	// Plan persists and reports pending. from_path must be an
	// existing directory; to_path may not exist yet.
	fromDir := filepath.Join(env.root, "old-lib")
	if err := os.MkdirAll(fromDir, 0o755); err != nil {
		t.Fatal(err)
	}
	toDir := filepath.Join(env.root, "new-lib")
	rec = doJSON(env.handler, http.MethodPost, "/api/library/migration",
		fmt.Sprintf(`{"from_path":%q,"to_path":%q}`, fromDir, toDir))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"state":"pending"`) {
		t.Fatalf("plan = %d (%s)", rec.Code, rec.Body.String())
	}
	if _, err := os.Stat(env.cfg.LibraryMigrationPath()); err != nil {
		t.Fatalf("pending plan file missing: %v", err)
	}
	rec = doJSON(env.handler, http.MethodGet, "/api/library/migration", "")
	// The handler stores EvalSymlinks-resolved paths, which differ
	// textually from the raw temp paths (e.g. Windows short-name
	// expansion), so compare decoded fields against resolvePath.
	var pending struct {
		State    string `json:"state"`
		FromPath string `json:"from_path"`
		ToPath   string `json:"to_path"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &pending); err != nil {
		t.Fatalf("GET pending decode = %v (%s)", err, rec.Body.String())
	}
	if pending.State != "pending" || pending.FromPath != resolvePath(fromDir) || pending.ToPath != resolvePath(toDir) {
		t.Fatalf("GET pending = %+v, want from=%q to=%q", pending, resolvePath(fromDir), resolvePath(toDir))
	}

	// Cancel drops the plan.
	rec = doJSON(env.handler, http.MethodPost, "/api/library/migration/cancel", `{}`)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"state":"idle"`) {
		t.Fatalf("cancel = %d (%s)", rec.Code, rec.Body.String())
	}
	if _, err := os.Stat(env.cfg.LibraryMigrationPath()); !os.IsNotExist(err) {
		t.Fatalf("plan file still exists after cancel: %v", err)
	}
}
