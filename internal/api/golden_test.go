package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/zaheen4/circleflix/internal/config"
	"github.com/zaheen4/circleflix/internal/db"
	"github.com/zaheen4/circleflix/internal/db/sqlc"
)

// seedFromFixture inserts testdata/parity/seed-rows.json rows via raw SQL
// (all five tables, fixture column set), replacing <MEDIA_FILE> with a
// hermetic absolute path.
func seedFromFixture(t *testing.T, sqldb *sql.DB, mediaPath string) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "testdata", "parity", "seed-rows.json"))
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Tables map[string][]map[string]any `json:"tables"`
	}
	if err := json.Unmarshal(data, &fixture); err != nil {
		t.Fatal(err)
	}
	// Deterministic table order (FK-safe: titles before dependents).
	tables := []string{"titles", "seasons", "episodes", "sources", "download_jobs"}
	ctx := context.Background()
	for _, table := range tables {
		rows := fixture.Tables[table]
		if len(rows) == 0 {
			t.Fatalf("seed fixture has no rows for %s", table)
		}
		cols := sortedKeys(rows[0])
		placeholders := make([]string, len(cols))
		for i := range placeholders {
			placeholders[i] = "?"
		}
		stmt := fmt.Sprintf("INSERT INTO %s (%s) VALUES (%s)", table, strings.Join(cols, ","), strings.Join(placeholders, ","))
		for _, row := range rows {
			args := make([]any, len(cols))
			for i, c := range cols {
				v := row[c]
				if s, ok := v.(string); ok && s == "<MEDIA_FILE>" {
					v = mediaPath
				}
				args[i] = v
			}
			if _, err := sqldb.ExecContext(ctx, stmt, args...); err != nil {
				t.Fatalf("seed %s row %v: %v", table, row, err)
			}
		}
	}
}

func sortedKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// goldenServer builds a server over a migrated, seeded temp DB with the
// golden capture's settings (port 18765, player none, TMDB configured,
// stream-cache cap from env 3221225472).
func goldenServer(t *testing.T) (http.Handler, string, string, bool) {
	t.Helper()
	root := t.TempDir()
	dbPath := filepath.Join(root, "state", "circleflix.db")
	if err := os.MkdirAll(filepath.Dir(dbPath), 0o755); err != nil {
		t.Fatal(err)
	}
	sqldb, err := db.Open(context.Background(), dbPath)
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { _ = sqldb.Close() })

	mediaPath := filepath.Join(root, "library", "ParityTest.S01E01.mkv")
	seedFromFixture(t, sqldb, mediaPath)
	mediaOK := generateGoldenMedia(t, mediaPath)

	library := filepath.Join(root, "library")
	if err := os.MkdirAll(library, 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{
		ConfigDir:                filepath.Join(root, "config"),
		StateDir:                 filepath.Join(root, "state"),
		LibraryPath:              library,
		DBPath:                   dbPath,
		Port:                     18765,
		PlayerMode:               "none",
		TMDBAPIKey:               "golden-synthetic-key-not-a-real-secret",
		UpdateCheckEnabled:       true,
		StreamCacheMaxBytes:      3221225472,
		StreamCacheMaxAgeSeconds: 604800,
	}
	srv := NewServer(Deps{
		Port:       18765,
		Config:     cfg,
		Queries:    sqlc.New(sqldb),
		Logger:     slog.New(slog.NewTextHandler(io.Discard, nil)),
		AppVersion: "0.2.0",
		Platform:   "linux",
	})
	handler := srv.Handler(fstest.MapFS{"index.html": {Data: []byte("x")}})
	return handler, root, mediaPath, mediaOK
}

// generateGoldenMedia builds the h264+aac+subrip clip the Python capture
// probed (lavfi), so playback-tracks golden parity runs against real media.
func generateGoldenMedia(t *testing.T, out string) bool {
	t.Helper()
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		return false
	}
	if err := os.MkdirAll(filepath.Dir(out), 0o755); err != nil {
		return false
	}
	srtPath := filepath.Join(filepath.Dir(out), "golden.srt")
	if err := os.WriteFile(srtPath, []byte("1\n00:00:00,100 --> 00:00:00,900\nHello forced sub\n"), 0o644); err != nil {
		return false
	}
	cmd := exec.Command(ffmpeg, "-y",
		"-f", "lavfi", "-i", "testsrc=duration=1:size=128x96:rate=5",
		"-f", "lavfi", "-i", "sine=frequency=440:duration=1",
		"-f", "srt", "-i", srtPath,
		"-map", "0:v", "-map", "1:a", "-map", "2:s",
		"-c:v", "libx264", "-preset", "ultrafast", "-c:a", "aac", "-c:s", "srt",
		"-disposition:a:0", "none",
		"-disposition:s:0", "none",
		"-metadata:s:s:0", "language=eng",
		"-metadata:s:s:0", "title=English forced test",
		out)
	if combined, err := cmd.CombinedOutput(); err != nil {
		t.Logf("golden media generation failed: %v\n%s", err, combined)
		return false
	}
	return true
}

func normalizeGolden(v any, root, mediaPath string) any {
	switch t := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(t))
		_, isStats := t["library_bytes"]
		_, isLibraryInfo := t["is_dir"]
		for k, val := range t {
			switch {
			case (k == "library_bytes" || k == "watched_downloaded_bytes" || k == "unwatched_downloaded_bytes") && isStats:
				// The golden clip now lives inside the library (as
				// in real installs); the Python capture had it
				// outside, so subtract its size (and its .srt
				// sidecar for the on-disk total) for parity.
				if n, ok := val.(float64); ok {
					sub := float64(0)
					if info, err := os.Stat(mediaPath); err == nil {
						sub = float64(info.Size())
					}
					if k == "library_bytes" {
						if info, err := os.Stat(filepath.Join(filepath.Dir(mediaPath), "golden.srt")); err == nil {
							sub += float64(info.Size())
						}
					}
					adjusted := n - sub
					if adjusted < 0 {
						adjusted = 0
					}
					out[k] = adjusted
				} else {
					out[k] = val
				}
			case k == "free_bytes" && (isStats || isLibraryInfo):
				out[k] = "<VOLATILE_FREE_BYTES>"
			case k == "total_bytes" && isStats:
				out[k] = "<VOLATILE_TOTAL_BYTES>"
			case k == "app_version":
				out[k] = "<APP_VERSION>"
			case k == "arch":
				out[k] = "<ARCH>"
			default:
				out[k] = normalizeGolden(val, root, mediaPath)
			}
		}
		return out
	case []any:
		out := make([]any, len(t))
		for i, e := range t {
			out[i] = normalizeGolden(e, root, mediaPath)
		}
		return out
	case string:
		s := strings.ReplaceAll(t, mediaPath, "<MEDIA_FILE>")
		s = strings.ReplaceAll(s, root, "<TMP>")
		return strings.ReplaceAll(s, "\\", "/")
	default:
		return v
	}
}

// TestGoldenParity asserts implemented golden cases match
// testdata/parity/golden-endpoints.json field-for-field (after the
// fixture's documented volatile normalizations).
func TestGoldenParity(t *testing.T) {
	t.Parallel()
	handler, root, mediaPath, mediaOK := goldenServer(t)

	data, err := os.ReadFile(filepath.Join("..", "..", "testdata", "parity", "golden-endpoints.json"))
	if err != nil {
		t.Fatal(err)
	}
	var golden struct {
		Cases []struct {
			ID     string          `json:"id"`
			Method string          `json:"method"`
			Path   string          `json:"path"`
			Status int             `json:"status"`
			Body   json.RawMessage `json:"body"`
		} `json:"cases"`
	}
	if err := json.Unmarshal(data, &golden); err != nil {
		t.Fatal(err)
	}

	// Deferred to the streaming phase (ffprobe over a real media file);
	// listed here so the deferral is explicit, not silent.
	deferred := map[string]string{}
	if !mediaOK {
		deferred["playback-tracks"] = "ffmpeg unavailable to generate the golden media clip"
	}

	for _, c := range golden.Cases {
		t.Run(c.ID, func(t *testing.T) {
			t.Parallel()
			if reason, ok := deferred[c.ID]; ok {
				t.Skipf("deferred: %s", reason)
			}
			req := loopbackRequest(c.Method, c.Path, nil)
			req.RemoteAddr = "127.0.0.1:1234"
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			if rec.Code != c.Status {
				t.Fatalf("%s %s = status %d, want %d (body %s)", c.Method, c.Path, rec.Code, c.Status, rec.Body.String())
			}
			var want any
			if err := json.Unmarshal(c.Body, &want); err != nil {
				t.Fatal(err)
			}
			var got any
			if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
				t.Fatalf("decode actual body: %v (%s)", err, rec.Body.String())
			}
			got = normalizeGolden(got, root, mediaPath)
			if !reflect.DeepEqual(got, want) {
				gotJSON, _ := json.MarshalIndent(got, "", "  ")
				wantJSON, _ := json.MarshalIndent(want, "", "  ")
				t.Errorf("body mismatch\n--- got ---\n%s\n--- want ---\n%s", gotJSON, wantJSON)
			}
		})
	}
}
