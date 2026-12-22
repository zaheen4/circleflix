package api

import (
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func int64p(v int64) *int64 { return &v }

func TestDurationBonus(t *testing.T) {
	t.Parallel()
	ep := sql.NullInt64{Int64: 3600, Valid: true}
	tests := []struct {
		name string
		file *int64
		ep   sql.NullInt64
		want float64
	}{
		{"exact", int64p(3600), ep, 0.3},
		{"within 5pct", int64p(3700), ep, 0.3},
		{"within 15pct", int64p(4050), ep, 0.15},
		{"within 30pct", int64p(4500), ep, 0.05},
		{"far off", int64p(7200), ep, 0},
		{"no probe", nil, ep, 0},
		{"no episode runtime", int64p(3600), sql.NullInt64{}, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := durationBonus(tt.file, tt.ep); got != tt.want {
				t.Errorf("durationBonus(%v, %v) = %v, want %v", tt.file, tt.ep, got, tt.want)
			}
		})
	}
}

func TestTrailingEpisodeNumber(t *testing.T) {
	t.Parallel()
	tests := []struct {
		path string
		want int
	}{
		{"/x/Show - 12.mkv", 12},
		{"/x/Show.E07.720p.mkv", 7},
		{"/x/Movie.2024.1080p.mkv", 0},
		{"/x/VID_20240301_120000.mp4", 0},
		{"/x/Show.S01E02.mkv", 2},
	}
	for _, tt := range tests {
		if got := trailingEpisodeNumber(tt.path); got != tt.want {
			t.Errorf("trailingEpisodeNumber(%q) = %d, want %d", tt.path, got, tt.want)
		}
	}
}

// TestImportDryRunAndRenamedTVSuggestion covers the messy-folder flow:
// a renamed episode file inside a series folder gets a TV suggestion
// by folder tokens, and dry-run reports the destination without
// moving anything.
func TestImportDryRunAndRenamedTVSuggestion(t *testing.T) {
	// Not parallel: overrides the package-level importsHome.
	origHome := importsHome
	home := t.TempDir()
	importsHome = func() string { return home }
	defer func() { importsHome = origHome }()

	env := newParityEnv(t)
	_, ep := env.seedTV(t, "Harbor Lights")

	scanDir := filepath.Join(home, "Downloads", "Videos", "Harbor Lights", "Season 1")
	if err := os.MkdirAll(scanDir, 0o755); err != nil {
		t.Fatal(err)
	}
	// Renamed camera-style file, no episode tag anywhere.
	video := filepath.Join(scanDir, "IMG_0042.mp4")
	if err := os.WriteFile(video, []byte("video-bytes"), 0o644); err != nil {
		t.Fatal(err)
	}

	rec := requestJSON(env.handler, "POST", "/api/import/scan", `{}`)
	if rec.Code != 200 {
		t.Fatalf("scan = %d (%s)", rec.Code, rec.Body.String())
	}
	scan := decodeBody[ImportScanOut](t, rec)
	if len(scan.Items) != 1 {
		t.Fatalf("items = %d, want 1: %s", len(scan.Items), rec.Body.String())
	}
	item := scan.Items[0]
	if len(item.Suggestions) == 0 {
		t.Fatalf("renamed file got no suggestions: %+v", item)
	}
	top := item.Suggestions[0]
	if top.TitleName != "Harbor Lights" {
		t.Errorf("top suggestion = %+v, want Harbor Lights TV match", top)
	}

	// Dry run: destination reported, file and DB untouched.
	body := fmt.Sprintf(`{"dry_run":true,"items":[{"src_path":%q,"episode_id":%d}]}`, video, ep.ID)
	rec = requestJSON(env.handler, "POST", "/api/import/commit", body)
	if rec.Code != 200 {
		t.Fatalf("dry-run = %d (%s)", rec.Code, rec.Body.String())
	}
	out := decodeBody[ImportCommitOut](t, rec)
	if len(out.Results) != 1 || !out.Results[0].OK || out.Results[0].DestPath == nil {
		t.Fatalf("dry-run results = %+v", out.Results)
	}
	if _, err := os.Stat(video); err != nil {
		t.Errorf("dry-run moved the source file: %v", err)
	}
	if _, err := os.Stat(*out.Results[0].DestPath); !os.IsNotExist(err) {
		t.Errorf("dry-run created destination (stat err = %v)", err)
	}
}
