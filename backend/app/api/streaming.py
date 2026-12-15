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
import os
import shutil
import threading
from collections.abc import Iterable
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

#: Default cap for the remux cache; override with
#: ``CIRCLEFLIX_STREAM_CACHE_MAX_BYTES`` (invalid/<=0 keeps the default).
DEFAULT_STREAM_CACHE_MAX_BYTES = 10 * 1024 * 1024 * 1024
_STREAM_CACHE_MAX_BYTES_ENV = "CIRCLEFLIX_STREAM_CACHE_MAX_BYTES"

#: Subtitle codecs ffmpeg can convert to WebVTT (text-based only;
#: bitmap codecs such as pgssub cannot and report ``convertible`` false).
TEXT_SUBTITLE_CODECS = {"subrip", "ass", "ssa", "mov_text", "webvtt", "text"}


def _stream_cache_max_bytes_from_env() -> int:
    raw = os.environ.get(_STREAM_CACHE_MAX_BYTES_ENV)
    if raw is None:
        return DEFAULT_STREAM_CACHE_MAX_BYTES
    try:
        value = int(str(raw).strip())
    except (TypeError, ValueError):
        return DEFAULT_STREAM_CACHE_MAX_BYTES
    return value if value > 0 else DEFAULT_STREAM_CACHE_MAX_BYTES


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
    """Remux children + cache files for the built-in player.

    Tracks one ffmpeg child per episode (terminated on replace/shutdown)
    and the on-disk remux cache under ``cache_dir``: a byte cap with
    LRU eviction (cache-hit serves touch mtime), per-episode purges for
    library deletion, and a startup sweep of leftover ``*.partial``
    files from interrupted remuxes. Keys currently being remuxed or
    served are marked active and are never evicted/purged.
    """

    def __init__(
        self,
        cache_dir: Path | None = None,
        max_bytes: int | None = None,
        idle_timeout: float = IDLE_TIMEOUT_SECONDS,
    ) -> None:
        self.idle_timeout = idle_timeout
        self.cache_dir = (
            Path(cache_dir)
            if cache_dir is not None
            else Path.cwd() / "state" / "stream-cache"
        )
        if max_bytes is not None and max_bytes > 0:
            self.max_bytes = int(max_bytes)
        else:
            self.max_bytes = _stream_cache_max_bytes_from_env()
        self._procs: dict[int, asyncio.subprocess.Process] = {}
        self._lock = asyncio.Lock()
        self._active_keys: set[str] = set()
        self._active_lock = threading.Lock()
        self._sweep_partials()

    # -- active-key tracking (in-flight remux/serve protection) --------
    def mark_active(self, name: str) -> None:
        with self._active_lock:
            self._active_keys.add(name)

    def unmark_active(self, name: str) -> None:
        with self._active_lock:
            self._active_keys.discard(name)

    def _is_active(self, name: str) -> bool:
        with self._active_lock:
            return name in self._active_keys

    # -- cache housekeeping ---------------------------------------------
    def _sweep_partials(self) -> None:
        if not self.cache_dir.is_dir():
            return
        for partial in self.cache_dir.glob("*.partial"):
            try:
                partial.unlink(missing_ok=True)
            except OSError:
                logger.warning("could not sweep stale partial %s", partial)

    @staticmethod
    def touch_file(path: Path) -> None:
        try:
            os.utime(path, None)
        except OSError:
            logger.debug("could not touch cache file %s", path, exc_info=True)

    def _mp4_entries(self) -> list[tuple[int, str, Path, int]]:
        """(mtime_ns, name, path, size) for every cache .mp4 file."""
        entries: list[tuple[int, str, Path, int]] = []
        if not self.cache_dir.is_dir():
            return entries
        for path in self.cache_dir.glob("*.mp4"):
            try:
                stat = path.stat()
            except OSError:
                continue
            entries.append((stat.st_mtime_ns, path.name, path, stat.st_size))
        return entries

    def enforce_cap(self, keep_name: str | None = None) -> None:
        """Evict LRU other files until total cache bytes <= cap.

        Never evicts ``keep_name`` (the just-added current file) or any
        active (in-flight) key; stops when only those remain, even if
        still over cap.
        """
        entries = self._mp4_entries()
        total = sum(size for _mtime, _name, _path, size in entries)
        if total <= self.max_bytes:
            return
        victims = [
            entry
            for entry in sorted(entries)
            if entry[1] != keep_name and not self._is_active(entry[1])
        ]
        for _mtime, name, path, size in victims:
            if total <= self.max_bytes:
                break
            try:
                path.unlink()
            except OSError:
                logger.warning("could not evict cache file %s", path)
                continue
            total -= size
            logger.debug("evicted stream cache %s (over cap)", name)

    def purge_episode(self, episode_id: int) -> int:
        """Delete cache files for one episode; returns files removed."""
        if not self.cache_dir.is_dir():
            return 0
        removed = 0
        for path in self.cache_dir.glob(f"ep{episode_id}-*"):
            if not path.is_file() or self._is_active(path.name):
                continue
            try:
                path.unlink()
                removed += 1
            except OSError:
                logger.warning("could not purge cache file %s", path)
        return removed

    def purge_all(self, episode_ids: Iterable[int] | None = None) -> int:
        """Purge cache for the given episodes (all files when None)."""
        if episode_ids is None:
            if not self.cache_dir.is_dir():
                return 0
            removed = 0
            for path in self.cache_dir.iterdir():
                if not path.is_file() or self._is_active(path.name):
                    continue
                try:
                    path.unlink()
                    removed += 1
                except OSError:
                    logger.warning("could not purge cache file %s", path)
            return removed
        return sum(self.purge_episode(ep_id) for ep_id in dict.fromkeys(episode_ids))

    # -- child-process registry ------------------------------------------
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


def _cache_dir_for_settings(settings: Any) -> Path:
    state_dir = getattr(settings, "state_dir", None)
    base = Path(state_dir) if state_dir else Path.cwd() / "state"
    return base / "stream-cache"


def _manager(request: Request) -> StreamSessionManager:
    manager = getattr(request.app.state, "stream_sessions", None)
    if manager is None:
        manager = StreamSessionManager(
            cache_dir=_cache_dir_for_settings(_settings_for(request))
        )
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


def _track(stream: dict[str, Any], *, subtitle: bool = False) -> dict[str, Any]:
    raw_tags = stream.get("tags")
    tags: dict[str, Any] = raw_tags if isinstance(raw_tags, dict) else {}
    raw_disposition = stream.get("disposition")
    disposition: dict[str, Any] = (
        raw_disposition if isinstance(raw_disposition, dict) else {}
    )
    language = tags.get("language")
    title = tags.get("title")
    track: dict[str, Any] = {
        "index": int(stream.get("index") or 0),
        "codec": str(stream.get("codec_name") or ""),
        "language": str(language) if language else None,
        "title": str(title) if title else None,
        "default": bool(disposition.get("default")),
    }
    if subtitle:
        track["convertible"] = track["codec"].lower() in TEXT_SUBTITLE_CODECS
    return track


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
        "subtitles": [
            _track(s, subtitle=True)
            for s in streams
            if s.get("codec_type") == "subtitle"
        ],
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


def _evict_other_episode_remuxes(
    cache_dir: Path, episode_id: int, keep_name: str
) -> None:
    """Drop this episode's cache files for other keys (same-episode
    replacement; the manager's cap/LRU policy handles cross-episode
    pressure in ``enforce_cap``)."""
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
    except asyncio.CancelledError:
        # Client disconnect / shutdown cancelled the request: kill the
        # child explicitly (communicate() cancellation alone can leave
        # it running), then propagate. Shielded: repeated cancellation
        # delivery (ASGI scopes) must not interrupt the reaping wait.
        await asyncio.shield(_terminate_proc(proc))
        raise
    finally:
        if registered:
            assert manager is not None and episode_id is not None
            await asyncio.shield(manager.retire(episode_id, proc))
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
        manager.touch_file(final)  # LRU: cache-hit serve refreshes mtime
        return final
    lock = _remux_locks.setdefault(name, asyncio.Lock())
    async with lock:
        if final.is_file() and final.stat().st_size > 0:
            manager.touch_file(final)
            return final
        cache_dir.mkdir(parents=True, exist_ok=True)
        manager.mark_active(name)
        try:
            return await _remux_locked(
                cache_dir=cache_dir,
                episode_id=episode_id,
                name=name,
                final=final,
                partial=partial,
                audio_index=audio_index,
                source_path=source_path,
                ffmpeg=ffmpeg,
                manager=manager,
            )
        finally:
            manager.unmark_active(name)


async def _remux_locked(
    *,
    cache_dir: Path,
    episode_id: int,
    name: str,
    final: Path,
    partial: Path,
    audio_index: int | None,
    source_path: Path,
    ffmpeg: str,
    manager: StreamSessionManager,
) -> Path:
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
    except BaseException:
        # Cancellation (client disconnect / shutdown): the child was
        # already terminated by _exec_remux; drop the partial too.
        partial.unlink(missing_ok=True)
        raise
    if returncode != 0 or not partial.is_file() or partial.stat().st_size == 0:
        partial.unlink(missing_ok=True)
        raise HTTPException(status_code=503, detail="Could not remux media file")
    partial.replace(final)
    manager.enforce_cap(keep_name=name)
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
    manager = _manager(request)
    final = await _ensure_file_remux(
        cache_dir=manager.cache_dir,
        episode_id=episode_id,
        audio_index=audio_index,
        source_path=path,
        ffmpeg=ffmpeg,
        manager=manager,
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
