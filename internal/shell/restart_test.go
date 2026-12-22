package shell

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// G5-01: a duplicate launch must classify from the health probe alone,
// before the guard (and therefore before any state-dir file exists).
func TestRunDuplicateCreatesNoStateFiles(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name     string
		probe    ProbeStatus
		wantErr  bool
		wantOpen bool
	}{
		{name: "healthy existing opens browser", probe: ProbeCircleFlix, wantOpen: true},
		{name: "foreign occupant fails fast", probe: ProbeBusy, wantErr: true},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			stateDir := filepath.Join(t.TempDir(), "state")
			opened := false
			started := false
			app := New(Options{
				Mode:     ModeDefault,
				Port:     18792,
				StateDir: stateDir,
				Guard:    NewInstanceGuard(stateDir),
				Probe:    statusProbe(tt.probe),
				OpenURL:  func(string) bool { opened = true; return true },
				Logger:   testLogger(),
				Startup: func() (func(context.Context), error) {
					started = true
					return nil, nil
				},
			})
			err := app.Run(context.Background(), func(int) (http.Handler, func(context.Context)) {
				t.Fatal("handler must not be built for a duplicate instance")
				return nil, nil
			})
			if tt.wantErr {
				if err == nil {
					t.Fatal("want port-in-use error, got nil")
				}
			} else if err != nil {
				t.Fatalf("Run: %v", err)
			}
			if opened != tt.wantOpen {
				t.Errorf("opened = %v, want %v", opened, tt.wantOpen)
			}
			if started {
				t.Error("startup ran for a duplicate instance (DB/worker side effects)")
			}
			if _, statErr := os.Stat(stateDir); !os.IsNotExist(statErr) {
				t.Errorf("state dir created on duplicate launch (stat err = %v)", statErr)
			}
		})
	}
}

type restartTray struct {
	once    sync.Once
	actions TrayActions
	ready   chan struct{}
	stop    chan struct{}
}

func newRestartTray() *restartTray {
	return &restartTray{ready: make(chan struct{}), stop: make(chan struct{})}
}

func (t *restartTray) Run(actions TrayActions, _ TrayOptions) error {
	t.actions = actions
	t.once.Do(func() { close(t.ready) })
	<-t.stop
	return nil
}

func (t *restartTray) Stop() { close(t.stop) }

// G5-02: Run must not return before a requested Restart has completed;
// the replacement is launched while the old process is still exiting.
func TestRunRestartCompletesBeforeReturn(t *testing.T) {
	t.Parallel()
	tray := newRestartTray()
	var probeCalls atomic.Int64
	probe := func(context.Context, int) ProbeStatus {
		// Preflight and post-guard probes see a free port; readiness
		// polling then sees the running server.
		if probeCalls.Add(1) <= 2 {
			return ProbeFree
		}
		return ProbeCircleFlix
	}
	restartStarted := make(chan struct{})
	releaseRestart := make(chan struct{})
	var restartCompleted atomic.Bool
	app := New(Options{
		Mode:            ModeDefault,
		Host:            "127.0.0.1",
		Port:            0, // ephemeral
		Guard:           &fakeGuard{},
		Probe:           probe,
		Tray:            tray,
		OpenURL:         func(string) bool { return true },
		OpenPath:        func(string) bool { return true },
		ReadyTimeout:    2 * time.Second,
		ReadyPoll:       time.Millisecond,
		ShutdownTimeout: time.Second,
		Restart: func() error {
			close(restartStarted)
			<-releaseRestart
			restartCompleted.Store(true)
			return nil
		},
		Logger: testLogger(),
	})
	runDone := make(chan error, 1)
	go func() {
		runDone <- app.Run(context.Background(), func(int) (http.Handler, func(context.Context)) {
			mux := http.NewServeMux()
			mux.HandleFunc("/api/health", func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte(`{"status":"ok"}`))
			})
			return mux, nil
		})
	}()
	select {
	case <-tray.ready:
	case <-time.After(5 * time.Second):
		t.Fatal("tray never started")
	}
	go tray.actions.Restart()
	select {
	case <-restartStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("Restart never invoked")
	}
	select {
	case err := <-runDone:
		t.Fatalf("Run returned (%v) while Restart was still blocked", err)
	case <-time.After(150 * time.Millisecond):
	}
	close(releaseRestart)
	select {
	case err := <-runDone:
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not return after Restart completed")
	}
	if !restartCompleted.Load() {
		t.Error("Run returned before the restart handoff completed")
	}
}

// Concurrent restart requests (tray double-click racing the signal
// goroutine) must run the relaunch exactly once and never panic on
// the restartDone close.
func TestRunConcurrentRestartRunsOnce(t *testing.T) {
	t.Parallel()
	tray := newRestartTray()
	var probeCalls atomic.Int64
	probe := func(context.Context, int) ProbeStatus {
		if probeCalls.Add(1) <= 2 {
			return ProbeFree
		}
		return ProbeCircleFlix
	}
	var restartCalls atomic.Int64
	release := make(chan struct{})
	signal := make(chan struct{}, 1)
	app := New(Options{
		Mode:            ModeDefault,
		Host:            "127.0.0.1",
		Port:            0,
		Guard:           &fakeGuard{},
		Probe:           probe,
		Tray:            tray,
		OpenURL:         func(string) bool { return true },
		OpenPath:        func(string) bool { return true },
		ReadyTimeout:    2 * time.Second,
		ReadyPoll:       time.Millisecond,
		ShutdownTimeout: time.Second,
		RestartSignal:   signal,
		Restart: func() error {
			restartCalls.Add(1)
			<-release
			return nil
		},
		Logger: testLogger(),
	})
	runDone := make(chan error, 1)
	go func() {
		runDone <- app.Run(context.Background(), func(int) (http.Handler, func(context.Context)) {
			mux := http.NewServeMux()
			mux.HandleFunc("/api/health", func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte(`{"status":"ok"}`))
			})
			return mux, nil
		})
	}()
	select {
	case <-tray.ready:
	case <-time.After(5 * time.Second):
		t.Fatal("tray never started")
	}
	// Fire three tray restarts plus the signal path concurrently.
	// The CAS winner blocks inside Restart on <-release, so the
	// test must NOT wait for the firing goroutines before releasing
	// it (the winner is one of them; losers return immediately).
	// Wait until every caller has attempted and the winner is
	// inside the closure, then release. The exactly-once outcome
	// is CAS-guaranteed in every interleaving.
	var attempts atomic.Int64
	for i := 0; i < 3; i++ {
		go func() { attempts.Add(1); tray.actions.Restart() }()
	}
	go func() { attempts.Add(1); signal <- struct{}{} }()
	deadline := time.Now().Add(5 * time.Second)
	for attempts.Load() < 4 || restartCalls.Load() < 1 {
		if time.Now().After(deadline) {
			t.Fatalf("restart attempts = %d, calls = %d; want all callers attempted, winner entered",
				attempts.Load(), restartCalls.Load())
		}
		time.Sleep(time.Millisecond)
	}
	close(release)
	select {
	case err := <-runDone:
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not return after Restart completed")
	}
	if got := restartCalls.Load(); got != 1 {
		t.Errorf("Restart invoked %d times, want exactly 1", got)
	}
}
