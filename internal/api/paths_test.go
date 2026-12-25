package api

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestIsWritableDir(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	file := filepath.Join(dir, "file.txt")
	if err := os.WriteFile(file, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name string
		path string
		want bool
	}{
		{name: "writable dir", path: dir, want: true},
		{name: "missing dir", path: filepath.Join(dir, "nope"), want: false},
		{name: "regular file", path: file, want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := isWritableDir(tt.path); got != tt.want {
				t.Errorf("isWritableDir(%q) = %v, want %v", tt.path, got, tt.want)
			}
		})
	}

	// A read-only directory must probe unwritable (skipped as root,
	// which bypasses permission checks; on Windows a directory's
	// read-only attribute does not block file creation, so the
	// probe legitimately reports writable there).
	if os.Geteuid() != 0 && runtime.GOOS != "windows" {
		ro := filepath.Join(dir, "readonly")
		if err := os.Mkdir(ro, 0o500); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(ro, 0o700) })
		if isWritableDir(ro) {
			t.Errorf("isWritableDir(readonly dir) = true, want false")
		}
	}

	// The probe file must not linger.
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".circleflix-write-test-") {
			t.Errorf("probe file left behind: %s", e.Name())
		}
	}
}
