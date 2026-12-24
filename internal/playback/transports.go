package playback

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// Position is one normalized transport poll result.
type Position struct {
	Position *float64
	Duration *int64
	// KeyString is the player's current-item path/name; KeyIndex is an
	// mpv playlist-pos. Exactly one may be set.
	KeyString *string
	KeyIndex  *int64
}

// Process abstracts a spawned player process.
type Process interface {
	Terminate() error
	Wait() error
	Kill() error
	Exited() bool
	Pid() int
}

// SpawnFunc replaces process spawning (argv[0] is the player binary).
type SpawnFunc func(argv []string) (Process, error)

// VLCArgv mirrors the vlc spawn argv in PlaybackService.play.
func VLCArgv(binary string, port int, password string, resume int, paths ...string) []string {
	argv := []string{
		binary,
		"--extraintf", "http",
		"--http-host=127.0.0.1",
		fmt.Sprintf("--http-port=%d", port),
		fmt.Sprintf("--http-password=%s", password),
	}
	if resume != 0 {
		argv = append(argv, "--start-time", strconv.Itoa(resume))
	}
	argv = append(argv, "--qt-continue=0", "--no-one-instance", "--")
	argv = append(argv, paths...)
	return argv
}

// MPVArgv mirrors the mpv spawn argv in PlaybackService.play.
func MPVArgv(binary, socketPath string, resume int, paths ...string) []string {
	argv := []string{binary, fmt.Sprintf("--input-ipc-server=%s", socketPath)}
	if resume != 0 {
		argv = append(argv, fmt.Sprintf("--start=%d", resume))
	}
	argv = append(argv, "--")
	argv = append(argv, paths...)
	return argv
}

func randomToken(nbytes int) (string, error) {
	buf := make([]byte, nbytes)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("generate random token: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(buf), nil
}

// VLCClient polls the VLC lua HTTP interface.
type VLCClient struct {
	BaseURL  string // e.g. http://127.0.0.1:<port>
	Password string
	HTTP     *http.Client
}

func (c *VLCClient) httpClient() *http.Client {
	if c.HTTP != nil {
		return c.HTTP
	}
	return &http.Client{Timeout: 3 * time.Second}
}

type vlcStatus struct {
	Time     *float64
	Length   *float64
	Filename *string
}

func parseVLCStatus(body []byte) (vlcStatus, error) {
	var out vlcStatus
	dec := xml.NewDecoder(bytesReader(body))
	for {
		tok, err := dec.Token()
		if err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			return out, err
		}
		switch t := tok.(type) {
		case xml.StartElement:
			switch t.Name.Local {
			case "time", "length", "info":
				var text string
				if err := dec.DecodeElement(&text, &t); err != nil {
					return out, err
				}
				switch t.Name.Local {
				case "time":
					if v, err := strconv.ParseFloat(strings.TrimSpace(text), 64); err == nil {
						out.Time = &v
					}
				case "length":
					if v, err := strconv.ParseFloat(strings.TrimSpace(text), 64); err == nil {
						out.Length = &v
					}
				case "info":
					for _, attr := range t.Attr {
						if attr.Name.Local == "name" && attr.Value == "filename" {
							v := strings.TrimSpace(text)
							if v != "" {
								out.Filename = &v
							}
						}
					}
				}
			}
		}
	}
	return out, nil
}

func parseVLCPlaylistCurrent(body []byte) *string {
	dec := xml.NewDecoder(bytesReader(body))
	for {
		tok, err := dec.Token()
		if err != nil {
			return nil
		}
		start, ok := tok.(xml.StartElement)
		if !ok || start.Name.Local != "leaf" {
			continue
		}
		attrs := map[string]string{}
		for _, a := range start.Attr {
			attrs[a.Name.Local] = a.Value
		}
		if attrs["current"] != "current" {
			continue
		}
		if uri := attrs["uri"]; uri != "" {
			if u, err := url.Parse(uri); err == nil && u.Path != "" {
				if unq, err := url.PathUnescape(u.Path); err == nil {
					return &unq
				}
				return &u.Path
			}
			return &uri
		}
		if name := attrs["name"]; name != "" {
			return &name
		}
		return nil
	}
}

func bytesReader(b []byte) io.Reader { return bytes.NewReader(b) }

func (c *VLCClient) getBytes(ctx context.Context, url string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.SetBasicAuth("", c.Password)
	resp, err := c.httpClient().Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("vlc http %s: status %d", url, resp.StatusCode)
	}
	return io.ReadAll(io.LimitReader(resp.Body, 1<<20))
}

// Status mirrors _default_vlc_status_fetcher.
func (c *VLCClient) Status(ctx context.Context) (Position, error) {
	base := strings.TrimSuffix(c.BaseURL, "/") + "/requests"
	body, err := c.getBytes(ctx, base+"/status.xml")
	if err != nil {
		return Position{}, err
	}
	status, err := parseVLCStatus(body)
	if err != nil {
		return Position{}, err
	}
	var key *string
	if playlistBody, err := c.getBytes(ctx, base+"/playlist.xml"); err == nil {
		key = parseVLCPlaylistCurrent(playlistBody)
	}
	if key == nil {
		key = status.Filename
	}
	out := Position{KeyString: key}
	if status.Time != nil {
		f := float64(int(*status.Time))
		out.Position = &f
	}
	if status.Length != nil {
		n := int64(*status.Length)
		out.Duration = &n
	}
	return out, nil
}
