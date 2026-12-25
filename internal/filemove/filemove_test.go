package filemove

import (
	"os"
	"path/filepath"
	"testing"
)

func writeFile(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestSidecarPathsFor(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	video := filepath.Join(dir, "Movie.2024.1080p.mkv")
	for _, name := range []string{
		"Movie.2024.1080p.mkv",
		"Movie.2024.1080p.srt",
		"Movie.2024.1080p.en.ass",
		"Movie.2024.1080p.pt-br.vtt",
		"Movie.2024.1080p.idx",
		"Movie.2024.1080p.sub",
		"Movie.2024.1080p.nfo",           // not a subtitle sidecar
		"Movie.2024.1080p2.srt",          // different stem
		"Other.Movie.srt",                // different stem
		"Movie.2024.1080p.directors.srt", // suffix too long-ish but valid shape? letters only, len 9 -> matches lang rule
	} {
		writeFile(t, filepath.Join(dir, name))
	}
	got := SidecarPathsFor(video)
	var names []string
	for _, p := range got {
		names = append(names, filepath.Base(p))
	}
	want := []string{
		"Movie.2024.1080p.directors.srt",
		"Movie.2024.1080p.en.ass",
		"Movie.2024.1080p.idx",
		"Movie.2024.1080p.pt-br.vtt",
		"Movie.2024.1080p.srt",
		"Movie.2024.1080p.sub",
	}
	if len(names) != len(want) {
		t.Fatalf("sidecars = %v, want %v", names, want)
	}
	for i := range want {
		if names[i] != want[i] {
			t.Fatalf("sidecars = %v, want sorted %v", names, want)
		}
	}
}

func TestMoveWithSidecars(t *testing.T) {
	t.Parallel()
	srcDir := t.TempDir()
	dstDir := t.TempDir()
	src := filepath.Join(srcDir, "Film.2024.mkv")
	writeFile(t, src)
	writeFile(t, filepath.Join(srcDir, "Film.2024.en.srt"))
	writeFile(t, filepath.Join(srcDir, "Film.2024.srt"))
	writeFile(t, filepath.Join(srcDir, "Unrelated.srt"))

	dest := filepath.Join(dstDir, "Renamed Film.mkv")
	pairs, err := MoveWithSidecars(src, dest)
	if err != nil {
		t.Fatal(err)
	}
	if len(pairs) != 3 {
		t.Fatalf("pairs = %+v, want video + 2 sidecars", pairs)
	}
	for _, p := range pairs {
		if _, err := os.Stat(p.To); err != nil {
			t.Errorf("moved dest missing: %s (%v)", p.To, err)
		}
		if _, err := os.Stat(p.From); !os.IsNotExist(err) {
			t.Errorf("source still exists after move: %s", p.From)
		}
	}
	if filepath.Base(pairs[2].To) != "Renamed Film.srt" {
		t.Errorf("sidecar dest name = %q, want Renamed Film.srt", filepath.Base(pairs[2].To))
	}
	if _, err := os.Stat(filepath.Join(srcDir, "Unrelated.srt")); err != nil {
		t.Errorf("unrelated file was touched: %v", err)
	}
}

func TestMoveWithSidecarsSkipsDestCollision(t *testing.T) {
	t.Parallel()
	srcDir := t.TempDir()
	dstDir := t.TempDir()
	src := filepath.Join(srcDir, "Film.mkv")
	writeFile(t, src)
	writeFile(t, filepath.Join(srcDir, "Film.srt"))
	writeFile(t, filepath.Join(dstDir, "Film.srt")) // collision at dest

	pairs, err := MoveWithSidecars(src, filepath.Join(dstDir, "Film.mkv"))
	if err != nil {
		t.Fatal(err)
	}
	if len(pairs) != 1 {
		t.Fatalf("pairs = %+v, want only the video", pairs)
	}
	if _, err := os.Stat(filepath.Join(srcDir, "Film.srt")); err != nil {
		t.Errorf("colliding sidecar should stay put: %v", err)
	}
}

func TestPruneEmptyDirs(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	keep := filepath.Join(root, "Show", "Season 1", "keep.mkv")
	writeFile(t, keep)
	empty := filepath.Join(root, "Gone", "Season 1")
	if err := os.MkdirAll(empty, 0o755); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(root, "..", "outside-prune-target")
	if err := PruneEmptyDirs(root, outside); err != nil {
		t.Fatal(err)
	}
	if err := PruneEmptyDirs(root, empty); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "Gone")); !os.IsNotExist(err) {
		t.Errorf("empty chain not pruned (stat err %v)", err)
	}
	// Non-empty chain: the season dir holding keep.mkv stops the climb.
	if err := PruneEmptyDirs(root, filepath.Dir(keep)); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(keep); err != nil {
		t.Errorf("keep file removed: %v", err)
	}
	// Root itself is never removed, even when empty.
	emptyRoot := t.TempDir()
	if err := PruneEmptyDirs(emptyRoot, emptyRoot); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(emptyRoot); err != nil {
		t.Errorf("root removed: %v", err)
	}
}
