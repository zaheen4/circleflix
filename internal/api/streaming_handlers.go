package api

import (
	"context"
	"errors"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/zaheen4/circleflix/internal/db/sqlc"
	"github.com/zaheen4/circleflix/internal/streaming"
)

// TracksOut mirrors the tracks endpoint payload.
type TracksOut = streaming.TracksResult

type tracksOutput struct {
	Body TracksOut
}

func streamingErr(s *Server, err error, what string) error {
	var herr *streaming.Error
	if errors.As(err, &herr) {
		return httpErr(herr.Status, herr.Detail)
	}
	return internalErr(s, what, err)
}

func (s *Server) probeForEpisode(ctx context.Context, ep sqlc.Episode) (*streaming.ProbeData, string, error) {
	path, err := s.resolveEpisodeFile(ctx, ep)
	if err != nil {
		return nil, "", err
	}
	probe, err := streaming.ProbeDefault(ctx, s.deps.StreamCache.FFprobe(), path)
	if err != nil {
		return nil, "", streamingErr(s, err, "probe media")
	}
	return probe, path, nil
}

func registerStreamingTracks(api huma.API, s *Server) {
	huma.Register(api, huma.Operation{
		OperationID: "get_episode_tracks_api_playback__episode_id__tracks_get",
		Method:      http.MethodGet,
		Path:        "/api/playback/{episode_id}/tracks",
		Summary:     "Get Episode Tracks",
		Tags:        []string{"playback-streaming"},
		Middlewares: huma.Middlewares{remoteAddrMiddleware},
	}, func(ctx context.Context, in *episodeIDInput) (*tracksOutput, error) {
		if err := s.openGuards(remoteAddrFromCtx(ctx)); err != nil {
			return nil, err
		}
		ep, err := s.getEpisodeOr404(ctx, in.EpisodeID)
		if err != nil {
			return nil, err
		}
		probe, _, err := s.probeForEpisode(ctx, ep)
		if err != nil {
			return nil, err
		}
		if !probe.IsBrowserNative() && s.deps.StreamCache.FFmpeg() == nil {
			return nil, httpErr(http.StatusServiceUnavailable, "ffmpeg is not available on this host")
		}
		return &tracksOutput{Body: probe.Tracks()}, nil
	})
}

// registerStreamingRoutes registers tracks (Huma) plus the hand-rolled
// streaming routes (binary/range/prepare lifecycle) on the stdlib mux.
func registerStreamingRoutes(mux *http.ServeMux, s *Server) {
	mux.HandleFunc("/api/playback/{episode_id}/stream.mp4", s.streamFileHandler)
	mux.HandleFunc("/api/playback/{episode_id}/prepare", s.prepareHandler)
	mux.HandleFunc("/api/playback/{episode_id}/prepare-status", s.prepareStatusHandler)
	mux.HandleFunc("/api/playback/{episode_id}/hls/index.m3u8", s.hlsPlaylistHandler)
	mux.HandleFunc("/api/playback/{episode_id}/hls/{file}", s.hlsSegmentHandler)
	mux.HandleFunc("/api/playback/{episode_id}/storyboard.vtt", s.storyboardHandler)
	mux.HandleFunc("/api/playback/{episode_id}/trickplay/{file}", s.trickplayFileHandler)
	mux.HandleFunc("/api/playback/{episode_id}/frame", s.frameHandler)
	mux.HandleFunc("/api/playback/{episode_id}/subtitles/{track_index}", s.subtitleHandler)
}

func (s *Server) writeStreamingError(w http.ResponseWriter, err error) {
	var herr *streaming.Error
	if errors.As(err, &herr) {
		writeJSON(w, herr.Status, notFoundBody{Detail: herr.Detail})
		return
	}
	var derr *detailError
	if errors.As(err, &derr) {
		writeJSON(w, derr.status, notFoundBody{Detail: derr.Detail})
		return
	}
	writeJSON(w, http.StatusInternalServerError, notFoundBody{Detail: "Internal Server Error"})
}

// parseAudioQuery extracts the optional ?audio= stream index.
func parseAudioQuery(r *http.Request) (*int64, error) {
	raw := r.URL.Query().Get("audio")
	if raw == "" {
		if _, present := r.URL.Query()["audio"]; !present {
			return nil, nil
		}
		return nil, httpErr(http.StatusUnprocessableEntity, "Invalid audio track index")
	}
	n, err := strconv.ParseInt(raw, 10, 64)
	if err != nil {
		return nil, httpErr(http.StatusUnprocessableEntity, "Invalid audio track index")
	}
	return &n, nil
}

// parseStartQuery validates the legacy ?start= seek offset for
// backwards compatibility: the VOD timeline is absolute and the
// value is ignored, but present-but-empty, unparseable, or
// negative still 422s as before. Callers on non-HLS (mp4) paths
// simply do not call this.
func parseStartQuery(r *http.Request) error {
	raw := r.URL.Query().Get("start")
	if raw == "" {
		if _, present := r.URL.Query()["start"]; !present {
			return nil
		}
		return httpErr(http.StatusUnprocessableEntity, "Invalid start offset")
	}
	n, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || n < 0 {
		return httpErr(http.StatusUnprocessableEntity, "Invalid start offset")
	}
	return nil
}

// HLS serving is single-audio per session (the session's audio is
// chosen at prepare time from the query): an audio switch is a
// prepare cycle at the current position (Jellyfin/Plex session
// model), not an in-place rendition track change.

// parseFrameAtQuery extracts the required ?at= frame timestamp in
// seconds (float). Absent, present-but-empty, unparseable, NaN/Inf,
// or negative is a 422, mirroring parseStartQuery conventions.
func parseFrameAtQuery(r *http.Request) (float64, error) {
	raw := r.URL.Query().Get("at")
	if raw == "" {
		return 0, httpErr(http.StatusUnprocessableEntity, "Invalid frame timestamp")
	}
	n, err := strconv.ParseFloat(raw, 64)
	if err != nil || n < 0 || math.IsNaN(n) || math.IsInf(n, 0) {
		return 0, httpErr(http.StatusUnprocessableEntity, "Invalid frame timestamp")
	}
	return n, nil
}

func (s *Server) streamFileHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		notFoundStdlib(w, r)
		return
	}
	if err := s.openGuards(r.RemoteAddr); err != nil {
		s.writeStreamingError(w, err)
		return
	}
	epID, err := strconv.ParseInt(r.PathValue("episode_id"), 10, 64)
	if err != nil {
		s.writeStreamingError(w, errUnprocessable("Invalid episode id"))
		return
	}
	ep, err := s.getEpisodeOr404(r.Context(), epID)
	if err != nil {
		s.writeStreamingError(w, err)
		return
	}
	audioQuery, err := parseAudioQuery(r)
	if err != nil {
		s.writeStreamingError(w, err)
		return
	}
	path, err := s.resolveEpisodeFile(r.Context(), ep)
	if err != nil {
		s.writeStreamingError(w, err)
		return
	}
	probe, err := streaming.ProbeDefault(r.Context(), s.deps.StreamCache.FFprobe(), path)
	if err != nil {
		s.writeStreamingError(w, err)
		return
	}
	audioStream, err := probe.PickAudio(audioQuery)
	if err != nil {
		s.writeStreamingError(w, err)
		return
	}
	var audioIndex *int64
	if audioStream != nil {
		audioIndex = &audioStream.Index
	}
	defaultStream, _ := probe.PickAudio(nil)
	var defaultIndex *int64
	if defaultStream != nil {
		defaultIndex = &defaultStream.Index
	}
	isDefaultSelection := audioQuery == nil || (audioIndex != nil && defaultIndex != nil && *audioIndex == *defaultIndex) ||
		(audioIndex == nil && defaultIndex == nil)
	if probe.IsBrowserNative() && isDefaultSelection {
		serveFileRange(w, r, path, "video/mp4")
		return
	}
	ffmpeg := s.deps.StreamCache.FFmpeg()
	if ffmpeg == nil {
		s.writeStreamingError(w, httpErr(http.StatusServiceUnavailable, "ffmpeg is not available on this host"))
		return
	}
	final, err := s.deps.StreamCache.EnsureRemux(r.Context(), ep.ID, audioIndex, path, *ffmpeg, nil)
	if err != nil {
		s.writeStreamingError(w, err)
		return
	}
	// Hold the serve reference until the send completes (finally-equivalent).
	s.deps.StreamCache.MarkActive(baseName(final))
	defer s.deps.StreamCache.UnmarkActive(baseName(final))
	// Renew the post-serve lease so cap/expiry sweeps treat the
	// played file as recently used between range requests.
	streaming.TouchFile(final)
	serveFileRange(w, r, final, "video/mp4")
}

func baseName(p string) string {
	if idx := strings.LastIndex(p, "/"); idx >= 0 {
		return p[idx+1:]
	}
	return p
}

// serveFileRange serves a file with Range support (206) via ServeContent.
func serveFileRange(w http.ResponseWriter, r *http.Request, path, contentType string) {
	f, err := os.Open(path)
	if err != nil {
		writeJSON(w, http.StatusNotFound, notFoundBody{Detail: "Downloaded file not found on disk"})
		return
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, notFoundBody{Detail: "Internal Server Error"})
		return
	}
	w.Header().Set("Content-Type", contentType)
	http.ServeContent(w, r, filepathBase(path), info.ModTime(), f)
}

func filepathBase(p string) string {
	if idx := strings.LastIndex(p, "/"); idx >= 0 {
		return p[idx+1:]
	}
	return p
}

func (s *Server) prepareHandler(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodPost:
		s.preparePostHandler(w, r)
	case http.MethodDelete:
		s.prepareDeleteHandler(w, r)
	default:
		notFoundStdlib(w, r)
	}
}

func (s *Server) preparePostHandler(w http.ResponseWriter, r *http.Request) {
	if err := s.openGuards(r.RemoteAddr); err != nil {
		s.writeStreamingError(w, err)
		return
	}
	epID, err := strconv.ParseInt(r.PathValue("episode_id"), 10, 64)
	if err != nil {
		s.writeStreamingError(w, errUnprocessable("Invalid episode id"))
		return
	}
	ep, err := s.getEpisodeOr404(r.Context(), epID)
	if err != nil {
		s.writeStreamingError(w, err)
		return
	}
	audioQuery, err := parseAudioQuery(r)
	if err != nil {
		s.writeStreamingError(w, err)
		return
	}
	if r.URL.Query().Get("format") == "hls" {
		if err := parseStartQuery(r); err != nil {
			s.writeStreamingError(w, err)
			return
		}
	}
	path, err := s.resolveEpisodeFile(r.Context(), ep)
	if err != nil {
		s.writeStreamingError(w, err)
		return
	}
	probe, err := streaming.ProbeDefault(r.Context(), s.deps.StreamCache.FFprobe(), path)
	if err != nil {
		s.writeStreamingError(w, err)
		return
	}
	audioStream, err := probe.PickAudio(audioQuery)
	if err != nil {
		s.writeStreamingError(w, err)
		return
	}
	var audioIndex *int64
	if audioStream != nil {
		audioIndex = &audioStream.Index
	}
	if r.URL.Query().Get("format") == "hls" {
		ffmpeg := s.deps.StreamCache.FFmpeg()
		if ffmpeg == nil {
			s.writeStreamingError(w, httpErr(http.StatusServiceUnavailable, "ffmpeg is not available on this host"))
			return
		}
		name, err := s.deps.StreamCache.StartVODPrepare(ep.ID, audioIndex, path, *ffmpeg, probe.DurationSeconds())
		if err != nil {
			s.writeStreamingError(w, err)
			return
		}
		st := s.deps.StreamCache.StatusForName(name)
		writeJSON(w, http.StatusOK, prepareStatusJSON(st, false))
		return
	}
	defaultStream, _ := probe.PickAudio(nil)
	var defaultIndex *int64
	if defaultStream != nil {
		defaultIndex = &defaultStream.Index
	}
	isDefaultSelection := audioQuery == nil || (audioIndex != nil && defaultIndex != nil && *audioIndex == *defaultIndex) ||
		(audioIndex == nil && defaultIndex == nil)
	if probe.IsBrowserNative() && isDefaultSelection {
		info, err := os.Stat(path)
		if err != nil {
			s.writeStreamingError(w, httpErr(http.StatusNotFound, "Downloaded file not found on disk"))
			return
		}
		name := streaming.CacheName(ep.ID, audioIndex, info.ModTime().UnixNano(), info.Size())
		s.deps.StreamCache.NoteNativeDone(ep.ID, name)
		native := true
		writeJSON(w, http.StatusOK, map[string]any{
			"state": "done", "percent": 100.0, "eta_seconds": 0, "error": nil, "native": native,
		})
		return
	}
	ffmpeg := s.deps.StreamCache.FFmpeg()
	if ffmpeg == nil {
		s.writeStreamingError(w, httpErr(http.StatusServiceUnavailable, "ffmpeg is not available on this host"))
		return
	}
	name, err := s.deps.StreamCache.StartPrepare(ep.ID, audioIndex, path, *ffmpeg, probe.DurationSeconds())
	if err != nil {
		s.writeStreamingError(w, err)
		return
	}
	st := s.deps.StreamCache.StatusForName(name)
	writeJSON(w, http.StatusOK, prepareStatusJSON(st, false))
}

func prepareStatusJSON(st streaming.PrepareState, native bool) map[string]any {
	out := map[string]any{
		"state": st.State, "percent": st.Percent, "eta_seconds": st.ETASeconds, "error": st.Error, "start_pts": st.StartPTS,
		"native": native,
	}
	return out
}

func (s *Server) prepareStatusHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		notFoundStdlib(w, r)
		return
	}
	if err := s.openGuards(r.RemoteAddr); err != nil {
		s.writeStreamingError(w, err)
		return
	}
	epID, err := strconv.ParseInt(r.PathValue("episode_id"), 10, 64)
	if err != nil {
		s.writeStreamingError(w, errUnprocessable("Invalid episode id"))
		return
	}
	ep, err := s.getEpisodeOr404(r.Context(), epID)
	if err != nil {
		s.writeStreamingError(w, err)
		return
	}
	audioQuery, err := parseAudioQuery(r)
	if err != nil {
		s.writeStreamingError(w, err)
		return
	}
	path, err := s.resolveEpisodeFile(r.Context(), ep)
	if err != nil {
		s.writeStreamingError(w, err)
		return
	}
	probe, err := streaming.ProbeDefault(r.Context(), s.deps.StreamCache.FFprobe(), path)
	if err != nil {
		s.writeStreamingError(w, err)
		return
	}
	audioStream, err := probe.PickAudio(audioQuery)
	if err != nil {
		s.writeStreamingError(w, err)
		return
	}
	var audioIndex *int64
	if audioStream != nil {
		audioIndex = &audioStream.Index
	}
	if r.URL.Query().Get("format") == "hls" {
		if err := parseStartQuery(r); err != nil {
			s.writeStreamingError(w, err)
			return
		}
	}
	defaultStream, _ := probe.PickAudio(nil)
	var defaultIndex *int64
	if defaultStream != nil {
		defaultIndex = &defaultStream.Index
	}
	isDefaultSelection := audioQuery == nil || (audioIndex != nil && defaultIndex != nil && *audioIndex == *defaultIndex) ||
		(audioIndex == nil && defaultIndex == nil)
	info, err := os.Stat(path)
	if err != nil {
		s.writeStreamingError(w, httpErr(http.StatusNotFound, "Downloaded file not found on disk"))
		return
	}
	name := streaming.CacheName(ep.ID, audioIndex, info.ModTime().UnixNano(), info.Size())
	if r.URL.Query().Get("format") == "hls" {
		hlsName := streaming.HLSName(ep.ID, audioIndex, info.ModTime().UnixNano(), info.Size())
		// Sessions are in-memory: after a restart, register this
		// one lazily so status reflects the on-disk cache instead
		// of reporting idle forever. Best-effort (ffmpeg may be
		// absent; status then stays idle).
		if ffmpeg := s.deps.StreamCache.FFmpeg(); ffmpeg != nil {
			_, _ = s.deps.StreamCache.StartVODPrepare(ep.ID, audioIndex, path, *ffmpeg, probe.DurationSeconds())
		}
		st := s.deps.StreamCache.StatusForName(hlsName)
		writeJSON(w, http.StatusOK, map[string]any{
			"state": st.State, "percent": st.Percent, "eta_seconds": st.ETASeconds, "error": st.Error, "start_pts": st.StartPTS,
		})
		return
	}
	st := s.deps.StreamCache.StatusForName(name)
	if st.State == "idle" && probe.IsBrowserNative() && isDefaultSelection {
		s.deps.StreamCache.NoteNativeDone(ep.ID, name)
		writeJSON(w, http.StatusOK, map[string]any{
			"state": "done", "percent": 100.0, "eta_seconds": 0, "error": nil,
		})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"state": st.State, "percent": st.Percent, "eta_seconds": st.ETASeconds, "error": st.Error, "start_pts": st.StartPTS,
	})
}

func (s *Server) prepareDeleteHandler(w http.ResponseWriter, r *http.Request) {
	if err := s.openGuards(r.RemoteAddr); err != nil {
		s.writeStreamingError(w, err)
		return
	}
	epID, err := strconv.ParseInt(r.PathValue("episode_id"), 10, 64)
	if err != nil {
		s.writeStreamingError(w, errUnprocessable("Invalid episode id"))
		return
	}
	ep, err := s.getEpisodeOr404(r.Context(), epID)
	if err != nil {
		s.writeStreamingError(w, err)
		return
	}
	audioQuery, err := parseAudioQuery(r)
	if err != nil {
		s.writeStreamingError(w, err)
		return
	}
	path, err := s.resolveEpisodeFile(r.Context(), ep)
	if err != nil {
		s.writeStreamingError(w, err)
		return
	}
	probe, err := streaming.ProbeDefault(r.Context(), s.deps.StreamCache.FFprobe(), path)
	if err != nil {
		s.writeStreamingError(w, err)
		return
	}
	audioStream, err := probe.PickAudio(audioQuery)
	if err != nil {
		s.writeStreamingError(w, err)
		return
	}
	var audioIndex *int64
	if audioStream != nil {
		audioIndex = &audioStream.Index
	}
	if r.URL.Query().Get("format") == "hls" {
		if err := parseStartQuery(r); err != nil {
			s.writeStreamingError(w, err)
			return
		}
	}
	info, err := os.Stat(path)
	if err != nil {
		s.writeStreamingError(w, httpErr(http.StatusNotFound, "Downloaded file not found on disk"))
		return
	}
	name := streaming.CacheName(ep.ID, audioIndex, info.ModTime().UnixNano(), info.Size())
	if r.URL.Query().Get("format") == "hls" {
		hlsName := streaming.HLSName(ep.ID, audioIndex, info.ModTime().UnixNano(), info.Size())
		st := s.deps.StreamCache.CancelVODPrepare(r.Context(), hlsName)
		writeJSON(w, http.StatusOK, map[string]any{
			"state": st.State, "percent": st.Percent, "eta_seconds": st.ETASeconds, "error": st.Error, "start_pts": st.StartPTS,
		})
		return
	}
	st := s.deps.StreamCache.CancelPrepareName(r.Context(), name)
	writeJSON(w, http.StatusOK, map[string]any{
		"state": st.State, "percent": st.Percent, "eta_seconds": st.ETASeconds, "error": st.Error, "start_pts": st.StartPTS,
	})
}

// resolveHLSSource resolves episode -> downloaded file -> probe ->
// audio selection for the HLS endpoints (same resolution order as the
// prepare handlers).
func (s *Server) resolveHLSSource(r *http.Request, epID int64) (sqlc.Episode, string, *int64, *streaming.ProbeData, error) {
	ep, err := s.getEpisodeOr404(r.Context(), epID)
	if err != nil {
		return sqlc.Episode{}, "", nil, nil, err
	}
	audioQuery, err := parseAudioQuery(r)
	if err != nil {
		return sqlc.Episode{}, "", nil, nil, err
	}
	path, err := s.resolveEpisodeFile(r.Context(), ep)
	if err != nil {
		return sqlc.Episode{}, "", nil, nil, err
	}
	probe, err := streaming.ProbeDefault(r.Context(), s.deps.StreamCache.FFprobe(), path)
	if err != nil {
		return sqlc.Episode{}, "", nil, nil, err
	}
	audioStream, err := probe.PickAudio(audioQuery)
	if err != nil {
		return sqlc.Episode{}, "", nil, nil, err
	}
	var audioIndex *int64
	if audioStream != nil {
		audioIndex = &audioStream.Index
	}
	return ep, path, audioIndex, probe, nil
}

// hlsPlaylistHandler serves the server-generated full-timeline VOD
// playlist (registering the session when needed): 502 when the
// session has errored.
func (s *Server) hlsPlaylistHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		notFoundStdlib(w, r)
		return
	}
	if err := s.openGuards(r.RemoteAddr); err != nil {
		s.writeStreamingError(w, err)
		return
	}
	epID, err := strconv.ParseInt(r.PathValue("episode_id"), 10, 64)
	if err != nil {
		s.writeStreamingError(w, errUnprocessable("Invalid episode id"))
		return
	}
	if err := parseStartQuery(r); err != nil {
		s.writeStreamingError(w, err)
		return
	}
	ep, path, audioIndex, probe, err := s.resolveHLSSource(r, epID)
	if err != nil {
		s.writeStreamingError(w, err)
		return
	}
	ffmpeg := s.deps.StreamCache.FFmpeg()
	if ffmpeg == nil {
		s.writeStreamingError(w, httpErr(http.StatusServiceUnavailable, "ffmpeg is not available on this host"))
		return
	}
	_, data, verr := s.deps.StreamCache.VODPlaylist(ep.ID, audioIndex, path, *ffmpeg, probe.DurationSeconds())
	if verr != nil {
		s.writeStreamingError(w, verr)
		return
	}
	// hls.js resolves segment URIs relative to the playlist URL
	// without its query; carry the effective audio on every URI.
	// The default audio needs no ?audio= (segment requests without
	// it resolve to the same default session), so pass nil for it.
	rewriteAudio := audioIndex
	if audioIndex != nil {
		if def, _ := probe.PickAudio(nil); def != nil && def.Index == *audioIndex {
			rewriteAudio = nil
		}
	}
	data = streaming.RewriteHLSPlaylist(data, rewriteAudio)
	w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	if r.Method == http.MethodGet {
		_, _ = w.Write(data)
	}
}

// validHLSSegmentFile reports whether file is exactly a
// per-segment init-seg<digits>.mp4 or a seg-<digits>.m4s media
// segment (basename only, bounded digit run).
func validHLSSegmentFile(file string) bool {
	// Digit runs are length-capped so absurd indexes 404 here
	// instead of overflowing parsers downstream into 503 loops.
	digitsIn := func(s string) bool {
		if s == "" || len(s) > 9 {
			return false
		}
		for _, c := range s {
			if c < '0' || c > '9' {
				return false
			}
		}
		return true
	}
	if strings.HasPrefix(file, "init-seg") && strings.HasSuffix(file, ".mp4") {
		return digitsIn(file[len("init-seg") : len(file)-len(".mp4")])
	}
	if !strings.HasPrefix(file, "seg-") || !strings.HasSuffix(file, ".m4s") {
		return false
	}
	return digitsIn(file[len("seg-") : len(file)-len(".m4s")])
}

// hlsSegmentHandler serves one immutable init/media segment by
// name (encoding it on demand when missing). Names outside the
// validated shapes, and segments beyond the timeline, are 404;
// segment names never change once written, hence the immutable
// cache header.
func (s *Server) hlsSegmentHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		notFoundStdlib(w, r)
		return
	}
	if err := s.openGuards(r.RemoteAddr); err != nil {
		s.writeStreamingError(w, err)
		return
	}
	epID, err := strconv.ParseInt(r.PathValue("episode_id"), 10, 64)
	if err != nil {
		s.writeStreamingError(w, errUnprocessable("Invalid episode id"))
		return
	}
	if err := parseStartQuery(r); err != nil {
		s.writeStreamingError(w, err)
		return
	}
	file := r.PathValue("file")
	if !validHLSSegmentFile(file) {
		writeJSON(w, http.StatusNotFound, notFoundBody{Detail: "HLS segment not found"})
		return
	}
	ep, path, audioIndex, probe, err := s.resolveHLSSource(r, epID)
	if err != nil {
		s.writeStreamingError(w, err)
		return
	}
	s.vodSegmentServe(w, r, ep.ID, path, audioIndex, probe.DurationSeconds(), file)
}

// vodSegmentServe serves one VOD segment/init file: a missing
// segment is encoded on demand (bounded wait), then
// 503+Retry-After for hls.js to retry.
func (s *Server) vodSegmentServe(w http.ResponseWriter, r *http.Request, epID int64, path string, audioIndex *int64, durationSeconds float64, file string) {
	// Which segment must be encoded for this request: the segment
	// itself, or the range start for a per-segment init file.
	ensureIdx := -1
	if strings.HasPrefix(file, "seg-") {
		digits := strings.TrimSuffix(strings.TrimPrefix(file, "seg-"), ".m4s")
		if n, perr := strconv.Atoi(digits); perr == nil {
			ensureIdx = n
		}
	} else if strings.HasPrefix(file, "init-seg") {
		digits := strings.TrimSuffix(strings.TrimPrefix(file, "init-seg"), ".mp4")
		if n, perr := strconv.Atoi(digits); perr == nil {
			ensureIdx = n
		}
	}
	serveIdx := ensureIdx
	name, dir, err := s.deps.StreamCache.VODLayout(epID, audioIndex, path)
	if err != nil {
		s.writeStreamingError(w, err)
		return
	}
	filePath := filepath.Join(dir, file)
	// Ready-gated serving: only verified-ready segments are
	// served (with the year-long immutable header); anything
	// else goes through bounded ensure-encode and then
	// 503+Retry-After. Within a live session, cached-ready
	// segments serve without ffmpeg present at all; after a
	// restart the session is lazily registered (grid only
	// needs ffprobe) so verified cache hits still serve.
	ready := ensureIdx < 0 || s.deps.StreamCache.VODSegmentReady(name, ensureIdx)
	if !ready && ensureIdx >= 0 {
		if _, rerr := s.deps.StreamCache.StartVODPrepare(epID, audioIndex, path, "", durationSeconds); rerr == nil {
			ready = s.deps.StreamCache.VODSegmentReady(name, ensureIdx)
		}
	}
	if !ready {
		// Beyond the timeline: 404 (session may not exist yet;
		// EnsureVODSegment registers it and computes the grid).
		ffmpeg := s.deps.StreamCache.FFmpeg()
		if ffmpeg == nil {
			s.writeStreamingError(w, httpErr(http.StatusServiceUnavailable, "ffmpeg is not available on this host"))
			return
		}
		readyNow, cerr := s.deps.StreamCache.EnsureVODSegment(epID, audioIndex, path, *ffmpeg, durationSeconds, ensureIdx, vodEnsureBudget)
		if cerr != nil {
			s.writeStreamingError(w, cerr)
			return
		}
		if n := s.deps.StreamCache.VODGridLen(name); n > 0 && ensureIdx >= n {
			writeJSON(w, http.StatusNotFound, notFoundBody{Detail: "HLS segment not found"})
			return
		}
		if !readyNow {
			w.Header().Set("Cache-Control", "no-store")
			w.Header().Set("Retry-After", "1")
			w.Header().Set("X-CircleFlix-HLS-Not-Ready", "1")
			writeJSON(w, http.StatusServiceUnavailable, notFoundBody{Detail: "HLS segment not encoded yet"})
			return
		}
	}
	f, err := os.Open(filePath)
	if err != nil {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Retry-After", "1")
		w.Header().Set("X-CircleFlix-HLS-Not-Ready", "1")
		writeJSON(w, http.StatusServiceUnavailable, notFoundBody{Detail: "HLS segment not encoded yet"})
		return
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, notFoundBody{Detail: "Internal Server Error"})
		return
	}
	s.deps.StreamCache.MarkActive(name)
	defer s.deps.StreamCache.UnmarkActive(name)
	streaming.TouchFile(filePath)
	if serveIdx >= 0 {
		s.deps.StreamCache.VODNoteServed(name, serveIdx)
	}
	w.Header().Set("Content-Type", "video/mp4")
	w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	http.ServeContent(w, r, file, info.ModTime(), f)
}

// vodEnsureBudget bounds how long a segment request waits for
// on-demand encoding before 503+Retry-After.
const vodEnsureBudget = 12 * time.Second

// storyboardHandler ensures trickplay generation is running and
// serves storyboard.vtt verbatim once generation has completed
// (written atomically by the manager). Before that it 503s; on low
// battery it 503s without starting generation unless a storyboard
// already exists.
func (s *Server) storyboardHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		notFoundStdlib(w, r)
		return
	}
	if err := s.openGuards(r.RemoteAddr); err != nil {
		s.writeStreamingError(w, err)
		return
	}
	epID, err := strconv.ParseInt(r.PathValue("episode_id"), 10, 64)
	if err != nil {
		s.writeStreamingError(w, errUnprocessable("Invalid episode id"))
		return
	}
	ep, path, _, probe, err := s.resolveHLSSource(r, epID)
	if err != nil {
		s.writeStreamingError(w, err)
		return
	}
	_, dir, err := s.deps.StreamCache.TrickplayLayout(ep.ID, path)
	if err != nil {
		s.writeStreamingError(w, err)
		return
	}
	storyboardPath := filepath.Join(dir, "storyboard.vtt")
	serveStoryboard := func() bool {
		data, err := os.ReadFile(storyboardPath)
		if err != nil {
			return false
		}
		w.Header().Set("Content-Type", "text/vtt")
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusOK)
		if r.Method == http.MethodGet {
			_, _ = w.Write(data)
		}
		return true
	}
	if serveStoryboard() {
		return
	}
	if s.batteryLowNow() {
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusServiceUnavailable, notFoundBody{Detail: "Storyboard not ready yet"})
		return
	}
	ffmpeg := s.deps.StreamCache.FFmpeg()
	if ffmpeg == nil {
		s.writeStreamingError(w, httpErr(http.StatusServiceUnavailable, "ffmpeg is not available on this host"))
		return
	}
	ffprobePath := ""
	if fp := s.deps.StreamCache.FFprobe(); fp != nil {
		ffprobePath = *fp
	}
	videoW, videoH := 0, 0
	for _, st := range probe.Streams {
		if st.CodecType == "video" {
			videoW, videoH = int(st.Width), int(st.Height)
			break
		}
	}
	if _, err := s.deps.StreamCache.EnsureTrickplay(ep.ID, path, *ffmpeg, ffprobePath, probe.DurationSeconds(), videoW, videoH); err != nil {
		s.writeStreamingError(w, err)
		return
	}
	// Generation may have finished synchronously-fast (tiny files,
	// fakes); otherwise the client retries at the live edge.
	if serveStoryboard() {
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusServiceUnavailable, notFoundBody{Detail: "Storyboard not ready yet"})
}

// validTrickplayFile reports whether file is exactly a sprite name
// of the shape sprite-NNN.jpg (3 digits, ffmpeg %03d output).
func validTrickplayFile(file string) bool {
	if !strings.HasPrefix(file, "sprite-") || !strings.HasSuffix(file, ".jpg") {
		return false
	}
	digits := file[len("sprite-") : len(file)-len(".jpg")]
	if len(digits) != 3 {
		return false
	}
	for _, c := range digits {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

// trickplayFileHandler serves one immutable sprite tile sheet. It
// does not start generation; missing sprites are 404.
func (s *Server) trickplayFileHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		notFoundStdlib(w, r)
		return
	}
	if err := s.openGuards(r.RemoteAddr); err != nil {
		s.writeStreamingError(w, err)
		return
	}
	epID, err := strconv.ParseInt(r.PathValue("episode_id"), 10, 64)
	if err != nil {
		s.writeStreamingError(w, errUnprocessable("Invalid episode id"))
		return
	}
	file := r.PathValue("file")
	if !validTrickplayFile(file) {
		writeJSON(w, http.StatusNotFound, notFoundBody{Detail: "Trickplay sprite not found"})
		return
	}
	ep, path, _, _, err := s.resolveHLSSource(r, epID)
	if err != nil {
		s.writeStreamingError(w, err)
		return
	}
	name, dir, err := s.deps.StreamCache.TrickplayLayout(ep.ID, path)
	if err != nil {
		s.writeStreamingError(w, err)
		return
	}
	f, err := os.Open(filepath.Join(dir, file))
	if err != nil {
		writeJSON(w, http.StatusNotFound, notFoundBody{Detail: "Trickplay sprite not found"})
		return
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, notFoundBody{Detail: "Internal Server Error"})
		return
	}
	s.deps.StreamCache.MarkActive(name)
	defer s.deps.StreamCache.UnmarkActive(name)
	streaming.TouchFile(filepath.Join(dir, "storyboard.vtt"))
	w.Header().Set("Content-Type", "image/jpeg")
	w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	http.ServeContent(w, r, file, info.ModTime(), f)
}

// frameHandler serves an on-demand still for ?at=<seconds>,
// quantised to a 10s slot and cached immutably per source+slot.
// With &exact=1 it instead serves the full-resolution frame at the
// exact timestamp (millisecond precision, content-addressed cache
// key) for user-saved screenshots.
// Extraction failures surface as 502; out-of-range slots as 404.
func (s *Server) frameHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		notFoundStdlib(w, r)
		return
	}
	if err := s.openGuards(r.RemoteAddr); err != nil {
		s.writeStreamingError(w, err)
		return
	}
	epID, err := strconv.ParseInt(r.PathValue("episode_id"), 10, 64)
	if err != nil {
		s.writeStreamingError(w, errUnprocessable("Invalid episode id"))
		return
	}
	at, err := parseFrameAtQuery(r)
	if err != nil {
		s.writeStreamingError(w, err)
		return
	}
	ep, path, _, probe, err := s.resolveHLSSource(r, epID)
	if err != nil {
		s.writeStreamingError(w, err)
		return
	}
	exact := r.URL.Query().Get("exact") == "1" || r.URL.Query().Get("exact") == "true"
	slot := streaming.FrameSlot(at)
	if duration := probe.DurationSeconds(); duration > 0 && ((exact && at > duration) || (!exact && float64(slot) > duration)) {
		writeJSON(w, http.StatusNotFound, notFoundBody{Detail: "Frame timestamp out of range"})
		return
	}
	ffmpeg := s.deps.StreamCache.FFmpeg()
	if ffmpeg == nil {
		s.writeStreamingError(w, httpErr(http.StatusServiceUnavailable, "ffmpeg is not available on this host"))
		return
	}
	var dest string
	if exact {
		dest, err = s.deps.StreamCache.EnsureExactFrame(r.Context(), ep.ID, path, *ffmpeg, at)
	} else {
		dest, err = s.deps.StreamCache.EnsureFrame(r.Context(), ep.ID, path, *ffmpeg, slot)
	}
	if err != nil {
		s.writeStreamingError(w, err)
		return
	}
	name, _, err := s.deps.StreamCache.FrameLayout(ep.ID, path)
	if err != nil {
		s.writeStreamingError(w, err)
		return
	}
	f, err := os.Open(dest)
	if err != nil {
		writeJSON(w, http.StatusNotFound, notFoundBody{Detail: "Frame not found"})
		return
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, notFoundBody{Detail: "Internal Server Error"})
		return
	}
	s.deps.StreamCache.MarkActive(name)
	defer s.deps.StreamCache.UnmarkActive(name)
	streaming.TouchFile(dest)
	w.Header().Set("Content-Type", "image/jpeg")
	w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	http.ServeContent(w, r, filepath.Base(dest), info.ModTime(), f)
}

// liftSubtitleCues appends a line:75% cue setting to every cue
// timing line that lacks one, lifting browser-rendered subtitles
// above the transport chrome (a two-line cue at 75% still ends
// clear of the seekbar/transport rows). Timing and payload are
// untouched.
func liftSubtitleCues(body []byte) []byte {
	lines := strings.Split(string(body), "\n")
	for i, line := range lines {
		if strings.Contains(line, " --> ") && !strings.Contains(line, " line:") {
			lines[i] = line + " line:75%"
		}
	}
	return []byte(strings.Join(lines, "\n"))
}

func (s *Server) subtitleHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		notFoundStdlib(w, r)
		return
	}
	if err := s.openGuards(r.RemoteAddr); err != nil {
		s.writeStreamingError(w, err)
		return
	}
	epID, err := strconv.ParseInt(r.PathValue("episode_id"), 10, 64)
	if err != nil {
		s.writeStreamingError(w, errUnprocessable("Invalid episode id"))
		return
	}
	if err := parseStartQuery(r); err != nil {
		s.writeStreamingError(w, err)
		return
	}
	if !strings.HasSuffix(r.PathValue("track_index"), ".vtt") {
		notFoundStdlib(w, r)
		return
	}
	rawTrack := strings.TrimSuffix(r.PathValue("track_index"), ".vtt")
	trackIndex, err := strconv.ParseInt(rawTrack, 10, 64)
	if err != nil {
		s.writeStreamingError(w, errUnprocessable("Invalid subtitle track index"))
		return
	}
	ep, err := s.getEpisodeOr404(r.Context(), epID)
	if err != nil {
		s.writeStreamingError(w, err)
		return
	}
	path, err := s.resolveEpisodeFile(r.Context(), ep)
	if err != nil {
		s.writeStreamingError(w, err)
		return
	}
	probe, err := streaming.ProbeDefault(r.Context(), s.deps.StreamCache.FFprobe(), path)
	if err != nil {
		s.writeStreamingError(w, err)
		return
	}
	found := false
	for _, st := range probe.Streams {
		if st.CodecType == "subtitle" && st.Index == trackIndex {
			found = true
		}
	}
	if !found {
		s.writeStreamingError(w, errUnprocessable("Subtitle track not found"))
		return
	}
	ffmpeg := s.deps.StreamCache.FFmpeg()
	if ffmpeg == nil {
		s.writeStreamingError(w, httpErr(http.StatusServiceUnavailable, "ffmpeg is not available on this host"))
		return
	}
	body, err := s.deps.StreamCache.ExtractSubtitles(r.Context(), *ffmpeg, path, trackIndex, ep.ID)
	if err != nil {
		s.writeStreamingError(w, err)
		return
	}
	// The VOD timeline is absolute: cues are served unshifted
	// (a legacy ?start= is validated above and ignored). Cues are
	// lifted to line:75% so they clear the player's transport
	// chrome instead of sitting on the bottom edge.
	body = liftSubtitleCues(body)
	w.Header().Set("Content-Type", "text/vtt")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(body)
}
