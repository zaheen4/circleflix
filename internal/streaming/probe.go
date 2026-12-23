package streaming

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"
)

// TextSubtitleCodecs mirrors TEXT_SUBTITLE_CODECS.
var TextSubtitleCodecs = map[string]bool{
	"subrip": true, "ass": true, "ssa": true, "mov_text": true, "webvtt": true, "text": true,
}

// Stream mirrors one ffprobe stream object.
type Stream struct {
	Index       int64          `json:"index"`
	CodecName   string         `json:"codec_name"`
	CodecType   string         `json:"codec_type"`
	Width       int64          `json:"width"`
	Height      int64          `json:"height"`
	Tags        map[string]any `json:"tags"`
	Disposition map[string]any `json:"disposition"`
}

// ProbeData mirrors the ffprobe JSON subset used by the API.
type ProbeData struct {
	Streams  []Stream       `json:"streams"`
	Format   map[string]any `json:"format"`
	Chapters []Chapter      `json:"chapters"`
	raw      map[string]any
}

// Chapter mirrors one ffprobe chapter entry.
type Chapter struct {
	Index        int64   `json:"index"`
	StartSeconds float64 `json:"start_seconds"`
	EndSeconds   float64 `json:"end_seconds"`
	Title        *string `json:"title"`
}

// Track mirrors _track's output dict. Original/Forced/
// HearingImpaired are additive (omitted when false) so parity
// payloads stay byte-identical for files that don't set them.
type Track struct {
	Index           int64   `json:"index"`
	Codec           string  `json:"codec"`
	Language        *string `json:"language"`
	Title           *string `json:"title"`
	Default         bool    `json:"default"`
	Convertible     *bool   `json:"convertible,omitempty"`
	Original        bool    `json:"original,omitempty"`
	Forced          bool    `json:"forced,omitempty"`
	HearingImpaired bool    `json:"hearing_impaired,omitempty"`
}

// TracksResult mirrors the tracks endpoint payload.
type TracksResult struct {
	Audio      []Track   `json:"audio"`
	Subtitles  []Track   `json:"subtitles"`
	Chapters   []Chapter `json:"chapters,omitempty"`
	VideoCodec *string   `json:"video_codec"`
	Container  *string   `json:"container"`
}

// ProbeCache bounds ffprobe results by (path, mtime_ns, size).
type ProbeCache struct {
	mu    sync.Mutex
	items map[probeKey]*ProbeData
}

type probeKey struct {
	path  string
	mtime int64
	size  int64
}

func NewProbeCache() *ProbeCache {
	return &ProbeCache{items: map[probeKey]*ProbeData{}}
}

var defaultProbeCache = NewProbeCache()

func (c *ProbeCache) get(key probeKey) *ProbeData {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.items[key]
}

func (c *ProbeCache) put(key probeKey, data *ProbeData) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.items) >= 1024 {
		c.items = map[probeKey]*ProbeData{}
	}
	c.items[key] = data
}

// Probe runs ffprobe (mirrors streaming._probe).
func Probe(ctx context.Context, ffprobe *string, path string, cache *ProbeCache) (*ProbeData, error) {
	if ffprobe == nil {
		return nil, httpError(503, "ffprobe is not available on this host")
	}
	info, err := os.Stat(path)
	if err != nil {
		return nil, httpError(404, "Downloaded file not found on disk")
	}
	key := probeKey{path: path, mtime: info.ModTime().UnixNano(), size: info.Size()}
	if cache != nil {
		if hit := cache.get(key); hit != nil {
			return hit, nil
		}
	}
	probeCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(probeCtx, *ffprobe, "-v", "error", "-show_streams", "-show_format", "-show_chapters", "-of", "json", path)
	hideConsoleWindow(cmd)
	out, err := cmd.Output()
	if err != nil {
		return nil, httpError(503, "Could not probe media file")
	}
	var raw map[string]any
	if err := json.Unmarshal(out, &raw); err != nil || raw == nil {
		return nil, httpError(503, "Could not probe media file")
	}
	var data ProbeData
	data.raw = raw
	if streamsRaw, ok := raw["streams"].([]any); ok {
		for _, item := range streamsRaw {
			m, ok := item.(map[string]any)
			if !ok {
				continue
			}
			st := Stream{CodecName: stringVal(m["codec_name"]), CodecType: stringVal(m["codec_type"])}
			if f, ok := m["index"].(float64); ok {
				st.Index = int64(f)
			}
			if f, ok := m["width"].(float64); ok {
				st.Width = int64(f)
			}
			if f, ok := m["height"].(float64); ok {
				st.Height = int64(f)
			}
			if tags, ok := m["tags"].(map[string]any); ok {
				st.Tags = tags
			}
			if disp, ok := m["disposition"].(map[string]any); ok {
				st.Disposition = disp
			}
			data.Streams = append(data.Streams, st)
		}
	}
	if fmtRaw, ok := raw["format"].(map[string]any); ok {
		data.Format = fmtRaw
	}
	data.Chapters = parseChapters(raw)
	if cache != nil {
		cache.put(key, &data)
	}
	return &data, nil
}

// ProbeDefault probes with the process-wide default cache.
func ProbeDefault(ctx context.Context, ffprobe *string, path string) (*ProbeData, error) {
	return Probe(ctx, ffprobe, path, defaultProbeCache)
}

func stringVal(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return ""
}

// parseChapters extracts ffprobe chapters from the raw probe object.
// Index comes from the chapter "id" when present, else the array
// position. Malformed entries (unparseable times) are skipped. The
// result is always non-nil (empty when absent or not an array).
func parseChapters(raw map[string]any) []Chapter {
	chapters := []Chapter{}
	items, ok := raw["chapters"].([]any)
	if !ok {
		return chapters
	}
	for i, item := range items {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		start, err1 := chapterTime(m["start_time"])
		end, err2 := chapterTime(m["end_time"])
		if err1 != nil || err2 != nil {
			continue
		}
		idx := int64(i)
		if f, ok := m["id"].(float64); ok {
			idx = int64(f)
		}
		var title *string
		if tags, ok := m["tags"].(map[string]any); ok {
			if v := stringVal(tags["title"]); v != "" {
				title = &v
			}
		}
		chapters = append(chapters, Chapter{
			Index: idx, StartSeconds: start, EndSeconds: end, Title: title,
		})
	}
	return chapters
}

func chapterTime(v any) (float64, error) {
	switch t := v.(type) {
	case string:
		return strconv.ParseFloat(strings.TrimSpace(t), 64)
	case float64:
		return t, nil
	default:
		return 0, fmt.Errorf("chapter time %T is not numeric", v)
	}
}

// dispositionFlag reads one ffprobe disposition flag (bool or 0/1).
func dispositionFlag(st Stream, key string) bool {
	if st.Disposition == nil {
		return false
	}
	if b, ok := st.Disposition[key].(bool); ok {
		return b
	}
	if n, ok := st.Disposition[key].(float64); ok && n != 0 {
		return true
	}
	return false
}

func (p *ProbeData) track(st Stream, subtitle bool) Track {
	var language, title *string
	if st.Tags != nil {
		if v := stringVal(st.Tags["language"]); v != "" {
			language = &v
		}
		if v := stringVal(st.Tags["title"]); v != "" {
			title = &v
		}
	}
	track := Track{
		Index: st.Index, Codec: st.CodecName, Language: language,
		Title: title, Default: dispositionFlag(st, "default"),
		Original:        dispositionFlag(st, "original"),
		Forced:          dispositionFlag(st, "forced"),
		HearingImpaired: dispositionFlag(st, "hearing_impaired"),
	}
	if subtitle {
		conv := TextSubtitleCodecs[strings.ToLower(st.CodecName)]
		track.Convertible = &conv
	}
	return track
}

// Tracks builds the endpoint payload (audio/subtitle lists + codecs).
func (p *ProbeData) Tracks() TracksResult {
	out := TracksResult{Audio: []Track{}, Subtitles: []Track{}}
	// Chapters are omit-when-empty on the wire (Python parity:
	// chapter-less files omit the key entirely).
	if len(p.Chapters) > 0 {
		out.Chapters = append([]Chapter{}, p.Chapters...)
	}
	for _, st := range p.Streams {
		switch st.CodecType {
		case "audio":
			out.Audio = append(out.Audio, p.track(st, false))
		case "subtitle":
			out.Subtitles = append(out.Subtitles, p.track(st, true))
		}
	}
	out.VideoCodec = p.VideoCodec()
	out.Container = p.Container()
	return out
}

// VideoCodec mirrors _video_codec: the first video stream's codec,
// empty codec_name reads as null (no fallthrough to later streams).
func (p *ProbeData) VideoCodec() *string {
	for _, st := range p.Streams {
		if st.CodecType == "video" {
			if st.CodecName == "" {
				return nil
			}
			return &st.CodecName
		}
	}
	return nil
}

func (p *ProbeData) formatTokens() []string {
	name := stringVal(p.Format["format_name"])
	tokens := []string{}
	for _, tok := range strings.Split(name, ",") {
		if t := strings.TrimSpace(tok); t != "" {
			tokens = append(tokens, t)
		}
	}
	return tokens
}

// Container mirrors _container.
func (p *ProbeData) Container() *string {
	tokens := p.formatTokens()
	for _, want := range []struct{ token, out string }{{"mp4", "mp4"}, {"matroska", "mkv"}} {
		for _, tok := range tokens {
			if tok == want.token {
				s := want.out
				return &s
			}
		}
	}
	if len(tokens) > 0 {
		return &tokens[0]
	}
	return nil
}

// IsBrowserNative mirrors _is_browser_native.
func (p *ProbeData) IsBrowserNative() bool {
	hasMP4 := false
	for _, tok := range p.formatTokens() {
		if tok == "mp4" {
			hasMP4 = true
		}
	}
	if !hasMP4 {
		return false
	}
	vc := p.VideoCodec()
	if vc == nil || *vc != "h264" {
		return false
	}
	for _, st := range p.Streams {
		if st.CodecType == "audio" && st.CodecName != "aac" {
			return false
		}
	}
	return true
}

// PickAudio mirrors _pick_audio; nil index selects default/first audio.
func (p *ProbeData) PickAudio(audioIndex *int64) (*Stream, error) {
	var audios []Stream
	for _, st := range p.Streams {
		if st.CodecType == "audio" {
			audios = append(audios, st)
		}
	}
	if audioIndex != nil {
		for i := range audios {
			if audios[i].Index == *audioIndex {
				return &audios[i], nil
			}
		}
		return nil, httpError(422, fmt.Sprintf("Audio track %d not found", *audioIndex))
	}
	for i := range audios {
		if audios[i].Disposition != nil {
			if b, ok := audios[i].Disposition["default"].(bool); ok && b {
				return &audios[i], nil
			}
			if n, ok := audios[i].Disposition["default"].(float64); ok && n != 0 {
				return &audios[i], nil
			}
		}
	}
	if len(audios) > 0 {
		return &audios[0], nil
	}
	return nil, nil
}

// DurationSeconds reads format.duration.
func (p *ProbeData) DurationSeconds() float64 {
	if p.Format == nil {
		return 0
	}
	switch v := p.Format["duration"].(type) {
	case float64:
		return v
	case string:
		f, _ := parseFloatLoose(v)
		return f
	default:
		return 0
	}
}

func parseFloatLoose(s string) (float64, error) {
	var f float64
	_, err := fmt.Sscanf(strings.TrimSpace(s), "%g", &f)
	return f, err
}
