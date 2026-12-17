package api

import (
	"bytes"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// TestRequestLog pins the request-logging levels: failures at WARN,
// slow successes at INFO, routine successes only at DEBUG, and the
// response writer keeps http.Flusher for SSE handlers.
func TestRequestLog(t *testing.T) {
	newLogger := func(buf *bytes.Buffer, level slog.Level) *slog.Logger {
		return slog.New(slog.NewTextHandler(buf, &slog.HandlerOptions{Level: level}))
	}
	serve := func(handler http.Handler, path string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}

	t.Run("404 logs warn", func(t *testing.T) {
		var buf bytes.Buffer
		h := requestLog(newLogger(&buf, slog.LevelInfo), http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusNotFound)
		}))
		serve(h, "/api/titles/9999")
		out := buf.String()
		if !strings.Contains(out, "level=WARN") || !strings.Contains(out, "path=/api/titles/9999") || !strings.Contains(out, "status=404") {
			t.Errorf("log = %q, want WARN request line with path/status", out)
		}
	})

	t.Run("fast 200 is debug only", func(t *testing.T) {
		var buf bytes.Buffer
		h := requestLog(newLogger(&buf, slog.LevelInfo), http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte("ok"))
		}))
		serve(h, "/api/health")
		if buf.String() != "" {
			t.Errorf("INFO log = %q, want empty for fast 200", buf.String())
		}
	})

	t.Run("slow 200 logs info", func(t *testing.T) {
		var buf bytes.Buffer
		h := requestLog(newLogger(&buf, slog.LevelInfo), http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			time.Sleep(2100 * time.Millisecond)
			_, _ = w.Write([]byte("ok"))
		}))
		serve(h, "/slow")
		if out := buf.String(); !strings.Contains(out, "level=INFO") || !strings.Contains(out, "path=/slow") {
			t.Errorf("log = %q, want INFO line for slow request", out)
		}
	})

	t.Run("playlist not-ready 503 is debug only", func(t *testing.T) {
		notReady := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("X-CircleFlix-HLS-Not-Ready", "1")
			w.WriteHeader(http.StatusServiceUnavailable)
		})
		var buf bytes.Buffer
		h := requestLog(newLogger(&buf, slog.LevelInfo), notReady)
		serve(h, "/api/playback/7/hls/index.m3u8")
		if buf.String() != "" {
			t.Errorf("INFO log = %q, want empty (marked not-ready 503 demoted to DEBUG)", buf.String())
		}
		var bufDebug bytes.Buffer
		hDebug := requestLog(newLogger(&bufDebug, slog.LevelDebug), notReady)
		serve(hDebug, "/api/playback/7/hls/index.m3u8")
		if out := bufDebug.String(); !strings.Contains(out, "level=DEBUG") || !strings.Contains(out, "status=503") {
			t.Errorf("DEBUG log = %q, want DEBUG 503 line", out)
		}
		// Unmarked 503 on the playlist path stays at WARN (genuine
		// failures such as ffmpeg-unavailable must not be masked).
		var bufUnmarked bytes.Buffer
		hUnmarked := requestLog(newLogger(&bufUnmarked, slog.LevelInfo), http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusServiceUnavailable)
		}))
		serve(hUnmarked, "/api/playback/7/hls/index.m3u8")
		if out := bufUnmarked.String(); !strings.Contains(out, "level=WARN") || !strings.Contains(out, "status=503") {
			t.Errorf("unmarked playlist 503 log = %q, want WARN line", out)
		}
		// Other 503s stay at WARN.
		var bufWarn bytes.Buffer
		hWarn := requestLog(newLogger(&bufWarn, slog.LevelInfo), http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusServiceUnavailable)
		}))
		serve(hWarn, "/api/playback/7/hls/seg-0000.m4s")
		if out := bufWarn.String(); !strings.Contains(out, "level=WARN") {
			t.Errorf("segment 503 log = %q, want WARN (only marked not-ready demoted)", out)
		}
	})

	t.Run("flusher preserved", func(t *testing.T) {
		var buf bytes.Buffer
		h := requestLog(newLogger(&buf, slog.LevelDebug), http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			f, ok := w.(http.Flusher)
			if !ok {
				t.Error("wrapped writer does not implement http.Flusher")
				return
			}
			f.Flush()
			_, _ = w.Write([]byte("data: chunk\n\n"))
		}))
		rec := serve(h, "/api/downloads/stream")
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "chunk") {
			t.Errorf("stream response = %d %q, want chunk flushed through", rec.Code, rec.Body.String())
		}
		if out := buf.String(); !strings.Contains(out, "level=DEBUG") {
			t.Errorf("log = %q, want DEBUG line at debug level", out)
		}
	})
}
