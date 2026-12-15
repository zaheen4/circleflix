"""Built-in browser player streaming.

``GET /api/playback/{episode_id}/tracks`` lists ffprobe audio/subtitle
streams for the episode's resolved file (subtitle items carry a
``convertible`` flag for text codecs). ``GET .../stream.mp4?audio=
<stream index>`` serves a browser-native MP4 directly, otherwise
remuxes the whole file once to a bounded cache file (video stream-copy
+faststart, audio transcoded to AAC) managed by ``StreamCacheManager``
and serves it via ``FileResponse`` so native Range seeking is
frame-accurate. ``GET .../subtitles/{track_index}.vtt`` extracts one
subtitle stream to WebVTT. File resolution reuses
``resolve_episode_file`` exactly like the external-player routes; no
user-supplied paths are accepted.
"""

import asyncio
import json
import logging
import math
import os
import shutil
import sys
import threading
import time
from collections.abc import Iterable
from pathlib import Path
from typing import Any

from fastapi import APIRouter, Depends, HTTPException, Query, Request
from fastapi.responses import FileResponse, Response
from sqlalchemy.orm import Session

from app.api.library import (
    _get_episode,
    _settings_for,
    enforce_open_guards,
    resolve_episode_file,
)
from app.db import get_session, get_session_factory
from app.models import Episode

router = APIRouter(tags=["playback-streaming"])

logger = logging.getLogger(__name__)

#: Ceiling and fallback for the remux cache cap. Without an explicit
#: override the cap is machine-derived (see
#: ``_machine_default_stream_cache_max_bytes``); override with
#: ``CIRCLEFLIX_STREAM_CACHE_MAX_BYTES`` (invalid/<=0 = no override).
DEFAULT_STREAM_CACHE_MAX_BYTES = 10 * 1024 * 1024 * 1024
MIN_STREAM_CACHE_MAX_BYTES = 2 * 1024 * 1024 * 1024
_STREAM_CACHE_MAX_BYTES_ENV = "CIRCLEFLIX_STREAM_CACHE_MAX_BYTES"

#: Subtitle codecs ffmpeg can convert to WebVTT (text-based only;
#: bitmap codecs such as pgssub cannot and report ``convertible`` false).
TEXT_SUBTITLE_CODECS = {"subrip", "ass", "ssa", "mov_text", "webvtt", "text"}


def _stream_cache_max_bytes_from_env() -> int | None:
    raw = os.environ.get(_STREAM_CACHE_MAX_BYTES_ENV)
    if raw is None:
        return None
    try:
        value = int(str(raw).strip())
    except (TypeError, ValueError):
        return None
    return value if value > 0 else None


def _machine_default_stream_cache_max_bytes(cache_dir: Path) -> int:
    """Default cap from free disk: 5% of free space, clamped to
    [MIN_STREAM_CACHE_MAX_BYTES, DEFAULT_STREAM_CACHE_MAX_BYTES].

    Per-machine rather than per-platform constants: a nearly-full
    drive gets the floor instead of a cap it cannot afford, and a
    large drive never exceeds the ceiling. Any probe failure falls
    back to the ceiling.
    """
    probe = Path(cache_dir)
    while not probe.exists() and probe != probe.parent:
        probe = probe.parent
    try:
        free = shutil.disk_usage(probe).free
    except (OSError, RuntimeError, ValueError):
        return DEFAULT_STREAM_CACHE_MAX_BYTES
    candidate = int(free) // 20
    # The floor must never exceed half the free space: on a nearly
    # full disk a fixed 2 GiB floor could itself not fit.
    floor = min(MIN_STREAM_CACHE_MAX_BYTES, int(free) // 2)
    return max(
        floor,
        min(DEFAULT_STREAM_CACHE_MAX_BYTES, candidate),
    )


_TOOL_ENV_VARS = {"ffmpeg": "CIRCLEFLIX_FFMPEG", "ffprobe": "CIRCLEFLIX_FFPROBE"}


def _find_tool(name: str) -> str | None:
    """Resolve ffmpeg/ffprobe: env override -> bundled beside a frozen
    exe -> PATH.

    Bundled layouts staged by packaging: ``<exe_dir>/ffmpeg/<name>``
    (installer/portable ``ffmpeg/`` folder) or ``<exe_dir>/<name>``
    beside the exe. An unresolvable override falls through.
    """
    env_var = _TOOL_ENV_VARS.get(name)
    if env_var:
        override = os.environ.get(env_var, "").strip()
        if override:
            if (hit := shutil.which(override)) is not None:
                return hit
            if Path(override).is_file():
                return override
    exe_name = f"{name}.exe" if os.name == "nt" else name
    if getattr(sys, "frozen", False):
        exe_dir = Path(sys.executable).resolve().parent
        for candidate in (exe_dir / "ffmpeg" / exe_name, exe_dir / exe_name):
            if candidate.is_file():
                return str(candidate)
    return shutil.which(name)


#: Unused remux files older than this are swept (startup + post-remux,
#: never by a background loop). Override with
#: ``CIRCLEFLIX_STREAM_CACHE_MAX_AGE_SECONDS`` (invalid/<=0 = default).
DEFAULT_STREAM_CACHE_MAX_AGE_SECONDS = 7 * 24 * 60 * 60
_STREAM_CACHE_MAX_AGE_SECONDS_ENV = "CIRCLEFLIX_STREAM_CACHE_MAX_AGE_SECONDS"


def _stream_cache_max_age_seconds_from_env() -> int:
    raw = os.environ.get(_STREAM_CACHE_MAX_AGE_SECONDS_ENV)
    if raw is None:
        return DEFAULT_STREAM_CACHE_MAX_AGE_SECONDS
    try:
        value = int(str(raw).strip())
    except (TypeError, ValueError):
        return DEFAULT_STREAM_CACHE_MAX_AGE_SECONDS
    return value if value > 0 else DEFAULT_STREAM_CACHE_MAX_AGE_SECONDS


#: ffprobe results keyed by (path, mtime_ns, size); a changed file re-probes.
_probe_cache: dict[tuple[str, int, int], dict[str, Any]] = {}

#: Per-key locks so concurrent file-remux requests share one ffmpeg run.
_remux_locks: dict[str, asyncio.Lock] = {}
_remux_lock_refs: dict[str, int] = {}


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


class _OutputTooLarge(Exception):
    """Child stdout exceeded the configured cap."""


async def _read_capped(
    proc: asyncio.subprocess.Process, cap_bytes: int, timeout: float
) -> bytes:
    """Read child stdout with a hard cap (subtitle extraction output
    is consumed whole; a pathological stream must not grow memory
    without bound while waiting)."""

    async def _collect() -> bytes:
        assert proc.stdout is not None
        chunks: list[bytes] = []
        total = 0
        while True:
            chunk = await proc.stdout.read(65536)
            if not chunk:
                break
            total += len(chunk)
            if total > cap_bytes:
                raise _OutputTooLarge
            chunks.append(chunk)
        await proc.wait()
        return b"".join(chunks)

    return await asyncio.wait_for(_collect(), timeout=timeout)


class StreamCacheManager:
    """Remux children + cache files for the built-in player.

    Tracks one ffmpeg child per episode (terminated on replace/shutdown)
    and the on-disk remux cache under ``cache_dir``: a byte cap with
    LRU eviction (cache-hit serves touch mtime; watched episodes evict
    before unwatched ones), age expiry for unused files (swept at
    startup and after each remux), per-episode purges for library
    deletion, and a startup sweep of leftover ``*.partial`` files from
    interrupted remuxes. Keys currently being remuxed or served are
    marked active and are never evicted/purged.
    """

    def __init__(
        self,
        cache_dir: Path | None = None,
        max_bytes: int | None = None,
        max_age_seconds: int | None = None,
    ) -> None:
        self.cache_dir = (
            Path(cache_dir)
            if cache_dir is not None
            else Path.cwd() / "state" / "stream-cache"
        )
        env_max_bytes = _stream_cache_max_bytes_from_env()
        if max_bytes is not None and max_bytes > 0:
            self.max_bytes = int(max_bytes)
        elif env_max_bytes is not None:
            self.max_bytes = env_max_bytes
        else:
            self.max_bytes = _machine_default_stream_cache_max_bytes(self.cache_dir)
        if max_age_seconds is not None and max_age_seconds > 0:
            self.max_age_seconds = int(max_age_seconds)
        else:
            self.max_age_seconds = _stream_cache_max_age_seconds_from_env()
        # Keyed by token, not episode: remuxes use "remux:{episode_id}"
        # (one at a time per episode), subtitles use a unique token per
        # extraction so concurrent children never terminate each other.
        self._procs: dict[str, asyncio.subprocess.Process] = {}
        # Background preparation (detached from any single request):
        # cache-name -> task/state, and episode -> latest cache name.
        self._prepare_tasks: dict[str, asyncio.Task] = {}
        self._prepare_state: dict[str, dict[str, Any]] = {}
        self._prepare_by_episode: dict[int, str] = {}
        self._lock = asyncio.Lock()
        # Refcounted (not a set): a key is protected while any remux or
        # serve holds it; released only when the last user finishes.
        self._active_keys: dict[str, int] = {}
        self._active_lock = threading.Lock()
        self._sweep_partials()
        self.sweep_expired()

    # -- active-key tracking (in-flight remux/serve protection) --------
    def mark_active(self, name: str) -> None:
        with self._active_lock:
            self._active_keys[name] = self._active_keys.get(name, 0) + 1

    def unmark_active(self, name: str) -> int:
        """Release one reference; returns how many remain."""
        with self._active_lock:
            remaining = self._active_keys.get(name, 0) - 1
            if remaining > 0:
                self._active_keys[name] = remaining
                return remaining
            self._active_keys.pop(name, None)
            return 0

    def _is_active(self, name: str) -> bool:
        with self._active_lock:
            if self._active_keys.get(name, 0) > 0:
                return True
            # An in-flight remux holds the final .mp4 key while writing
            # its .mp4.partial sibling; treat the partial as active too.
            if name.endswith(".partial"):
                final_name = name[: -len(".partial")]
                return self._active_keys.get(final_name, 0) > 0
            return False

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

    @staticmethod
    def _episode_id_from_name(name: str) -> int | None:
        if not name.startswith("ep"):
            return None
        tail = name[2:].split("-", 1)[0]
        return int(tail) if tail.isdigit() else None

    def sweep_expired(self, keep_name: str | None = None) -> int:
        """Delete unused cache files older than ``max_age_seconds``.

        Returns files removed. The current/active keys are never swept.
        """
        if self.max_age_seconds <= 0:
            return 0
        cutoff_ns = time.time_ns() - self.max_age_seconds * 1_000_000_000
        removed = 0
        for mtime_ns, name, path, _size in self._mp4_entries():
            if mtime_ns >= cutoff_ns or name == keep_name or self._is_active(name):
                continue
            try:
                path.unlink()
            except OSError:
                logger.warning("could not sweep expired cache file %s", path)
                continue
            removed += 1
            self._forget_prepare(name)
            logger.debug("swept expired stream cache %s", name)
        return removed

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

    def _cache_entries(self) -> list[tuple[int, str, Path, int]]:
        """All cache files for cap accounting: finished .mp4 plus
        in-flight .mp4.partial files (active partials are protected
        from eviction by the active-key check, but their bytes count
        toward the total so the cap is honest while remuxing)."""
        entries = self._mp4_entries()
        if self.cache_dir.is_dir():
            for path in self.cache_dir.glob("*.mp4.partial"):
                try:
                    stat = path.stat()
                except OSError:
                    continue
                entries.append((stat.st_mtime_ns, path.name, path, stat.st_size))
        return entries

    def enforce_cap(
        self,
        keep_name: str | None = None,
        watched_episode_ids: Iterable[int] | None = None,
    ) -> None:
        """Sweep expired files, then evict until total cache bytes <= cap.

        Victims go watched-first (a finished episode's remux is the
        least likely to be replayed), then LRU within each group.
        Never evicts ``keep_name`` (the just-added current file) or any
        active (in-flight) key; stops when only those remain, even if
        still over cap.
        """
        self.sweep_expired(keep_name=keep_name)
        entries = self._cache_entries()
        total = sum(size for _mtime, _name, _path, size in entries)
        if total <= self.max_bytes:
            return
        watched = set(watched_episode_ids or ())

        def victim_key(entry: tuple[int, str, Path, int]) -> tuple[int, int]:
            is_watched = self._episode_id_from_name(entry[1]) in watched
            return (0 if is_watched else 1, entry[0])

        victims = [
            entry
            for entry in sorted(entries, key=victim_key)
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
            self._forget_prepare(name)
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
                self._forget_prepare(path.name)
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
                    self._forget_prepare(path.name)
                except OSError:
                    logger.warning("could not purge cache file %s", path)
            return removed
        return sum(self.purge_episode(ep_id) for ep_id in dict.fromkeys(episode_ids))

    # -- child-process registry ------------------------------------------
    def get(self, episode_id: int) -> asyncio.subprocess.Process | None:
        exact = self._procs.get(f"remux:{episode_id}")
        if exact is not None:
            return exact
        prefix = f"remux:ep{episode_id}-"
        for token, proc in self._procs.items():
            if token.startswith(prefix):
                return proc
        return None

    async def _register_token(
        self, token: str, proc: asyncio.subprocess.Process
    ) -> None:
        async with self._lock:
            previous = self._procs.get(token)
            self._procs[token] = proc
        if previous is not None and previous is not proc:
            await _terminate_proc(previous)

    async def register(
        self,
        episode_id: int,
        proc: asyncio.subprocess.Process,
        cache_name: str | None = None,
    ) -> None:
        # Keyed by cache name when known: different-audio remuxes of
        # the same episode must not terminate each other.
        token = f"remux:{cache_name}" if cache_name else f"remux:{episode_id}"
        await self._register_token(token, proc)

    async def register_child(
        self, token: str, proc: asyncio.subprocess.Process
    ) -> None:
        await self._register_token(token, proc)

    async def terminate(self, episode_id: int, cache_name: str | None = None) -> None:
        token = f"remux:{cache_name}" if cache_name else f"remux:{episode_id}"
        async with self._lock:
            proc = self._procs.pop(token, None)
        if proc is not None:
            await _terminate_proc(proc)

    async def retire_child(self, token: str, proc: asyncio.subprocess.Process) -> None:
        async with self._lock:
            if self._procs.get(token) is proc:
                self._procs.pop(token, None)
        await _terminate_proc(proc)

    async def retire(
        self,
        episode_id: int,
        proc: asyncio.subprocess.Process,
        cache_name: str | None = None,
    ) -> None:
        token = f"remux:{cache_name}" if cache_name else f"remux:{episode_id}"
        await self.retire_child(token, proc)

    async def shutdown(self) -> None:
        prepare_tasks = list(self._prepare_tasks.values())
        for task in prepare_tasks:
            task.cancel()
        if prepare_tasks:
            await asyncio.shield(asyncio.gather(*prepare_tasks, return_exceptions=True))
        async with self._lock:
            procs = list(self._procs.values())
            self._procs.clear()
        for proc in procs:
            await _terminate_proc(proc)

    # -- background preparation (detached from request lifecycle) -----
    def _forget_prepare(self, name: str) -> None:
        for key in {name, name.removesuffix(".partial")}:
            self._prepare_state.pop(key, None)
            stale = [ep for ep, n in self._prepare_by_episode.items() if n == key]
            for ep in stale:
                self._prepare_by_episode.pop(ep, None)

    def note_native_done(self, episode_id: int, name: str) -> None:
        self._prepare_by_episode[episode_id] = name
        self._prepare_state[name] = {
            "state": "done",
            "percent": 100.0,
            "eta_seconds": 0,
            "error": None,
        }

    async def start_prepare(
        self,
        *,
        episode_id: int,
        audio_index: int | None,
        source_path: Path,
        ffmpeg: str,
        duration_seconds: float,
    ) -> str:
        """Start (or reuse) a background remux for a cache key.

        Returns the cache file name. The task is owned by the manager,
        not by the calling request, so navigating away does not kill
        the preparation; ``cancel_prepare`` stops it explicitly.
        """
        try:
            stat = source_path.stat()
        except FileNotFoundError as exc:
            raise HTTPException(
                status_code=404, detail="Downloaded file not found on disk"
            ) from exc
        name = _cache_name(episode_id, audio_index, stat)
        self._prepare_by_episode[episode_id] = name
        final = self.cache_dir / name
        existing = self._prepare_tasks.get(name)
        if final.is_file() and final.stat().st_size > 0:
            self.touch_file(final)
            self._prepare_state[name] = {
                "state": "done",
                "percent": 100.0,
                "eta_seconds": 0,
                "error": None,
            }
            return name
        if existing is not None and not existing.done():
            if existing.cancelling() > 0:
                # A cancel is in flight: let it settle instead of
                # reusing the dying task (which would report cancelled
                # for the new preparation).
                await asyncio.shield(asyncio.gather(existing, return_exceptions=True))
                if existing.done():
                    self._prepare_tasks.pop(name, None)
            else:
                return name
        self._prepare_state[name] = {
            "state": "running",
            "percent": 0.0,
            "eta_seconds": None,
            "error": None,
        }
        task = asyncio.get_running_loop().create_task(
            self._run_prepare(
                episode_id=episode_id,
                audio_index=audio_index,
                source_path=source_path,
                ffmpeg=ffmpeg,
                duration_seconds=duration_seconds,
                name=name,
            )
        )
        self._prepare_tasks[name] = task
        return name

    async def _run_prepare(
        self,
        *,
        episode_id: int,
        audio_index: int | None,
        source_path: Path,
        ffmpeg: str,
        duration_seconds: float,
        name: str,
    ) -> None:
        # ETA clock starts at the first ffmpeg progress callback, not
        # at task creation: preparation may wait on the per-key lock
        # behind another remux, and that wait is not processing time.
        started: float | None = None

        def on_progress(processed_seconds: float) -> None:
            nonlocal started
            now = time.monotonic()
            if started is None:
                started = now
            state = self._prepare_state.get(name)
            if state is None:
                return
            if (
                duration_seconds <= 0
                or not math.isfinite(duration_seconds)
                or not math.isfinite(processed_seconds)
            ):
                state.update(percent=None, eta_seconds=None)
                return
            percent = min(100.0, max(0.0, processed_seconds / duration_seconds * 100.0))
            elapsed = max(now - started, 0.001)
            eta = int(elapsed * (100.0 - percent) / percent) if percent > 0 else None
            state.update(percent=round(percent, 1), eta_seconds=eta)

        # The task outlives the triggering request, so it owns a
        # dedicated session instead of borrowing the request's.
        session = get_session_factory()()
        try:
            await _ensure_file_remux(
                cache_dir=self.cache_dir,
                episode_id=episode_id,
                audio_index=audio_index,
                source_path=source_path,
                ffmpeg=ffmpeg,
                manager=self,
                session=session,
                on_progress=on_progress,
            )
            self._prepare_state[name] = {
                "state": "done",
                "percent": 100.0,
                "eta_seconds": 0,
                "error": None,
            }
        except HTTPException as exc:
            self._prepare_state[name] = {
                "state": "error",
                "percent": None,
                "eta_seconds": None,
                "error": str(exc.detail),
            }
        except asyncio.CancelledError:
            self._prepare_state[name] = {
                "state": "cancelled",
                "percent": None,
                "eta_seconds": None,
                "error": None,
            }
            raise
        except Exception:  # noqa: BLE001 - surface as prepare error state
            logger.warning("background prepare failed for %s", name, exc_info=True)
            self._prepare_state[name] = {
                "state": "error",
                "percent": None,
                "eta_seconds": None,
                "error": "Could not prepare this file for browser playback",
            }
        finally:
            session.close()
            self._prepare_tasks.pop(name, None)

    def status_for_name(self, name: str) -> dict[str, Any]:
        idle: dict[str, Any] = {
            "state": "idle",
            "percent": None,
            "eta_seconds": None,
            "error": None,
        }
        final = self.cache_dir / name
        try:
            if final.is_file() and final.stat().st_size > 0:
                return {
                    "state": "done",
                    "percent": 100.0,
                    "eta_seconds": 0,
                    "error": None,
                }
        except OSError:
            pass
        state = self._prepare_state.get(name)
        if state is None:
            return idle
        return {
            "state": state.get("state", "idle"),
            "percent": state.get("percent"),
            "eta_seconds": state.get("eta_seconds"),
            "error": state.get("error"),
        }

    def status_for_episode(self, episode_id: int) -> dict[str, Any]:
        name = self._prepare_by_episode.get(episode_id)
        if name is None:
            return {
                "state": "idle",
                "percent": None,
                "eta_seconds": None,
                "error": None,
            }
        return self.status_for_name(name)

    async def cancel_prepare_name(self, name: str) -> dict[str, Any]:
        """Cancel and await settlement so the returned status is the
        post-cancel state, not the pre-cancel snapshot."""
        task = self._prepare_tasks.get(name)
        if task is not None and not task.done():
            task.cancel()
            await asyncio.shield(asyncio.gather(task, return_exceptions=True))
            # A cancel delivered before the task's first step never
            # enters its try block, so its state would stay "running"
            # and its finally never pops the task registry entry.
            current = self._prepare_state.get(name)
            if current is not None and current.get("state") == "running":
                self._prepare_state[name] = {
                    "state": "cancelled",
                    "percent": None,
                    "eta_seconds": None,
                    "error": None,
                }
            if task.done():
                self._prepare_tasks.pop(name, None)
        return self.status_for_name(name)

    def cancel_prepare(self, episode_id: int) -> bool:
        name = self._prepare_by_episode.get(episode_id)
        if name is None:
            return False
        task = self._prepare_tasks.get(name)
        if task is not None and not task.done():
            task.cancel()
            return True
        return False


def _cache_dir_for_settings(settings: Any) -> Path:
    state_dir = getattr(settings, "state_dir", None)
    base = Path(state_dir) if state_dir else Path.cwd() / "state"
    return base / "stream-cache"


def _manager(request: Request) -> StreamCacheManager:
    manager = getattr(request.app.state, "stream_cache", None)
    if manager is None:
        manager = StreamCacheManager(
            cache_dir=_cache_dir_for_settings(_settings_for(request))
        )
        request.app.state.stream_cache = manager
    return manager


def _resolve(request: Request, session: Session, episode_id: int) -> Path:
    enforce_open_guards(request)
    episode = _get_episode(session, episode_id)
    return resolve_episode_file(session, episode, _settings_for(request))


async def _probe(path: Path) -> dict[str, Any]:
    ffprobe = _find_tool("ffprobe")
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
    except asyncio.CancelledError:
        # Client disconnect/shutdown must not orphan the probe child.
        await asyncio.shield(_terminate_proc(proc))
        raise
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
    # Bound the module-level cache: without this, every changed source
    # file leaves a dead entry behind for the life of the process.
    if len(_probe_cache) >= 1024:
        _probe_cache.clear()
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
    # A remux (or an audio switch on a native file) needs ffmpeg;
    # surface that here with the same detail string the stream route
    # uses, so the UI can show install guidance instead of a codec
    # error after attaching a doomed <video> source.
    if not _is_browser_native(probe) and _find_tool("ffmpeg") is None:
        raise HTTPException(
            status_code=503, detail="ffmpeg is not available on this host"
        )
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


def _evict_other_episode_remuxes(
    cache_dir: Path,
    episode_id: int,
    keep_name: str,
    manager: StreamCacheManager | None = None,
) -> None:
    """Drop this episode's cache files for other keys (same-episode
    replacement; the manager's cap/LRU policy handles cross-episode
    pressure in ``enforce_cap``). Files with active serves/remuxes are
    never dropped, even for the same episode."""
    prefix = f"ep{episode_id}-"
    for candidate in cache_dir.glob(f"{prefix}*.mp4"):
        if candidate.name == keep_name:
            continue
        if manager is not None and manager._is_active(candidate.name):
            continue
        try:
            candidate.unlink()
        except OSError:
            logger.warning("could not evict stale remux %s", candidate)
        else:
            if manager is not None:
                manager._forget_prepare(candidate.name)


def _cache_name(episode_id: int, audio_index: int | None, stat: os.stat_result) -> str:
    audio_key = str(audio_index) if audio_index is not None else "none"
    return f"ep{episode_id}-a{audio_key}-{stat.st_mtime_ns}-{stat.st_size}.mp4"


def _progress_seconds_from_line(line: str) -> float | None:
    """Parse ffmpeg ``-progress`` output: ``out_time_ms`` is (despite
    the name) microseconds of media processed."""
    if not line.startswith("out_time_ms="):
        return None
    try:
        return int(line.split("=", 1)[1].strip()) / 1_000_000
    except ValueError:
        return None


async def _exec_remux(
    cmd: list[str],
    manager: StreamCacheManager | None = None,
    episode_id: int | None = None,
    on_progress: Any = None,
    cache_name: str | None = None,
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
        try:
            await manager.register(episode_id, proc, cache_name)
        except BaseException:
            # Cancellation while registering must not orphan the child.
            await asyncio.shield(_terminate_proc(proc))
            raise
    pump_task: asyncio.Task | None = None
    if on_progress is not None:
        # ffmpeg -progress pipe:2 writes progress blocks to stderr;
        # pump them concurrently (communicate() would own stderr).
        async def _pump_stderr() -> None:
            assert proc.stderr is not None
            async for raw_line in proc.stderr:
                processed = _progress_seconds_from_line(
                    raw_line.decode("utf-8", errors="replace")
                )
                if processed is not None:
                    on_progress(processed)

        pump_task = asyncio.create_task(_pump_stderr())
    try:
        if pump_task is not None:
            await proc.wait()
        else:
            await proc.communicate()
    except asyncio.CancelledError:
        # Client disconnect / shutdown cancelled the request: kill the
        # child explicitly (communicate() cancellation alone can leave
        # it running), then propagate. Shielded: repeated cancellation
        # delivery (ASGI scopes) must not interrupt the reaping wait.
        await asyncio.shield(_terminate_proc(proc))
        raise
    finally:
        if pump_task is not None:
            pump_task.cancel()
            await asyncio.shield(asyncio.gather(pump_task, return_exceptions=True))
        if registered:
            assert manager is not None and episode_id is not None
            await asyncio.shield(manager.retire(episode_id, proc, cache_name))
    return int(proc.returncode) if proc.returncode is not None else -1


async def _ensure_file_remux(
    *,
    cache_dir: Path,
    episode_id: int,
    audio_index: int | None,
    source_path: Path,
    ffmpeg: str,
    manager: StreamCacheManager,
    watched_episode_ids: Iterable[int] | None = None,
    session: Session | None = None,
    on_progress: Any = None,
) -> Path:
    try:
        stat = source_path.stat()
    except FileNotFoundError as exc:
        raise HTTPException(
            status_code=404, detail="Downloaded file not found on disk"
        ) from exc
    name = _cache_name(episode_id, audio_index, stat)
    final = cache_dir / name
    partial = cache_dir / (name + ".partial")
    if final.is_file() and final.stat().st_size > 0:
        manager.touch_file(final)  # LRU: cache-hit serve refreshes mtime
        return final
    lock = _remux_locks.setdefault(name, asyncio.Lock())
    _remux_lock_refs[name] = _remux_lock_refs.get(name, 0) + 1
    try:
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
                    watched_episode_ids=watched_episode_ids,
                    session=session,
                    on_progress=on_progress,
                )
            finally:
                manager.unmark_active(name)
    finally:
        # Drop the per-key lock once nobody is using it, so the map
        # does not grow one entry per cache key for the process life.
        remaining = _remux_lock_refs.get(name, 1) - 1
        if remaining > 0:
            _remux_lock_refs[name] = remaining
        else:
            _remux_lock_refs.pop(name, None)
            if not lock.locked():
                _remux_locks.pop(name, None)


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
    manager: StreamCacheManager,
    watched_episode_ids: Iterable[int] | None = None,
    session: Session | None = None,
    on_progress: Any = None,
) -> Path:
    _evict_other_episode_remuxes(cache_dir, episode_id, name, manager)
    # Preflight: the remux output is roughly the source size (video is
    # stream-copied), so refuse early when the cache disk cannot hold
    # it plus a safety margin, instead of filling the disk mid-remux.
    try:
        source_size = source_path.stat().st_size
        probe_dir = cache_dir
        while not probe_dir.exists() and probe_dir != probe_dir.parent:
            probe_dir = probe_dir.parent
        free_bytes = shutil.disk_usage(probe_dir).free
    except OSError:
        source_size = 0
        free_bytes = None
    if free_bytes is not None and free_bytes < source_size + 256 * 1024 * 1024:
        raise HTTPException(
            status_code=507,
            detail="Not enough free disk space to prepare this file for browser playback",
        )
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
    if on_progress is not None:
        cmd += ["-progress", "pipe:2"]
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
        returncode = await _exec_remux(
            cmd, manager, episode_id, on_progress, cache_name=name
        )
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
    if watched_episode_ids is None and session is not None:
        # Only a real remux needs the watched set for eviction order;
        # cache-hit serves never pay this query.
        watched_episode_ids = {
            int(ep_id)
            for (ep_id,) in session.query(Episode.id)
            .filter(Episode.watched_at.is_not(None))
            .all()
        }
    manager.enforce_cap(keep_name=name, watched_episode_ids=watched_episode_ids)
    return final


def _release_cached_file(manager: StreamCacheManager, path: Path) -> None:
    """Release one serve reference when its response finishes.

    Oversized files (larger than the whole cap) are deliberately
    retained after serving: browser playback issues sequential Range
    requests whose refcount transiently reaches zero between them, so
    deleting at release would pull the file mid-playback. Cap
    enforcement on the next remux evicts them as ordinary LRU victims.
    """
    manager.unmark_active(path.name)


class _ServingFileResponse(FileResponse):
    """FileResponse that releases the cache serve reference in a
    ``finally`` around the actual send.

    Starlette's ``BackgroundTask`` only runs after a successful send,
    so an exception or cancellation during sending would leak the
    reference forever (the file could then never be evicted). The
    ``finally`` here runs on every path, exactly once.
    """

    def __init__(
        self,
        *args: Any,
        manager: StreamCacheManager,
        **kwargs: Any,
    ) -> None:
        super().__init__(*args, **kwargs)
        self._manager = manager
        self._released = False

    async def __call__(self, scope: Any, receive: Any, send: Any) -> None:
        path = Path(self.path)
        try:
            await super().__call__(scope, receive, send)
        finally:
            # Idempotent: a second invocation must not steal another
            # serve's reference by releasing twice.
            if not self._released:
                self._released = True
                _release_cached_file(self._manager, path)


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
    # Validate/select audio before the native fast path: an invalid
    # index must 422, and a non-default selection on a native file
    # must remux (a <video> element cannot switch embedded MP4 audio).
    audio_stream = _pick_audio(probe, audio)
    audio_index = (
        int(audio_stream.get("index") or 0) if audio_stream is not None else None
    )
    default_stream = _pick_audio(probe, None)
    default_index = (
        int(default_stream.get("index") or 0) if default_stream is not None else None
    )
    if _is_browser_native(probe) and (audio is None or audio_index == default_index):
        return FileResponse(path, media_type="video/mp4")
    ffmpeg = _find_tool("ffmpeg")
    if ffmpeg is None:
        raise HTTPException(
            status_code=503, detail="ffmpeg is not available on this host"
        )
    manager = _manager(request)
    final = await _ensure_file_remux(
        cache_dir=manager.cache_dir,
        episode_id=episode_id,
        audio_index=audio_index,
        source_path=path,
        ffmpeg=ffmpeg,
        manager=manager,
        session=session,
    )
    # Hold a serve reference until the response has been fully sent so
    # cap/purge/eviction cannot unlink the file under this client.
    # Construct first, mark after: a constructor failure must not leak
    # a reference that no response will ever release.
    response = _ServingFileResponse(
        final,
        media_type="video/mp4",
        manager=manager,
    )
    manager.mark_active(final.name)
    return response


@router.post("/api/playback/{episode_id}/prepare")
async def prepare_episode_file(
    episode_id: int,
    request: Request,
    session: Session = Depends(get_session),
    audio: int | None = Query(None),
) -> dict[str, Any]:
    """Start (or reuse) a background remux so the player can show
    progress and survive navigation, instead of blocking the stream
    request for the whole remux. Native files need no preparation."""
    path = _resolve(request, session, episode_id)
    probe = await _probe(path)
    audio_stream = _pick_audio(probe, audio)
    audio_index = (
        int(audio_stream.get("index") or 0) if audio_stream is not None else None
    )
    default_stream = _pick_audio(probe, None)
    default_index = (
        int(default_stream.get("index") or 0) if default_stream is not None else None
    )
    manager = _manager(request)
    if _is_browser_native(probe) and (audio is None or audio_index == default_index):
        manager.note_native_done(
            episode_id, _cache_name(episode_id, audio_index, path.stat())
        )
        return {
            "state": "done",
            "percent": 100.0,
            "eta_seconds": 0,
            "error": None,
            "native": True,
        }
    ffmpeg = _find_tool("ffmpeg")
    if ffmpeg is None:
        raise HTTPException(
            status_code=503, detail="ffmpeg is not available on this host"
        )
    fmt = probe.get("format")
    duration = 0.0
    if isinstance(fmt, dict):
        try:
            duration = float(fmt.get("duration") or 0)
        except (TypeError, ValueError):
            duration = 0.0
    name = await manager.start_prepare(
        episode_id=episode_id,
        audio_index=audio_index,
        source_path=path,
        ffmpeg=ffmpeg,
        duration_seconds=duration,
    )
    return {**manager.status_for_name(name), "native": False}


async def _prepare_target(
    request: Request,
    session: Session,
    episode_id: int,
    audio: int | None,
) -> tuple[Path, dict[str, Any], int | None, int | None]:
    """Resolve (path, probe, requested audio index, default index)."""
    path = _resolve(request, session, episode_id)
    probe = await _probe(path)
    audio_stream = _pick_audio(probe, audio)
    audio_index = (
        int(audio_stream.get("index") or 0) if audio_stream is not None else None
    )
    default_stream = _pick_audio(probe, None)
    default_index = (
        int(default_stream.get("index") or 0) if default_stream is not None else None
    )
    return path, probe, audio_index, default_index


@router.get("/api/playback/{episode_id}/prepare-status")
async def prepare_status(
    episode_id: int,
    request: Request,
    session: Session = Depends(get_session),
    audio: int | None = Query(None),
) -> dict[str, Any]:
    path, probe, audio_index, default_index = await _prepare_target(
        request, session, episode_id, audio
    )
    manager = _manager(request)
    name = _cache_name(episode_id, audio_index, path.stat())
    status = manager.status_for_name(name)
    if (
        status["state"] == "idle"
        and _is_browser_native(probe)
        and (audio is None or audio_index == default_index)
    ):
        manager.note_native_done(episode_id, name)
        return {
            "state": "done",
            "percent": 100.0,
            "eta_seconds": 0,
            "error": None,
        }
    return status


@router.delete("/api/playback/{episode_id}/prepare")
async def cancel_prepare(
    episode_id: int,
    request: Request,
    session: Session = Depends(get_session),
    audio: int | None = Query(None),
) -> dict[str, Any]:
    path, _probe_data, audio_index, _default_index = await _prepare_target(
        request, session, episode_id, audio
    )
    name = _cache_name(episode_id, audio_index, path.stat())
    return await _manager(request).cancel_prepare_name(name)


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
    ffmpeg = _find_tool("ffmpeg")
    if ffmpeg is None:
        raise HTTPException(
            status_code=503, detail="ffmpeg is not available on this host"
        )
    cmd = [
        ffmpeg,
        "-v",
        "error",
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
    manager = _manager(request)
    # Unique per-extraction token: subtitle children must never
    # terminate (or be terminated by) a same-episode remux child.
    token = f"subs:{episode_id}:{id(proc)}"
    try:
        await manager.register_child(token, proc)
        try:
            out = await _read_capped(proc, 2 * 1024 * 1024, timeout=120)
        except TimeoutError as exc:
            await _terminate_proc(proc)
            raise HTTPException(
                status_code=422,
                detail="Could not convert subtitle track to WebVTT",
            ) from exc
        except _OutputTooLarge as exc:
            await _terminate_proc(proc)
            raise HTTPException(
                status_code=422,
                detail="Could not convert subtitle track to WebVTT",
            ) from exc
    finally:
        # Retire terminates/reaps on every path (including
        # cancellation, which now propagates after this finally).
        await asyncio.shield(manager.retire_child(token, proc))
    if proc.returncode != 0 or not out.lstrip().startswith(b"WEBVTT"):
        raise HTTPException(
            status_code=422,
            detail="Could not convert subtitle track to WebVTT",
        )
    return Response(content=out, media_type="text/vtt")
