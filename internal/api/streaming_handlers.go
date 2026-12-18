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
	mux.HandleFunc("/api/playback/{episode_id}/hls/r/{rendition}/{file}", s.hlsRenditionHandler)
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

// parseStartQuery extracts the optional ?start= seek offset in
// seconds, quantised to its 300s bucket. Absent means bucket 0;
// present-but-empty, unparseable, or negative is a 422. Callers on
// non-HLS (mp4) paths simply do not call this.
func parseStartQuery(r *http.Request) (int64, error) {
	raw := r.URL.Query().Get("start")
	if raw == "" {
		if _, present := r.URL.Query()["start"]; !present {
			return 0, nil
		}
		return 0, httpErr(http.StatusUnprocessableEntity, "Invalid start offset")
	}
	n, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || n < 0 {
		return 0, httpErr(http.StatusUnprocessableEntity, "Invalid start offset")
	}
	return streaming.QuantizeBucket(n), nil
}

// renditionAudios lists the probe's audio streams in probe order as
// rendition descriptors (title tag falls back to language, then the
// stream index; default from disposition). More than one audio
// stream activates rendition mode for HLS; zero/one keeps the legacy
// flat per-audio layout.
func renditionAudios(probe *streaming.ProbeData) []streaming.RenditionAudio {
	tr := probe.Tracks()
	out := make([]streaming.RenditionAudio, 0, len(tr.Audio))
	for _, track := range tr.Audio {
		ra := streaming.RenditionAudio{StreamIndex: track.Index, Default: track.Default}
		if track.Title != nil {
			ra.Name = *track.Title
		}
		if track.Language != nil {
			ra.Language = *track.Language
			if ra.Name == "" {
				ra.Name = *track.Language
			}
		}
		out = append(out, ra)
	}
	return out
}

// startHLSFor starts HLS segmenting in whichever mode the probe
// selects: renditions for multi-audio sources, the legacy per-audio
// prepare otherwise. Returns the prepare name (StatusForName/resolve
// keys differ per mode, so callers needing a status name for a
// not-yet-started prepare must branch the same way).
func (s *Server) startHLSFor(epID int64, probe *streaming.ProbeData, audioIndex *int64, path, ffmpeg string, bucket int64) (string, error) {
	if audios := renditionAudios(probe); len(audios) > 1 {
		return s.deps.StreamCache.StartHLSRenditions(epID, audios, path, ffmpeg, probe.DurationSeconds(), bucket)
	}
	return s.deps.StreamCache.StartHLSPrepare(epID, audioIndex, path, ffmpeg, probe.DurationSeconds(), bucket)
}

// hlsStatusName returns the prepare-status cache key for the mode
// the probe selects (rendition name is audio-independent).
func hlsStatusName(epID int64, probe *streaming.ProbeData, audioIndex *int64, path string, bucket int64) (string, error) {
	info, err := os.Stat(path)
	if err != nil {
		return "", httpErr(http.StatusNotFound, "Downloaded file not found on disk")
	}
	if len(renditionAudios(probe)) > 1 {
		return streaming.RenditionName(epID, info.ModTime().UnixNano(), info.Size(), bucket), nil
	}
	return streaming.HLSName(epID, audioIndex, info.ModTime().UnixNano(), info.Size(), bucket), nil
}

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
	var startBucket int64
	if r.URL.Query().Get("format") == "hls" {
		startBucket, err = parseStartQuery(r)
		if err != nil {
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
		name, err := s.startHLSFor(ep.ID, probe, audioIndex, path, *ffmpeg, startBucket)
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
	var startBucket int64
	if r.URL.Query().Get("format") == "hls" {
		startBucket, err = parseStartQuery(r)
		if err != nil {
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
		hlsName, herr := hlsStatusName(ep.ID, probe, audioIndex, path, startBucket)
		if herr != nil {
			s.writeStreamingError(w, herr)
			return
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
	var startBucket int64
	if r.URL.Query().Get("format") == "hls" {
		startBucket, err = parseStartQuery(r)
		if err != nil {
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
		hlsName, herr := hlsStatusName(ep.ID, probe, audioIndex, path, startBucket)
		if herr != nil {
			s.writeStreamingError(w, herr)
			return
		}
		st := s.deps.StreamCache.CancelPrepareName(r.Context(), hlsName)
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

// hlsPlaylistHandler serves the live ffmpeg event playlist. It ensures
// segmenting is started (idempotent), then serves the current
// playlist file verbatim: 503 while no playlist exists yet, 502 when
// preparation has errored.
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
	bucket, err := parseStartQuery(r)
	if err != nil {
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
	// Multi-audio sources serve the rendition MASTER playlist; the
	// frontend switches audio as an hls.js track change.
	if audios := renditionAudios(probe); len(audios) > 1 {
		s.serveHLSMaster(w, r, ep.ID, audios, path, *ffmpeg, probe.DurationSeconds(), bucket)
		return
	}
	name, err := s.deps.StreamCache.StartHLSPrepare(ep.ID, audioIndex, path, *ffmpeg, probe.DurationSeconds(), bucket)
	if err != nil {
		s.writeStreamingError(w, err)
		return
	}
	if st := s.deps.StreamCache.StatusForName(name); st.State == "error" {
		detail := "HLS preparation failed"
		if st.Error != nil && *st.Error != "" {
			detail = *st.Error
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusBadGateway, notFoundBody{Detail: detail})
		return
	}
	_, dir, err := s.deps.StreamCache.HLSLayout(ep.ID, audioIndex, path, bucket)
	if err != nil {
		s.writeStreamingError(w, err)
		return
	}
	data, err := os.ReadFile(filepath.Join(dir, "index.m3u8"))
	if err != nil {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-CircleFlix-HLS-Not-Ready", "1")
		writeJSON(w, http.StatusServiceUnavailable, notFoundBody{Detail: "HLS playlist not ready yet"})
		return
	}
	// hls.js resolves segment URIs relative to the playlist URL
	// without its query; carry the effective audio+bucket on every
	// URI. The default audio needs no ?audio= (segment requests
	// without it resolve to the same default dir), so pass nil for
	// it — bucket-0 default playlists stay byte-identical.
	rewriteAudio := audioIndex
	if audioIndex != nil {
		if def, _ := probe.PickAudio(nil); def != nil && def.Index == *audioIndex {
			rewriteAudio = nil
		}
	}
	data = streaming.RewriteHLSPlaylist(data, rewriteAudio, bucket)
	// Keep the watched dir recent in the LRU: segment writes stop once
	// encoding finishes, but playback continues from these files.
	streaming.TouchFile(filepath.Join(dir, "index.m3u8"))
	s.deps.StreamCache.NoteServed(name, 0)
	w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	if r.Method == http.MethodGet {
		_, _ = w.Write(data)
	}
}

// validHLSSegmentFile reports whether file is exactly the fMP4 init
// segment or a seg-<digits>.m4s media segment (basename only).
func validHLSSegmentFile(file string) bool {
	if file == "init.mp4" {
		return true
	}
	if !strings.HasPrefix(file, "seg-") || !strings.HasSuffix(file, ".m4s") {
		return false
	}
	digits := file[len("seg-") : len(file)-len(".m4s")]
	if digits == "" {
		return false
	}
	for _, c := range digits {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

// hlsSegmentHandler serves one immutable init/media segment by name.
// Missing segments (including names outside the validated shapes)
// are 404; segment names never change once written, hence the
// immutable cache header.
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
	bucket, err := parseStartQuery(r)
	if err != nil {
		s.writeStreamingError(w, err)
		return
	}
	file := r.PathValue("file")
	if !validHLSSegmentFile(file) {
		writeJSON(w, http.StatusNotFound, notFoundBody{Detail: "HLS segment not found"})
		return
	}
	ep, path, audioIndex, _, err := s.resolveHLSSource(r, epID)
	if err != nil {
		s.writeStreamingError(w, err)
		return
	}
	name, dir, err := s.deps.StreamCache.HLSLayout(ep.ID, audioIndex, path, bucket)
	if err != nil {
		s.writeStreamingError(w, err)
		return
	}
	f, err := os.Open(filepath.Join(dir, file))
	if err != nil {
		writeJSON(w, http.StatusNotFound, notFoundBody{Detail: "HLS segment not found"})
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
	streaming.TouchFile(filepath.Join(dir, "index.m3u8"))
	s.deps.StreamCache.NoteServedSegment(name, filepath.Join(dir, "index.m3u8"), file)
	w.Header().Set("Content-Type", "video/mp4")
	w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	http.ServeContent(w, r, file, info.ModTime(), f)
}

// serveHLSMaster ensures rendition segmenting is started and serves
// the server-generated master playlist (written synchronously by the
// claimer, so it exists before ffmpeg creates any rendition). Bucket
// > 0 appends ?start= to rendition URIs so hls.js rendition fetches
// resolve back to the same seek window.
func (s *Server) serveHLSMaster(w http.ResponseWriter, r *http.Request, epID int64, audios []streaming.RenditionAudio, path, ffmpeg string, durationSeconds float64, bucket int64) {
	name, err := s.deps.StreamCache.StartHLSRenditions(epID, audios, path, ffmpeg, durationSeconds, bucket)
	if err != nil {
		s.writeStreamingError(w, err)
		return
	}
	if st := s.deps.StreamCache.StatusForName(name); st.State == "error" {
		detail := "HLS preparation failed"
		if st.Error != nil && *st.Error != "" {
			detail = *st.Error
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusBadGateway, notFoundBody{Detail: detail})
		return
	}
	_, dir, err := s.deps.StreamCache.RenditionLayout(epID, path, bucket)
	if err != nil {
		s.writeStreamingError(w, err)
		return
	}
	data, err := os.ReadFile(filepath.Join(dir, "index.m3u8"))
	if err != nil {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-CircleFlix-HLS-Not-Ready", "1")
		writeJSON(w, http.StatusServiceUnavailable, notFoundBody{Detail: "HLS playlist not ready yet"})
		return
	}
	data = streaming.RewriteHLSMaster(data, bucket)
	streaming.TouchFile(filepath.Join(dir, "index.m3u8"))
	s.deps.StreamCache.NoteServed(name, 0)
	w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	if r.Method == http.MethodGet {
		_, _ = w.Write(data)
	}
}

// hlsRenditionHandler serves one rendition playlist
// (/hls/r/{v|a<idx>}/index.m3u8, segment URIs rewritten with the
// bucket when applicable) or one immutable init/media segment from
// that rendition's subdir. Rendition names are validated against the
// probe: "v" always, "a<idx>" only for probed audio streams.
func (s *Server) hlsRenditionHandler(w http.ResponseWriter, r *http.Request) {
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
	bucket, err := parseStartQuery(r)
	if err != nil {
		s.writeStreamingError(w, err)
		return
	}
	rendition := r.PathValue("rendition")
	file := r.PathValue("file")
	isIndex := file == "index.m3u8"
	if !isIndex && !validHLSSegmentFile(file) {
		writeJSON(w, http.StatusNotFound, notFoundBody{Detail: "HLS segment not found"})
		return
	}
	ep, path, _, probe, err := s.resolveHLSSource(r, epID)
	if err != nil {
		s.writeStreamingError(w, err)
		return
	}
	audios := renditionAudios(probe)
	validRendition := rendition == "v"
	if strings.HasPrefix(rendition, "a") {
		if idx, perr := strconv.ParseInt(rendition[1:], 10, 64); perr == nil {
			for _, a := range audios {
				if a.StreamIndex == idx {
					validRendition = true
				}
			}
		}
	}
	if !validRendition {
		writeJSON(w, http.StatusNotFound, notFoundBody{Detail: "HLS segment not found"})
		return
	}
	name, dir, err := s.deps.StreamCache.RenditionLayout(ep.ID, path, bucket)
	if err != nil {
		s.writeStreamingError(w, err)
		return
	}
	filePath := filepath.Join(dir, rendition, file)
	if isIndex {
		ffmpeg := s.deps.StreamCache.FFmpeg()
		if ffmpeg == nil {
			s.writeStreamingError(w, httpErr(http.StatusServiceUnavailable, "ffmpeg is not available on this host"))
			return
		}
		if _, serr := s.deps.StreamCache.StartHLSRenditions(ep.ID, audios, path, *ffmpeg, probe.DurationSeconds(), bucket); serr != nil {
			s.writeStreamingError(w, serr)
			return
		}
		if st := s.deps.StreamCache.StatusForName(name); st.State == "error" {
			detail := "HLS preparation failed"
			if st.Error != nil && *st.Error != "" {
				detail = *st.Error
			}
			w.Header().Set("Cache-Control", "no-store")
			writeJSON(w, http.StatusBadGateway, notFoundBody{Detail: detail})
			return
		}
		data, rerr := os.ReadFile(filePath)
		if rerr != nil {
			w.Header().Set("Cache-Control", "no-store")
			w.Header().Set("X-CircleFlix-HLS-Not-Ready", "1")
			writeJSON(w, http.StatusServiceUnavailable, notFoundBody{Detail: "HLS playlist not ready yet"})
			return
		}
		// Same-dir init/segments resolve relatively; only the bucket
		// query must be carried (hls.js drops the playlist query).
		data = streaming.RewriteHLSPlaylist(data, nil, bucket)
		streaming.TouchFile(filepath.Join(dir, "index.m3u8"))
		s.deps.StreamCache.NoteServed(name, 0)
		w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusOK)
		if r.Method == http.MethodGet {
			_, _ = w.Write(data)
		}
		return
	}
	f, err := os.Open(filePath)
	if err != nil {
		writeJSON(w, http.StatusNotFound, notFoundBody{Detail: "HLS segment not found"})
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
	streaming.TouchFile(filepath.Join(dir, "index.m3u8"))
	s.deps.StreamCache.NoteServedSegment(name, filepath.Join(dir, rendition, "index.m3u8"), file)
	w.Header().Set("Content-Type", "video/mp4")
	w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	http.ServeContent(w, r, file, info.ModTime(), f)
}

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
	bucket, err := parseStartQuery(r)
	if err != nil {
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
	if bucket > 0 {
		// Shift by the actual first-segment start (keyframe
		// undershoot can be up to one GOP below the bucket);
		// fall back to the bucket when it cannot be probed yet.
		offsetMs := bucket * 1000
		var defAudio *int64
		if def, _ := probe.PickAudio(nil); def != nil {
			defAudio = &def.Index
		}
		if pts, ok := s.deps.StreamCache.StartPTSFor(ep.ID, defAudio, path, bucket); ok {
			offsetMs = int64(math.Round(pts * 1000))
		}
		body = streaming.ShiftWebVTT(body, offsetMs)
	}
	w.Header().Set("Content-Type", "text/vtt")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(body)
}
