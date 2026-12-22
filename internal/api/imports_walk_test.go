package api

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"testing"
)

// TestWalkVideoFilesParallelCorrectness pins the parallel walk's output
// semantics against a fixture exercising every prune/filter rule of the
// sequential walk: depth bound, hidden-directory pruning, video-only
// filter, containment via resolved paths, symlinked files pointing
// outside the root, and symlinked directories (followed with a
// per-subtree boundary and a visited-set cycle guard).
func TestWalkVideoFilesParallelCorrectness(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()

	write := func(path string) string {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("video"), 0o644); err != nil {
			t.Fatal(err)
		}
		return path
	}
	mustSymlink := func(target, link string) {
		if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, link); err != nil {
			t.Fatal(err)
		}
	}

	var want []string
	// Videos at depths 0..MaxScanDepth are included.
	want = append(want, write(filepath.Join(root, "top.mkv")))
	want = append(want, write(filepath.Join(root, "a", "one.mkv")))
	want = append(want, write(filepath.Join(root, "a", "b", "two.mp4")))
	want = append(want, write(filepath.Join(root, "a", "b", "c", "three.avi")))
	// Fan-out siblings so traversal actually runs concurrently.
	for i := range 16 {
		want = append(want, write(filepath.Join(root, fmt.Sprintf("fan%02d", i), fmt.Sprintf("movie%02d.mkv", i))))
	}

	// Beyond MaxScanDepth: excluded.
	write(filepath.Join(root, "a", "b", "c", "d", "four.mkv"))
	// Hidden directory: pruned with its contents.
	write(filepath.Join(root, ".hidden", "secret.mkv"))
	// Non-video files: excluded.
	write(filepath.Join(root, "notes.txt"))
	write(filepath.Join(root, "a", "notes.txt"))

	// Symlink to a file outside the root: excluded by containment.
	outsideVideo := write(filepath.Join(outside, "outside.mkv"))
	mustSymlink(outsideVideo, filepath.Join(root, "link_out.mkv"))
	// Symlinked directory: followed with the target as its boundary,
	// so videos under it appear (via the link path), and a symlink
	// back to the root is cut by the visited set instead of looping.
	viaLink := write(filepath.Join(outside, "only-via-linkdir.mkv"))
	mustSymlink(outside, filepath.Join(root, "linkdir"))
	mustSymlink(root, filepath.Join(root, "linkdir-loop"))
	want = append(want, filepath.Join(root, "linkdir", "outside.mkv"), filepath.Join(root, "linkdir", "only-via-linkdir.mkv"))
	_ = viaLink

	sort.Strings(want)
	for attempt := range 3 {
		got := walkVideoFiles(root, MaxScanDepth)
		if !slices.Equal(got, want) {
			t.Fatalf("attempt %d: walkVideoFiles mismatch\n got: %q\nwant: %q", attempt, got, want)
		}
	}
}
