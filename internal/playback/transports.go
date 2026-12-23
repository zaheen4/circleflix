package playback

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"regexp"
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

// MPCArgv mirrors the mpc spawn argv (no resume seek exists).
// The `--` separator is only emitted when a path could be mistaken
// for an option: MPC-BE on Windows silently fails to start its web
// server (breaking position tracking) when launched with `--`.
func MPCArgv(binary string, paths ...string) []string {
	argv := []string{binary}
	for _, p := range paths {
		if strings.HasPrefix(p, "-") {
			argv = append(argv, "--")
			break
		}
	}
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
			if err.Error() == "EOF" {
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

// MPCClient polls the MPC-HC/BE web interface.
type MPCClient struct {
	BaseURL string // default http://127.0.0.1:13579
	HTTP    *http.Client
}

const defaultMPCBaseURL = "http://127.0.0.1:13579"

func (c *MPCClient) httpClient() *http.Client {
	if c.HTTP != nil {
		return c.HTTP
	}
	return &http.Client{Timeout: 3 * time.Second}
}

func (c *MPCClient) baseURL() string {
	if c.BaseURL != "" {
		return strings.TrimSuffix(c.BaseURL, "/")
	}
	return defaultMPCBaseURL
}

var mpcFieldNames = []string{"state", "position", "duration", "positionstring", "durationstring", "filename", "filedir", "file"}

// ParseMPCTimeValue mirrors _parse_mpc_time_value.
func ParseMPCTimeValue(raw string) *float64 {
	text := strings.Trim(strings.TrimSpace(raw), ",;")
	if text == "" {
		return nil
	}
	if strings.Contains(text, ":") {
		total := 0.0
		for _, part := range strings.Split(text, ":") {
			v, err := strconv.ParseFloat(strings.TrimSpace(part), 64)
			if err != nil {
				return nil
			}
			total = total*60 + v
		}
		return &total
	}
	f, err := strconv.ParseFloat(text, 64)
	if err != nil {
		return nil
	}
	if math.Abs(f) >= 10000 {
		f = f / 1000.0
	}
	return &f
}

func parseMPCState(raw string) *int64 {
	text := strings.ToLower(strings.TrimSpace(raw))
	switch text {
	case "stopped":
		n := int64(0)
		return &n
	case "paused":
		n := int64(1)
		return &n
	case "playing":
		n := int64(2)
		return &n
	}
	f, err := strconv.ParseFloat(text, 64)
	if err != nil {
		return nil
	}
	n := int64(f)
	return &n
}

func mpcCurrentKey(fields map[string]string) *string {
	filename := strings.TrimSpace(fields["filename"])
	filedir := strings.TrimSpace(fields["filedir"])
	if filename != "" && filedir != "" {
		sep := "/"
		if strings.Contains(filedir, "\\") {
			sep = "\\"
		}
		v := strings.TrimRight(filedir, "\\/") + sep + strings.TrimLeft(filename, "\\/")
		return &v
	}
	if filename != "" {
		return &filename
	}
	if v := strings.TrimSpace(fields["file"]); v != "" {
		return &v
	}
	return nil
}

func mpcPositionFromFields(fields map[string]string) Position {
	position := ParseMPCTimeValue(fields["positionstring"])
	if position == nil {
		position = ParseMPCTimeValue(fields["position"])
	}
	durationF := ParseMPCTimeValue(fields["durationstring"])
	if durationF == nil {
		durationF = ParseMPCTimeValue(fields["duration"])
	}
	state := parseMPCState(fields["state"])
	if state != nil && *state == 0 {
		position = nil
	}
	out := Position{KeyString: mpcCurrentKey(fields)}
	if position != nil {
		out.Position = position
	}
	if durationF != nil {
		n := int64(*durationF)
		out.Duration = &n
	}
	return out
}

var (
	mpcElementRe = regexp.MustCompile(`(?i)id=["'](` + strings.Join(mpcFieldNames, "|") + `)["'][^>]*>([^<]*)`)
	mpcAssignRe  = regexp.MustCompile(`(?i)\b(` + strings.Join(mpcFieldNames, "|") + `)\s*[:=]\s*["']?([^;"'<\n]+)`)
)

// ParseMPCVariablesHTML mirrors _parse_mpc_variables_html.
func ParseMPCVariablesHTML(text string) Position {
	fields := map[string]string{}
	for _, m := range mpcElementRe.FindAllStringSubmatch(text, -1) {
		key := strings.ToLower(m[1])
		if _, ok := fields[key]; !ok {
			fields[key] = strings.TrimSpace(m[2])
		}
	}
	for _, m := range mpcAssignRe.FindAllStringSubmatch(text, -1) {
		key := strings.ToLower(m[1])
		if _, ok := fields[key]; !ok {
			fields[key] = strings.TrimSpace(m[2])
		}
	}
	return mpcPositionFromFields(fields)
}

// ParseMPCStatusJSON mirrors _parse_mpc_status_json with key aliases.
func ParseMPCStatusJSON(payload map[string]any) Position {
	fields := map[string]string{}
	setFrom := func(canonical string, aliases ...string) {
		for _, key := range append([]string{canonical}, aliases...) {
			for k, v := range payload {
				if strings.EqualFold(k, key) {
					fields[canonical] = fmt.Sprint(v)
					return
				}
			}
		}
	}
	setFrom("position", "positionseconds", "timepos", "time-pos")
	setFrom("duration", "durationseconds", "length")
	setFrom("filename", "file", "path")
	setFrom("filedir", "directory", "folder")
	setFrom("state", "status")
	return mpcPositionFromFields(fields)
}

// Status mirrors _default_mpc_status_fetcher (variables.html then status.json).
func (c *MPCClient) Status(ctx context.Context) (Position, error) {
	get := func(url string) ([]byte, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		if err != nil {
			return nil, err
		}
		resp, err := c.httpClient().Do(req)
		if err != nil {
			return nil, err
		}
		defer func() { _ = resp.Body.Close() }()
		if resp.StatusCode != http.StatusOK {
			return nil, fmt.Errorf("mpc http %s: status %d", url, resp.StatusCode)
		}
		return io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	}
	if body, err := get(c.baseURL() + "/variables.html"); err == nil {
		pos := ParseMPCVariablesHTML(string(body))
		if pos.Position != nil || pos.Duration != nil || pos.KeyString != nil {
			return pos, nil
		}
	}
	body, err := get(c.baseURL() + "/status.json")
	if err != nil {
		return Position{}, err
	}
	var payload map[string]any
	if err := json.Unmarshal(body, &payload); err != nil {
		return Position{}, err
	}
	if payload == nil {
		return Position{}, fmt.Errorf("mpc status.json payload is not an object")
	}
	return ParseMPCStatusJSON(payload), nil
}
