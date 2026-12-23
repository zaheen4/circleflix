package api

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func int64p(v int64) *int64 { return &v }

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
// a renamed episode file inside a series folder rolls up into one
// series group whose exact folder-name match preselects the title,
// and a title_id dry-run commit reports the destination without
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
	if len(scan.Groups) != 1 {
		t.Fatalf("groups = %d, want 1: %s", len(scan.Groups), rec.Body.String())
	}
	group := scan.Groups[0]
	if group.Kind != "series" || group.FolderName != "Harbor Lights" || len(group.Items) != 1 {
		t.Fatalf("group = %+v, want Harbor Lights series group with 1 item", group)
	}
	item := group.Items[0]
	if item.SeasonHint == nil || *item.SeasonHint != 1 {
		t.Errorf("season_hint = %v, want 1 (from Season 1 folder)", item.SeasonHint)
	}
	if len(group.Suggestions) == 0 {
		t.Fatalf("renamed file got no suggestions: %+v", group)
	}
	top := group.Suggestions[0]
	if top.TitleName != "Harbor Lights" || !top.Preselect {
		t.Errorf("top suggestion = %+v, want Harbor Lights exact preselect", top)
	}

	// Dry run via the new title_id path: destination reported, file
	// and DB untouched.
	body := fmt.Sprintf(`{"dry_run":true,"items":[{"src_path":%q,"title_id":%d,"episode_number":1}]}`, video, ep.TitleID)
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
