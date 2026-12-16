//go:build !windows

package shell

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

// NewInstanceGuard returns the advisory-lock guard backed by
// <stateDir>/circleflix.lock. The lock is per user session like the
// Windows mutex; the lock file itself is never deleted (deleting a
// flock file races with a process about to lock it).
func NewInstanceGuard(stateDir string) InstanceGuard {
	return &fileGuard{path: filepath.Join(stateDir, "circleflix.lock")}
}

type fileGuard struct {
	path string
	file *os.File
}

func (g *fileGuard) Acquire(wait time.Duration) (bool, error) {
	if err := os.MkdirAll(filepath.Dir(g.path), 0o755); err != nil {
		return false, fmt.Errorf("create lock directory: %w", err)
	}
	f, err := os.OpenFile(g.path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return false, fmt.Errorf("open lock file: %w", err)
	}
	deadline := time.Now().Add(wait)
	for {
		err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			g.file = f
			return true, nil
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) {
			_ = f.Close()
			return false, fmt.Errorf("lock %s: %w", g.path, err)
		}
		if wait <= 0 || time.Now().After(deadline) {
			_ = f.Close()
			return false, nil
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func (g *fileGuard) Release() {
	if g.file == nil {
		return
	}
	_ = syscall.Flock(int(g.file.Fd()), syscall.LOCK_UN)
	_ = g.file.Close()
	g.file = nil
}
