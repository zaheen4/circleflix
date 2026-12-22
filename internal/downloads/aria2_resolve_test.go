package downloads

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func writeFakeBundled(t *testing.T, dir string) string {
	t.Helper()
	// Create both spellings so the test is platform-proof; discovery
	// picks the GOOS-appropriate one.
	for _, name := range []string{"aria2c", "aria2c.exe"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("fake"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	name := "aria2c"
	if runtime.GOOS == "windows" {
		name = "aria2c.exe"
	}
	return filepath.Join(dir, name)
}

func TestResolveBinaryFindsBundledBesideExe(t *testing.T) {
	// Not parallel: executableDir is a process-global seam.
	dir := t.TempDir()
	want := writeFakeBundled(t, dir)
	orig := executableDir
	executableDir = func() string { return dir }
	defer func() { executableDir = orig }()

	got, err := NewClient("").resolveBinary()
	if err != nil {
		t.Fatalf("resolveBinary: %v", err)
	}
	if got != want {
		t.Errorf("resolveBinary = %q, want bundled %q", got, want)
	}
}

func TestResolveBinaryConfiguredPathWinsOverBundled(t *testing.T) {
	// Not parallel: executableDir is a process-global seam.
	dir := t.TempDir()
	writeFakeBundled(t, dir)
	configured := filepath.Join(dir, "custom-aria2c")
	if err := os.WriteFile(configured, []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	orig := executableDir
	executableDir = func() string { return dir }
	defer func() { executableDir = orig }()

	got, err := NewClient(configured).resolveBinary()
	if err != nil {
		t.Fatalf("resolveBinary: %v", err)
	}
	if got != configured {
		t.Errorf("resolveBinary = %q, want configured %q", got, configured)
	}
}

func TestAria2MissingHintPlatformAppropriate(t *testing.T) {
	t.Parallel()
	hint := aria2MissingHint()
	if !strings.HasPrefix(hint, "aria2c is not installed") {
		t.Fatalf("hint = %q, want aria2-not-installed prefix", hint)
	}
	switch runtime.GOOS {
	case "windows":
		if strings.Contains(hint, "pacman") || strings.Contains(hint, "apt install") {
			t.Errorf("windows hint leaks Linux package advice: %q", hint)
		}
		if !strings.Contains(hint, "CIRCLEFLIX_ARIA2C_PATH") {
			t.Errorf("windows hint should point at the env override: %q", hint)
		}
	case "linux":
		if !strings.Contains(hint, "pacman") {
			t.Errorf("linux hint should keep distro examples: %q", hint)
		}
	}
}

func TestResolveBinaryUnavailableWithoutBundledOrPath(t *testing.T) {
	// Not parallel: executableDir is a process-global seam.
	if _, err := exec.LookPath("aria2c"); err == nil {
		t.Skip("aria2c is on PATH in this environment")
	}
	dir := t.TempDir()
	orig := executableDir
	executableDir = func() string { return dir }
	defer func() { executableDir = orig }()

	if _, err := NewClient("").resolveBinary(); err == nil {
		t.Fatal("resolveBinary = nil error, want Aria2Unavailable")
	} else if _, ok := err.(*Aria2Unavailable); !ok {
		t.Fatalf("resolveBinary error = %T %v, want *Aria2Unavailable", err, err)
	}
}
