package shell

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestParseMode(t *testing.T) {
	tests := []struct {
		name string
		args []string
		want Mode
	}{
		{"no flags", nil, ModeDefault},
		{"background", []string{"--background"}, ModeBackground},
		{"console", []string{"--console"}, ModeConsole},
		{"console beats background", []string{"--background", "--console"}, ModeConsole},
		{"console beats background reversed", []string{"--console", "--background"}, ModeConsole},
		{"unrelated flags", []string{"--lan", "-port", "9000"}, ModeDefault},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := ParseMode(tt.args); got != tt.want {
				t.Errorf("ParseMode(%v) = %v, want %v", tt.args, got, tt.want)
			}
		})
	}
}

func TestModeBehavior(t *testing.T) {
	tests := []struct {
		mode        Mode
		wantBrowser bool
		wantTray    bool
	}{
		{ModeDefault, true, true},
		{ModeBackground, false, true},
		{ModeConsole, false, false},
	}
	for _, tt := range tests {
		if got := tt.mode.OpensBrowser(); got != tt.wantBrowser {
			t.Errorf("%v.OpensBrowser() = %v, want %v", tt.mode, got, tt.wantBrowser)
		}
		if got := tt.mode.RunsTray(); got != tt.wantTray {
			t.Errorf("%v.RunsTray() = %v, want %v", tt.mode, got, tt.wantTray)
		}
	}
}

func TestStripModeArgs(t *testing.T) {
	got := StripModeArgs([]string{"--console", "-port", "9000", "--background", "--lan"})
	want := []string{"-port", "9000", "--lan"}
	if strings.Join(got, " ") != strings.Join(want, " ") {
		t.Errorf("StripModeArgs = %v, want %v", got, want)
	}
}

func TestRelaunchArgs(t *testing.T) {
	got := RelaunchArgs([]string{"--console", "-port", "9000"})
	want := []string{"--background", "-port", "9000"}
	if strings.Join(got, " ") != strings.Join(want, " ") {
		t.Errorf("RelaunchArgs = %v, want %v", got, want)
	}
}

func TestClassifyDuplicate(t *testing.T) {
	tests := []struct {
		status ProbeStatus
		want   DuplicateAction
	}{
		{ProbeCircleFlix, DuplicateOpenBrowser},
		{ProbeBusy, DuplicateFailFast},
		{ProbeFree, DuplicateStart},
	}
	for _, tt := range tests {
		if got := ClassifyDuplicate(tt.status); got != tt.want {
			t.Errorf("ClassifyDuplicate(%v) = %v, want %v", tt.status, got, tt.want)
		}
	}
}

func TestPortInUseError(t *testing.T) {
	err := PortInUseError(18765, "/tmp/logs/circleflix.log")
	msg := err.Error()
	for _, want := range []string{"18765", "already in use", "CIRCLEFLIX_PORT", "/tmp/logs/circleflix.log"} {
		if !strings.Contains(msg, want) {
			t.Errorf("message %q missing %q", msg, want)
		}
	}
}

func freePort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()
	return port
}

func TestDefaultProbe(t *testing.T) {
	ctx := context.Background()

	t.Run("free port", func(t *testing.T) {
		if got := DefaultProbe(ctx, freePort(t)); got != ProbeFree {
			t.Errorf("DefaultProbe = %v, want free", got)
		}
	})

	t.Run("circleflix health", func(t *testing.T) {
		srv := httptest.NewUnstartedServer(nil)
		port := srv.Listener.Addr().(*net.TCPAddr).Port
		srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"status":"ok","port":` + strconv.Itoa(port) + `}`))
		})
		srv.Start()
		defer srv.Close()
		if got := DefaultProbe(ctx, port); got != ProbeCircleFlix {
			t.Errorf("DefaultProbe = %v, want circleflix", got)
		}
	})

	t.Run("foreign app on port", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte("not circleflix"))
		}))
		defer srv.Close()
		port := srv.Listener.Addr().(*net.TCPAddr).Port
		if got := DefaultProbe(ctx, port); got != ProbeBusy {
			t.Errorf("DefaultProbe = %v, want busy", got)
		}
	})

	t.Run("circleflix payload for another port", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(`{"status":"ok","port":1}`))
		}))
		defer srv.Close()
		port := srv.Listener.Addr().(*net.TCPAddr).Port
		if got := DefaultProbe(ctx, port); got != ProbeBusy {
			t.Errorf("DefaultProbe = %v, want busy", got)
		}
	})
}

func TestWaitUntilReady(t *testing.T) {
	calls := 0
	probe := func(context.Context, int) ProbeStatus {
		calls++
		if calls >= 3 {
			return ProbeCircleFlix
		}
		return ProbeFree
	}
	if !WaitUntilReady(context.Background(), 1, probe, time.Second, time.Millisecond) {
		t.Fatal("WaitUntilReady = false, want true after probe turns healthy")
	}

	never := func(context.Context, int) ProbeStatus { return ProbeFree }
	if WaitUntilReady(context.Background(), 1, never, 20*time.Millisecond, time.Millisecond) {
		t.Fatal("WaitUntilReady = true, want false on timeout")
	}
}

func TestRotatingWriter(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "logs", "circleflix.log")
	w, err := NewRotatingWriter(path, 32, 2)
	if err != nil {
		t.Fatalf("NewRotatingWriter: %v", err)
	}
	for i := 0; i < 5; i++ {
		if _, err := w.Write([]byte("0123456789abcdefghij")); err != nil {
			t.Fatalf("write %d: %v", i, err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat log: %v", err)
	}
	if info.Size() > 32 {
		t.Errorf("current log size = %d, want <= 32", info.Size())
	}
	for _, backup := range []string{path + ".1", path + ".2"} {
		if _, err := os.Stat(backup); err != nil {
			t.Errorf("backup %s missing: %v", backup, err)
		}
	}
	if _, err := os.Stat(path + ".3"); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("backup .3 exists beyond backup count: %v", err)
	}
}

func TestInstanceGuard(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("mutex guard is exercised on the Windows runner")
	}
	dir := t.TempDir()
	first := NewInstanceGuard(dir)
	second := NewInstanceGuard(dir)
	ok, err := first.Acquire(0)
	if err != nil || !ok {
		t.Fatalf("first Acquire = %v, %v; want true, nil", ok, err)
	}
	if ok, err := second.Acquire(0); err != nil || ok {
		t.Fatalf("second Acquire = %v, %v; want false, nil", ok, err)
	}
	first.Release()
	ok, err = second.Acquire(0)
	if err != nil || !ok {
		t.Fatalf("second Acquire after release = %v, %v; want true, nil", ok, err)
	}
	second.Release()
}

type fakeGuard struct {
	held  bool
	waits []time.Duration
}

func (g *fakeGuard) Acquire(wait time.Duration) (bool, error) {
	g.waits = append(g.waits, wait)
	if g.held {
		return false, nil
	}
	g.held = true
	return true, nil
}

func (g *fakeGuard) Release() { g.held = false }

func statusProbe(status ProbeStatus) ProbeFunc {
	return func(context.Context, int) ProbeStatus { return status }
}

func TestRunAlreadyRunningOpensBrowser(t *testing.T) {
	opened := ""
	app := New(Options{
		Mode:  ModeDefault,
		Port:  18792,
		Guard: &fakeGuard{held: true},
		Probe: statusProbe(ProbeCircleFlix),
		OpenURL: func(u string) bool {
			opened = u
			return true
		},
		Logger: testLogger(),
	})
	err := app.Run(context.Background(), func(int) (http.Handler, func(context.Context)) {
		t.Fatal("handler must not be built for a duplicate instance")
		return nil, nil
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if opened != URL(18792) {
		t.Errorf("opened %q, want %q", opened, URL(18792))
	}
}

func TestRunAlreadyRunningBackgroundSkipsBrowser(t *testing.T) {
	opened := false
	app := New(Options{
		Mode:    ModeBackground,
		Port:    18792,
		Guard:   &fakeGuard{held: true},
		Probe:   statusProbe(ProbeCircleFlix),
		OpenURL: func(string) bool { opened = true; return true },
		Logger:  testLogger(),
	})
	if err := app.Run(context.Background(), nil); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if opened {
		t.Error("background mode opened the browser")
	}
}

func TestRunPortBusyFailsFast(t *testing.T) {
	guard := &fakeGuard{}
	app := New(Options{
		Mode:   ModeConsole,
		Port:   18792,
		Guard:  guard,
		Probe:  statusProbe(ProbeBusy),
		Logger: testLogger(),
	})
	err := app.Run(context.Background(), nil)
	if err == nil || !strings.Contains(err.Error(), "already in use") {
		t.Fatalf("Run error = %v, want port-in-use", err)
	}
	if guard.held {
		t.Error("guard not released after failure")
	}
}

func TestRunWaitsForRestartHandoff(t *testing.T) {
	guard := &fakeGuard{held: true}
	app := New(Options{
		Mode:   ModeBackground,
		Port:   18792,
		Guard:  guard,
		Probe:  statusProbe(ProbeFree),
		Logger: testLogger(),
	})
	err := app.Run(context.Background(), nil)
	if err == nil || !strings.Contains(err.Error(), "still starting or stopping") {
		t.Fatalf("Run error = %v, want handoff timeout", err)
	}
	if len(guard.waits) != 2 || guard.waits[1] != RestartHandoffWait {
		t.Errorf("guard waits = %v, want [0 %v]", guard.waits, RestartHandoffWait)
	}
}

func testLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}
