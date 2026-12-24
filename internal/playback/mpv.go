package playback

import (
	"bufio"
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

// MPVSocketPath mirrors _mpv_socket_path (named pipe on Windows,
// temp unix socket elsewhere).
func MPVSocketPath() (string, error) {
	token, err := randomToken(8)
	if err != nil {
		return "", err
	}
	if runtime.GOOS == "windows" {
		return `\\.\pipe\circleflix-mpv-` + token, nil
	}
	return filepath.Join(os.TempDir(), "circleflix-mpv-"+token+".sock"), nil
}

const mpvPipePrefix = `\\.\pipe\`

// MPVClient polls mpv over its JSON IPC socket (get_property round-trips,
// mirroring the Python fetcher; observe_property is not used).
type MPVClient struct {
	SocketPath string
	// Dial overrides the connection (tests inject a fake IPC server
	// listener address through a unix socket path instead).
	Dial func(address string) (net.Conn, error)
}

func (c *MPVClient) dial(address string) (net.Conn, error) {
	if c.Dial != nil {
		return c.Dial(address)
	}
	if strings.HasPrefix(address, mpvPipePrefix) {
		return dialMPVPipe(address)
	}
	return net.DialTimeout("unix", address, 3*time.Second)
}

type mpvReply struct {
	Data      json.RawMessage `json:"data"`
	RequestID int             `json:"request_id"`
	Error     string          `json:"error"`
}

// Position mirrors _default_mpv_position_fetcher / _mpv_pipe_sync_fetch.
func (c *MPVClient) Position(ctx context.Context) (Position, error) {
	conn, err := c.dial(c.SocketPath)
	if err != nil {
		return Position{}, err
	}
	defer func() { _ = conn.Close() }()
	// Blocking named-pipe handles do not support deadlines, so a
	// cancel watcher closes the connection to unblock a pending Read.
	watchDone := make(chan struct{})
	defer close(watchDone)
	go func() {
		select {
		case <-ctx.Done():
			_ = conn.Close()
		case <-watchDone:
		}
	}()
	if deadline, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(deadline) // named pipes ignore deadlines; cancellation closes conn
	} else {
		_ = conn.SetDeadline(time.Now().Add(3 * time.Second)) // named pipes ignore deadlines
	}
	requests := []struct {
		id   int
		prop string
	}{{1, "time-pos"}, {2, "duration"}, {3, "playlist-pos"}, {4, "path"}}
	for _, r := range requests {
		line, _ := json.Marshal(map[string]any{"command": []string{"get_property", r.prop}, "request_id": r.id})
		if _, err := conn.Write(append(line, '\n')); err != nil {
			return Position{}, err
		}
	}
	reader := bufio.NewReader(conn)
	var position, duration *float64
	var playlistPos *int64
	var currentPath *string
	consume := func(line []byte) {
		var reply mpvReply
		if err := json.Unmarshal(line, &reply); err != nil || reply.Data == nil || string(reply.Data) == "null" {
			return
		}
		switch reply.RequestID {
		case 1:
			var v float64
			if json.Unmarshal(reply.Data, &v) == nil {
				position = &v
			}
		case 2:
			var v float64
			if json.Unmarshal(reply.Data, &v) == nil {
				duration = &v
			}
		case 3:
			var v int64
			if json.Unmarshal(reply.Data, &v) == nil {
				playlistPos = &v
			}
		case 4:
			var v string
			if json.Unmarshal(reply.Data, &v) == nil {
				currentPath = &v
			}
		}
	}
	for position == nil || duration == nil {
		line, err := reader.ReadBytes('\n')
		if len(line) > 0 {
			consume(line)
		}
		if err != nil {
			break
		}
	}
	// Brief drain for playlist-pos/path replies (mpv answers in order).
	for i := 0; i < 2 && (currentPath == nil || playlistPos == nil); i++ {
		_ = conn.SetReadDeadline(time.Now().Add(200 * time.Millisecond)) // named pipes ignore deadlines; cancellation closes conn
		line, err := reader.ReadBytes('\n')
		if len(line) > 0 {
			consume(line)
		}
		if err != nil {
			break
		}
	}
	out := Position{Position: position}
	if duration != nil {
		n := int64(*duration)
		out.Duration = &n
	}
	if currentPath != nil {
		out.KeyString = currentPath
	} else {
		out.KeyIndex = playlistPos
	}
	return out, nil
}
