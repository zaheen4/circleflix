package playback

import (
	"bufio"
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

func TestVLCArgvNoStartMinimizedFlag(t *testing.T) {
	t.Parallel()
	// Regression: --qt-start-minimized=0 is rejected as an unknown
	// option by this VLC build (spawn exits instantly, no window,
	// no audio). The vlcrc default is already not-minimized.
	argv := VLCArgv("/usr/bin/vlc", 4321, "secret", 0, "/media/a.mkv")
	for _, a := range argv {
		if a == "--qt-start-minimized=0" {
			t.Errorf("argv %v must not contain --qt-start-minimized=0 (rejected by vlc)", argv)
		}
	}
}

func TestParseHyprClientsByPid(t *testing.T) {
	t.Parallel()
	data := []byte(`[{"pid":111,"address":"0xaaa"},{"pid":222,"address":"0xbbb"}]`)
	addr, ok := parseHyprClients(data, 222)
	if !ok || addr != "0xbbb" {
		t.Errorf("parseHyprClients(222) = %q,%v, want 0xbbb,true", addr, ok)
	}
	if _, ok := parseHyprClients(data, 999); ok {
		t.Error("parseHyprClients(999) ok = true, want false")
	}
}

func TestVLCStatusParsing(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, pass, _ := r.BasicAuth()
		if pass != "secret" {
			t.Errorf("basic auth user=%q pass=%q, want password secret", user, pass)
		}
		switch r.URL.Path {
		case "/requests/status.xml":
			_, _ = w.Write([]byte(`<root><time>42</time><length>3600</length><state>playing</state><info name="filename">ep1.mkv</info></root>`))
		case "/requests/playlist.xml":
			_, _ = w.Write([]byte(`<root><node><leaf uri="file:///media/Show/ep1.mkv" name="ep1.mkv"/><leaf current="current" uri="file:///media/Show/ep2.mkv" name="ep2.mkv"/></node></root>`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	client := &VLCClient{BaseURL: srv.URL, Password: "secret"}
	pos, err := client.Status(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if pos.Position == nil || *pos.Position != 42 {
		t.Errorf("position = %v, want 42", pos.Position)
	}
	if pos.Duration == nil || *pos.Duration != 3600 {
		t.Errorf("duration = %v, want 3600", pos.Duration)
	}
	if pos.KeyString == nil || *pos.KeyString != "/media/Show/ep2.mkv" {
		t.Errorf("key = %v, want playlist current path", pos.KeyString)
	}
}

func TestVLCStatusFilenameFallback(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/requests/status.xml":
			_, _ = w.Write([]byte(`<root><time>5</time><length>100</length><info name="filename">only.mkv</info></root>`))
		default:
			w.WriteHeader(http.StatusInternalServerError)
		}
	}))
	defer srv.Close()
	pos, err := (&VLCClient{BaseURL: srv.URL}).Status(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if pos.KeyString == nil || *pos.KeyString != "only.mkv" {
		t.Errorf("key = %v, want status filename fallback", pos.KeyString)
	}
}

func TestMPVPositionOverFakeIPC(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	sockPath := filepath.Join(dir, "mpv.sock")
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		reader := bufio.NewReader(conn)
		lines := ""
		for strings.Count(lines, "\n") < 4 {
			line, err := reader.ReadString('\n')
			lines += line
			if err != nil {
				break
			}
		}
		requests := strings.Count(lines, "get_property")
		if requests != 4 {
			t.Errorf("expected 4 get_property lines, got %d (%q)", requests, lines)
		}
		replies := []string{
			`{"data": 61.5, "request_id": 1}`,
			`{"data": 3600.0, "request_id": 2}`,
			`{"data": 1, "request_id": 3}`,
			`{"data": "/media/Show/ep2.mkv", "request_id": 4}`,
		}
		for _, line := range replies {
			_, _ = conn.Write([]byte(line + "\n"))
		}
		// Keep the connection open briefly so short reads complete.
		_, _ = conn.Read(make([]byte, 16))
	}()
	client := &MPVClient{SocketPath: sockPath}
	pos, err := client.Position(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if pos.Position == nil || *pos.Position != 61.5 {
		t.Errorf("position = %v, want 61.5", pos.Position)
	}
	if pos.Duration == nil || *pos.Duration != 3600 {
		t.Errorf("duration = %v, want 3600", pos.Duration)
	}
	if pos.KeyString == nil || *pos.KeyString != "/media/Show/ep2.mkv" {
		t.Errorf("key = %v, want path", pos.KeyString)
	}
	if pos.KeyIndex != nil {
		t.Errorf("key index = %v, want nil when path present", pos.KeyIndex)
	}
}
