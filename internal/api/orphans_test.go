package api

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zaheen4/circleflix/internal/playback"
	"github.com/zaheen4/circleflix/internal/streaming"
)

func TestLibraryOrphansScanAndDelete(t *testing.T) {
	t.Parallel()
	env := newPlaybackEnv(t, playback.Options{}, streaming.Options{MaxBytes: 1 << 30})
	_, _, mediaPath := env.seedEpisodeFile(t, "downloaded")

	orphanDir := filepath.Join(env.cfg.LibraryPath, "Movies", "Old Film (1999)")
	if err := os.MkdirAll(orphanDir, 0o755); err != nil {
		t.Fatal(err)
	}
	orphan := filepath.Join(orphanDir, "old.film.mkv")
	if err := os.WriteFile(orphan, make([]byte, 1234), 0o644); err != nil {
		t.Fatal(err)
	}
	// Tracked dest's aria2 control file is excluded; a stray control
	// file with no tracked dest is orphan junk and is listed.
	if err := os.WriteFile(mediaPath+".aria2", []byte("ctl"), 0o644); err != nil {
		t.Fatal(err)
	}
	strayCtl := filepath.Join(orphanDir, "gone.mkv.aria2")
	if err := os.WriteFile(strayCtl, []byte("ctl"), 0o644); err != nil {
		t.Fatal(err)
	}

	rec := doPlayback(env.handler, http.MethodGet, "/api/library/orphans", "", loopbackAddr)
	if rec.Code != http.StatusOK {
		t.Fatalf("orphans = %d (%s), want 200", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if !strings.Contains(body, "Movies/Old Film (1999)/old.film.mkv") {
		t.Errorf("orphan file missing from scan: %s", body)
	}
	if !strings.Contains(body, "gone.mkv.aria2") {
		t.Errorf("stray control file missing from scan: %s", body)
	}
	if strings.Contains(body, "ep1.mkv") {
		t.Errorf("tracked file leaked into orphans: %s", body)
	}
	if !strings.Contains(body, `"total_bytes":1237`) {
		t.Errorf("total_bytes = want 1237 (1234+3): %s", body)
	}

	// Delete: only the named in-root file goes; traversal and
	// absolute paths are refused; emptied dirs prune to the root.
	rec = doPlayback(env.handler, http.MethodPost, "/api/library/orphans/delete",
		`{"paths":["Movies/Old Film (1999)/old.film.mkv","../escape.mkv","/etc/passwd","Movies/Old Film (1999)"]}`, loopbackAddr)
	if rec.Code != http.StatusOK {
		t.Fatalf("orphans delete = %d (%s), want 200", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"deleted_files":1`) ||
		!strings.Contains(rec.Body.String(), `"deleted_bytes":1234`) {
		t.Errorf("delete result = %s, want 1 file / 1234 bytes", rec.Body.String())
	}
	if _, err := os.Stat(orphan); !os.IsNotExist(err) {
		t.Errorf("orphan file still present after delete")
	}
	rec = doPlayback(env.handler, http.MethodGet, "/api/library/orphans", "", loopbackAddr)
	if strings.Contains(rec.Body.String(), "old.film.mkv") {
		t.Errorf("deleted orphan still listed: %s", rec.Body.String())
	}
}
