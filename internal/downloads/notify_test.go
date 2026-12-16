package downloads

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zaheen4/circleflix/internal/config"
)

func strp(v string) *string { return &v }

type recordedRun struct {
	argv    []string
	timeout time.Duration
}

func fakeRun(record *recordedRun, code int, err error) RunCommand {
	return func(_ context.Context, argv []string, timeout time.Duration) (int, error) {
		record.argv = append([]string{}, argv...)
		record.timeout = timeout
		return code, err
	}
}

func TestCompletionMessage(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		title *string
		code  *string
		want  string
	}{
		{name: "both", title: strp("Parity Show"), code: strp("S01E02"), want: "Parity Show S01E02"},
		{name: "title only", title: strp("Parity Show"), want: "Parity Show"},
		{name: "code only", code: strp("S01E02"), want: "S01E02"},
		{name: "neither", want: "Download complete"},
		{name: "blank parts dropped", title: strp("  "), code: strp(""), want: "Download complete"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := CompletionMessage(tt.title, tt.code); got != tt.want {
				t.Errorf("CompletionMessage = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestNotifierArgvPerPlatform(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name       string
		platform   string
		wantRun    bool
		wantArgv   []string
		wantInArgv []string
	}{
		{
			name: "linux notify-send", platform: "linux", wantRun: true,
			wantArgv: []string{"notify-send", "-a", "CircleFlix", "Download complete", "Parity Show S01E02"},
		},
		{
			name: "windows powershell toast", platform: "windows", wantRun: true,
			wantArgv: []string{"powershell", "-NoProfile", "-NonInteractive", "-Command"},
			wantInArgv: []string{
				"ToastText02", "CreateToastNotifier('CircleFlix')",
				"CreateTextNode('Download complete')",
				"CreateTextNode('Parity Show S01E02')",
			},
		},
		{name: "unsupported platform no exec", platform: "darwin", wantRun: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			record := &recordedRun{}
			notifier := &Notifier{
				Platform: tt.platform,
				Run:      fakeRun(record, 0, nil),
				Logger:   slog.New(slog.NewTextHandler(io.Discard, nil)),
			}
			notifier.Notify(strp("Parity Show"), strp("S01E02"))
			if !tt.wantRun {
				if record.argv != nil {
					t.Fatalf("exec ran on unsupported platform: %v", record.argv)
				}
				return
			}
			if tt.wantArgv != nil {
				if len(record.argv) < len(tt.wantArgv) {
					t.Fatalf("argv = %v, want prefix %v", record.argv, tt.wantArgv)
				}
				for i, want := range tt.wantArgv {
					if record.argv[i] != want {
						t.Errorf("argv[%d] = %q, want %q (full %v)", i, record.argv[i], want, record.argv)
					}
				}
			}
			joined := strings.Join(record.argv, " ")
			for _, want := range tt.wantInArgv {
				if !strings.Contains(joined, want) {
					t.Errorf("argv %q missing %q", joined, want)
				}
			}
			if record.timeout != NotifyTimeout {
				t.Errorf("timeout = %v, want %v", record.timeout, NotifyTimeout)
			}
		})
	}
}

func TestNotifierEscapesWindowsToastText(t *testing.T) {
	t.Parallel()
	record := &recordedRun{}
	notifier := &Notifier{
		Platform: "windows",
		Run:      fakeRun(record, 0, nil),
		Logger:   slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	notifier.Notify(strp("O'Brien Show"), nil)
	script := record.argv[len(record.argv)-1]
	if !strings.Contains(script, "CreateTextNode('O''Brien Show')") {
		t.Errorf("script missing doubled single quote: %s", script)
	}
}

func TestNotifierFailureNeverPanics(t *testing.T) {
	t.Parallel()
	for _, code := range []int{0, 1} {
		for _, err := range []error{nil, errors.New("boom")} {
			notifier := &Notifier{
				Platform: "linux",
				Run:      fakeRun(&recordedRun{}, code, err),
				Logger:   slog.New(slog.NewTextHandler(io.Discard, nil)),
			}
			notifier.Notify(strp("Show"), nil)
		}
	}
	// A panicking exec seam is contained by the internal recover.
	notifier := &Notifier{
		Platform: "linux",
		Run: func(context.Context, []string, time.Duration) (int, error) {
			panic("exec exploded")
		},
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	notifier.Notify(nil, nil)
}

func TestDefaultRunCommandTimeoutKills(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("uses sh/sleep")
	}
	start := time.Now()
	code, err := defaultRunCommand(context.Background(), []string{"sh", "-c", "exec sleep 30"}, 50*time.Millisecond)
	elapsed := time.Since(start)
	if err == nil {
		t.Error("timeout run: want error, got nil")
	}
	if code == 0 {
		t.Errorf("timeout exit code = %d, want nonzero", code)
	}
	if elapsed > 2*time.Second {
		t.Errorf("timeout run took %v, want prompt kill", elapsed)
	}
}

func TestNewCompletionNotifierGating(t *testing.T) {
	t.Parallel()
	enabled := &config.Config{NotificationsEnabled: true}
	if sink := NewCompletionNotifier(enabled); sink == nil {
		t.Error("enabled: sink = nil, want a notifier")
	}
	disabled := &config.Config{NotificationsEnabled: false}
	if sink := NewCompletionNotifier(disabled); sink != nil {
		t.Error("disabled: sink non-nil, want documented no-op (nil)")
	}
	if sink := NewCompletionNotifier(nil); sink != nil {
		t.Error("nil config: sink non-nil")
	}
}

func TestWorkerCompletionUnaffectedByNotifyFailure(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	notified := 0
	env := newTestEnv(t, Options{
		Notify: func(titleName, episodeCode *string) {
			mu.Lock()
			notified++
			mu.Unlock()
			panic("notify sink exploded")
		},
	})
	total := int64(100)
	env.engine.statusFunc = func(gid string, call int) (StatusResult, error) {
		return StatusResult{Status: "complete", Completed: 100, Total: &total}, nil
	}
	title, ep := env.seedTitleEpisode(t, "Show", "available")
	job := env.enqueueEpisode(t, title, ep)
	waitFor(t, "job complete despite notify panic", func() bool { return env.jobStatus(t, job.ID) == "complete" })
	waitFor(t, "notify dispatched once", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return notified == 1
	})
}
