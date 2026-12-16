//go:build windows

package shell

import (
	"errors"
	"fmt"
	"time"

	"golang.org/x/sys/windows"
)

// instanceMutexName is session-local: separate users and RDP sessions
// each get their own instance, matching the per-user install layout.
const instanceMutexName = `Local\CircleFlix-SingleInstance`

// NewInstanceGuard returns the Windows named-mutex guard. stateDir is
// unused (the mutex name is the identity).
func NewInstanceGuard(string) InstanceGuard {
	return &mutexGuard{}
}

type mutexGuard struct {
	handle windows.Handle
}

func (g *mutexGuard) Acquire(wait time.Duration) (bool, error) {
	name, err := windows.UTF16PtrFromString(instanceMutexName)
	if err != nil {
		return false, fmt.Errorf("encode mutex name: %w", err)
	}
	handle, err := windows.CreateMutex(nil, true, name)
	switch {
	case err == nil:
		g.handle = handle
		return true, nil
	case errors.Is(err, windows.ERROR_ALREADY_EXISTS):
		// Another CircleFlix owns the mutex. Its handle is still valid
		// for this process, but we do not own the mutex; close it.
		_ = windows.CloseHandle(handle)
	default:
		return false, fmt.Errorf("create single-instance mutex: %w", err)
	}
	if wait <= 0 {
		return false, nil
	}
	// Restart handoff: the old process stops its server and relaunches
	// the replacement before exiting, so wait for the mutex to be
	// released (usually well under a second).
	waitHandle, err := windows.OpenMutex(windows.SYNCHRONIZE|windows.MUTEX_MODIFY_STATE, false, name)
	if err != nil {
		return false, fmt.Errorf("open single-instance mutex: %w", err)
	}
	event, err := windows.WaitForSingleObject(waitHandle, uint32(wait/time.Millisecond))
	if err != nil || (event != windows.WAIT_OBJECT_0 && event != windows.WAIT_ABANDONED) {
		_ = windows.CloseHandle(waitHandle)
		return false, nil
	}
	g.handle = waitHandle
	return true, nil
}

func (g *mutexGuard) Release() {
	if g.handle == 0 {
		return
	}
	_ = windows.ReleaseMutex(g.handle)
	_ = windows.CloseHandle(g.handle)
	g.handle = 0
}
