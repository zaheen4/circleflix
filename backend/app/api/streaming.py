"""Built-in browser player streaming (experimental spike).

``GET /api/playback/{episode_id}/tracks`` lists ffprobe audio/subtitle
streams for the episode's resolved file. ``GET .../stream`` serves a
browser-native MP4 directly (Range via ``FileResponse``), otherwise
remuxes on the fly with one managed ffmpeg child per episode: video
stream-copy into fragmented MP4 plus audio transcoded to AAC, honoring
``?start=<seconds>`` (input seek) and ``?audio=<stream index>``.
``GET .../stream.mp4?audio=<stream index>`` is the seekable variant:
the whole file is remuxed once to a cache file (+faststart) and served
via ``FileResponse`` so native Range seeking is frame-accurate.
``GET .../subtitles/{track_index}.vtt`` extracts one subtitle stream to
WebVTT. File resolution reuses ``resolve_episode_file`` exactly like the
external-player routes; no user-supplied paths are accepted.
"""

import asyncio
import json
import logging
import shutil
from pathlib import Path
from typing import Any

from fastapi import APIRouter, Depends, HTTPException, Query, Request
from fastapi.responses import FileResponse, Response, StreamingResponse
from sqlalchemy.orm import Session

from app.api.library import (
    _get_episode,
    _settings_for,
    enforce_open_guards,
    resolve_episode_file,
)
from app.db import get_session

router = APIRouter(tags=["playback-streaming"])

logger = logging.getLogger(__name__)

#: Seconds without output before a remux child is terminated.
IDLE_TIMEOUT_SECONDS = 30.0

#: ffprobe results keyed by (path, mtime_ns, size); a changed file re-probes.
_probe_cache: dict[tuple[str, int, int], dict[str, Any]] = {}

#: Per-key locks so concurrent file-remux requests share one ffmpeg run.
_remux_locks: dict[str, asyncio.Lock] = {}


async def _terminate_proc(proc: asyncio.subprocess.Process) -> None:
    if proc.returncode is not None:
        return
    try:
        proc.terminate()
    except (ProcessLookupError, OSError):
        pass
    try:
        await asyncio.wait_for(proc.wait(), timeout=5)
        return
    except TimeoutError:
        pass
    try:
        proc.kill()
    except (ProcessLookupError, OSError):
        pass
    try:
        await asyncio.wait_for(proc.wait(), timeout=5)
    except TimeoutError:
        logger.warning("ffmpeg child %s did not exit after kill", proc.pid)


class StreamSessionManager:
    """One ffmpeg child per episode, terminated on replace/shutdown."""

    def __init__(self, idle_timeout: float = IDLE_TIMEOUT_SECONDS) -> None:
        self.idle_timeout = idle_timeout
        self._procs: dict[int, asyncio.subprocess.Process] = {}
        self._lock = asyncio.Lock()

    def get(self, episode_id: int) -> asyncio.subprocess.Process | None:
        return self._procs.get(episode_id)

    async def register(self, episode_id: int, proc: asyncio.subprocess.Process) -> None:
        async with self._lock:
            previous = self._procs.get(episode_id)
            self._procs[episode_id] = proc
        if previous is not None and previous is not proc:
            await _terminate_proc(previous)

    async def terminate(self, episode_id: int) -> None:
        async with self._lock:
            proc = self._procs.pop(episode_id, None)
        if proc is not None:
            await _terminate_proc(proc)

    async def retire(self, episode_id: int, proc: asyncio.subprocess.Process) -> None:
        async with self._lock:
            if self._procs.get(episode_id) is proc:
                self._procs.pop(episode_id, None)
        await _terminate_proc(proc)

    async def shutdown(self) -> None:
        async with self._lock:
            procs = list(self._procs.values())
            self._procs.clear()
        for proc in procs:
            await _terminate_proc(proc)


def _manager(request: Request) -> StreamSessionManager:
    manager = getattr(request.app.state, "stream_sessions", None)
    if manager is None:
        manager = StreamSessionManager()
        request.app.state.stream_sessions = manager
    return manager


def _resolve(request: Request, session: Session, episode_id: int) -> Path:
    enforce_open_guards(request)
    episode = _get_episode(session, episode_id)
    return resolve_episode_file(session, episode, _settings_for(request))


async def _probe(path: Path) -> dict[str, Any]:
    ffprobe = shutil.which("ffprobe")
    if ffprobe is None:
        raise HTTPException(
            status_code=503, detail="ffprobe is not available on this host"
        )
    try:
        stat = path.stat()
    except FileNotFoundError as exc:
        raise HTTPException(
            status_code=404, detail="Downloaded file not found on disk"
        ) from exc
    key = (str(path), stat.st_mtime_ns, stat.st_size)
    cached = _probe_cache.get(key)
    if cached is not None:
        return cached
    try:
        proc = await asyncio.create_subprocess_exec(
            ffprobe,
            "-v",
            "error",
            "-show_streams",
            "-show_format",
            "-of",
            "json",
            str(path),
            stdout=asyncio.subprocess.PIPE,
            stderr=asyncio.subprocess.PIPE,
        )
    except OSError as exc:
        raise HTTPException(
            status_code=503, detail="Could not probe media file"
        ) from exc
    try:
        out, _err = await asyncio.wait_for(proc.communicate(), timeout=30)
    except TimeoutError as exc:
        await _terminate_proc(proc)
        raise HTTPException(
            status_code=503, detail="Could not probe media file"
        ) from exc
    if proc.returncode != 0:
        raise HTTPException(status_code=503, detail="Could not probe media file")
    try:
        data = json.loads(out.decode("utf-8", errors="replace"))
    except (ValueError, UnicodeDecodeError) as exc:
        raise HTTPException(
            status_code=503, detail="Could not probe media file"
        ) from exc
    if not isinstance(data, dict):
        raise HTTPException(status_code=503, detail="Could not probe media file")
    _probe_cache[key] = data
    return data


def _streams(probe: dict[str, Any]) -> list[dict[str, Any]]:
    streams = probe.get("streams")
    if not isinstance(streams, list):
        return []
    return [s for s in streams if isinstance(s, dict)]


def _track(stream: dict[str, Any]) -> dict[str, Any]:
    raw_tags = stream.get("tags")
    tags: dict[str, Any] = raw_tags if isinstance(raw_tags, dict) else {}
    raw_disposition = stream.get("disposition")
    disposition: dict[str, Any] = (
        raw_disposition if isinstance(raw_disposition, dict) else {}
    )
    language = tags.get("language")
    title = tags.get("title")
    return {
        "index": int(stream.get("index") or 0),
        "codec": str(stream.get("codec_name") or ""),
        "language": str(language) if language else None,
        "title": str(title) if title else None,
        "default": bool(disposition.get("default")),
    }


def _video_codec(probe: dict[str, Any]) -> str | None:
    for stream in _streams(probe):
        if stream.get("codec_type") == "video":
            codec = stream.get("codec_name")
            return str(codec) if codec else None
    return None


def _format_tokens(probe: dict[str, Any]) -> list[str]:
    raw_fmt = probe.get("format")
    fmt: dict[str, Any] = raw_fmt if isinstance(raw_fmt, dict) else {}
    name = str(fmt.get("format_name") or "")
    return [token.strip() for token in name.split(",") if token.strip()]


def _container(probe: dict[str, Any]) -> str | None:
    tokens = _format_tokens(probe)
    if "mp4" in tokens:
        return "mp4"
    if "matroska" in tokens:
        return "mkv"
    return tokens[0] if tokens else None


def _is_browser_native(probe: dict[str, Any]) -> bool:
    if "mp4" not in _format_tokens(probe):
        return False
    if _video_codec(probe) != "h264":
        return False
    audios = [s for s in _streams(probe) if s.get("codec_type") == "audio"]
    return all(s.get("codec_name") == "aac" for s in audios)


def _pick_audio(
    probe: dict[str, Any], audio_index: int | None
) -> dict[str, Any] | None:
    audios = [s for s in _streams(probe) if s.get("codec_type") == "audio"]
    if audio_index is not None:
        for stream in audios:
            if int(stream.get("index") or 0) == audio_index:
                return stream
        raise HTTPException(
            status_code=422, detail=f"Audio track {audio_index} not found"
        )
    for stream in audios:
        disposition = stream.get("disposition") or {}
        if isinstance(disposition, dict) and disposition.get("default"):
            return stream
    return audios[0] if audios else None


@router.get("/api/playback/{episode_id}/tracks")
async def get_episode_tracks(
    episode_id: int,
    request: Request,
    session: Session = Depends(get_session),
) -> dict[str, Any]:
    path = _resolve(request, session, episode_id)
    probe = await _probe(path)
    streams = _streams(probe)
    return {
        "audio": [_track(s) for s in streams if s.get("codec_type") == "audio"],
        "subtitles": [_track(s) for s in streams if s.get("codec_type") == "subtitle"],
        "video_codec": _video_codec(probe),
        "container": _container(probe),
    }


async def _stream_generator(
    episode_id: int,
    proc: asyncio.subprocess.Process,
    request: Request,
    manager: StreamSessionManager,
):
    loop = asyncio.get_running_loop()
    last_byte_at = loop.time()

    async def watcher() -> None:
        while proc.returncode is None:
            try:
                if await request.is_disconnected():
                    await _terminate_proc(proc)
                    return
            except Exception:  # noqa: BLE001 - a failed poll ends the watcher
                logger.debug("disconnect poll failed", exc_info=True)
                return
            await asyncio.sleep(0.5)

    watcher_task = asyncio.create_task(watcher())
    read_task: asyncio.Task[bytes] | None = None
    try:
        if proc.stdout is None:
            return
        while True:
            read_task = asyncio.ensure_future(proc.stdout.read(65536))
            done, _pending = await asyncio.wait({read_task}, timeout=1.0)
            if not done:
                if loop.time() - last_byte_at > manager.idle_timeout:
                    break
                continue
            chunk = read_task.result()
            read_task = None
            if not chunk:
                break
            last_byte_at = loop.time()
            yield chunk
    finally:
        watcher_task.cancel()
        await asyncio.gather(watcher_task, return_exceptions=True)
        if read_task is not None and not read_task.done():
            read_task.cancel()
            await asyncio.gather(read_task, return_exceptions=True)
        await manager.retire(episode_id, proc)


def _stream_cache_dir(request: Request) -> Path:
    settings = _settings_for(request)
    state_dir = getattr(settings, "state_dir", None)
    base = Path(state_dir) if state_dir else Path.cwd() / "state"
    return base / "stream-cache"


def _evict_other_episode_remuxes(
    cache_dir: Path, episode_id: int, keep_name: str
) -> None:
    """Spike eviction: drop this episode's cache files for other keys.

    Production would need a total-size/LRU policy across episodes;
    per-episode replacement is enough for the spike.
    """
    prefix = f"ep{episode_id}-"
    for candidate in cache_dir.glob(f"{prefix}*.mp4"):
        if candidate.name == keep_name:
            continue
        try:
            candidate.unlink()
        except OSError:
            logger.warning("could not evict stale remux %s", candidate)


async def _exec_remux(
    cmd: list[str],
    manager: StreamSessionManager | None = None,
    episode_id: int | None = None,
) -> int:
    """Run one file-remux ffmpeg command; seam tests wrap/count this."""
    proc = await asyncio.create_subprocess_exec(
        *cmd,
        stdout=asyncio.subprocess.DEVNULL,
        stderr=asyncio.subprocess.PIPE,
    )
    registered = manager is not None and episode_id is not None
    if registered:
        assert manager is not None and episode_id is not None
        await manager.register(episode_id, proc)
    try:
        await proc.communicate()
    finally:
        if registered:
            assert manager is not None and episode_id is not None
            await manager.retire(episode_id, proc)
    return int(proc.returncode) if proc.returncode is not None else -1


async def _ensure_file_remux(
    *,
    cache_dir: Path,
    episode_id: int,
    audio_index: int | None,
    source_path: Path,
    ffmpeg: str,
    manager: StreamSessionManager,
) -> Path:
    try:
        stat = source_path.stat()
    except FileNotFoundError as exc:
        raise HTTPException(
            status_code=404, detail="Downloaded file not found on disk"
        ) from exc
    audio_key = str(audio_index) if audio_index is not None else "none"
    name = f"ep{episode_id}-a{audio_key}-{stat.st_mtime_ns}-{stat.st_size}.mp4"
    final = cache_dir / name
    partial = cache_dir / (name + ".partial")
    if final.is_file() and final.stat().st_size > 0:
        return final
    lock = _remux_locks.setdefault(name, asyncio.Lock())
    async with lock:
        if final.is_file() and final.stat().st_size > 0:
            return final
        cache_dir.mkdir(parents=True, exist_ok=True)
        _evict_other_episode_remuxes(cache_dir, episode_id, name)
        cmd = [ffmpeg, "-y", "-i", str(source_path), "-map", "0:v:0"]
        if audio_index is not None:
            cmd += [
                "-map",
                f"0:{audio_index}",
                "-c:a",
                "aac",
                "-b:a",
                "160k",
            ]
        else:
            cmd += ["-an"]
        cmd += [
            "-c:v",
            "copy",
            "-movflags",
            "+faststart",
            "-f",
            "mp4",
            str(partial),
        ]
        try:
            returncode = await _exec_remux(cmd, manager, episode_id)
        except OSError as exc:
            partial.unlink(missing_ok=True)
            raise HTTPException(
                status_code=503, detail="Could not remux media file"
            ) from exc
        if returncode != 0 or not partial.is_file() or partial.stat().st_size == 0:
            partial.unlink(missing_ok=True)
            raise HTTPException(status_code=503, detail="Could not remux media file")
        partial.replace(final)
        return final


@router.get("/api/playback/{episode_id}/stream.mp4", response_model=None)
async def stream_episode_file(
    episode_id: int,
    request: Request,
    session: Session = Depends(get_session),
    audio: int | None = Query(None),
) -> FileResponse:
    """Seekable variant: remux whole file to cache, serve with Range."""
    path = _resolve(request, session, episode_id)
    probe = await _probe(path)
    if _is_browser_native(probe):
        return FileResponse(path, media_type="video/mp4")
    ffmpeg = shutil.which("ffmpeg")
    if ffmpeg is None:
        raise HTTPException(
            status_code=503, detail="ffmpeg is not available on this host"
        )
    audio_stream = _pick_audio(probe, audio)
    audio_index = (
        int(audio_stream.get("index") or 0) if audio_stream is not None else None
    )
    final = await _ensure_file_remux(
        cache_dir=_stream_cache_dir(request),
        episode_id=episode_id,
        audio_index=audio_index,
        source_path=path,
        ffmpeg=ffmpeg,
        manager=_manager(request),
    )
    return FileResponse(final, media_type="video/mp4")


@router.get("/api/playback/{episode_id}/stream", response_model=None)
async def stream_episode(
    episode_id: int,
    request: Request,
    session: Session = Depends(get_session),
    start: float = Query(0.0, ge=0),
    audio: int | None = Query(None),
) -> FileResponse | StreamingResponse:
    path = _resolve(request, session, episode_id)
    probe = await _probe(path)
    if _is_browser_native(probe):
        return FileResponse(path, media_type="video/mp4")

    ffmpeg = shutil.which("ffmpeg")
    if ffmpeg is None:
        raise HTTPException(
            status_code=503, detail="ffmpeg is not available on this host"
        )
    audio_stream = _pick_audio(probe, audio)
    manager = _manager(request)
    await manager.terminate(episode_id)

    cmd = [ffmpeg, "-ss", str(start), "-i", str(path), "-map", "0:v:0"]
    if audio_stream is not None:
        cmd += [
            "-map",
            f"0:{int(audio_stream.get('index') or 0)}",
            "-c:a",
            "aac",
            "-b:a",
            "160k",
        ]
    else:
        cmd += ["-an"]
    cmd += [
        "-c:v",
        "copy",
        "-f",
        "mp4",
        "-movflags",
        "frag_keyframe+empty_moov+default_base_moof",
        "-frag_duration",
        "1000000",
        "pipe:1",
    ]
    try:
        proc = await asyncio.create_subprocess_exec(
            *cmd,
            stdout=asyncio.subprocess.PIPE,
            stderr=asyncio.subprocess.DEVNULL,
        )
    except OSError as exc:
        raise HTTPException(
            status_code=503, detail="Could not start media stream"
        ) from exc
    await manager.register(episode_id, proc)
    return StreamingResponse(
        _stream_generator(episode_id, proc, request, manager),
        media_type="video/mp4",
    )


@router.get(
    "/api/playback/{episode_id}/subtitles/{track_index}.vtt", response_model=None
)
async def get_episode_subtitles(
    episode_id: int,
    track_index: int,
    request: Request,
    session: Session = Depends(get_session),
) -> Response:
    path = _resolve(request, session, episode_id)
    probe = await _probe(path)
    subtitle_indexes = {
        int(s.get("index") or 0)
        for s in _streams(probe)
        if s.get("codec_type") == "subtitle"
    }
    if track_index not in subtitle_indexes:
        raise HTTPException(status_code=422, detail="Subtitle track not found")
    ffmpeg = shutil.which("ffmpeg")
    if ffmpeg is None:
        raise HTTPException(
            status_code=503, detail="ffmpeg is not available on this host"
        )
    cmd = [
        ffmpeg,
        "-i",
        str(path),
        "-map",
        f"0:{track_index}",
        "-f",
        "webvtt",
        "pipe:1",
    ]
    try:
        proc = await asyncio.create_subprocess_exec(
            *cmd,
            stdout=asyncio.subprocess.PIPE,
            stderr=asyncio.subprocess.PIPE,
        )
    except OSError as exc:
        raise HTTPException(
            status_code=503, detail="Could not extract subtitles"
        ) from exc
    try:
        out, _err = await asyncio.wait_for(proc.communicate(), timeout=120)
    except TimeoutError as exc:
        await _terminate_proc(proc)
        raise HTTPException(
            status_code=422,
            detail="Could not convert subtitle track to WebVTT",
        ) from exc
    if proc.returncode != 0 or not out.lstrip().startswith(b"WEBVTT"):
        raise HTTPException(
            status_code=422,
            detail="Could not convert subtitle track to WebVTT",
        )
    return Response(content=out, media_type="text/vtt")
