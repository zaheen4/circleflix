"""Host playback sessions: spawn a local player and track progress.

One tracked session at a time. ``play()`` terminates any previous tracked
session first (SIGTERM, up to ``terminate_timeout`` grace, then kill),
finalizes its progress from the last polled position, and spawns the new
player — VLC (HTTP status polling) or mpv (IPC socket polling) — resuming
from the saved progress when it is inside the valid window. A poll's
position is persisted only when attributable to the session's current
episode (mapped player current-item key, or the keyless fallback in
``_apply_poll``); unattributable/shutdown-artifact polls never overwrite
the current episode's progress. With no usable
player (``player=none``, auto-detection misses, or the binary is absent) it
falls back to the legacy ``xdg-open`` launch and tracks nothing.

Spawn and position-fetching are injectable seams (``spawn_fn``,
``vlc_status_fetcher``, ``mpv_position_fetcher``, ``which_fn``,
``mime_query_fn``) so tests run fully offline with fakes. Poll failures are
logged and swallowed: playback bookkeeping never crashes the server.
"""

import asyncio
import json
import logging
import secrets
import shutil
import socket
import subprocess
import tempfile
import xml.etree.ElementTree as ET
from collections.abc import Callable
from dataclasses import dataclass, field
from datetime import datetime, timezone
from pathlib import Path
from urllib.parse import unquote, urlsplit

import httpx

from app.config import Settings
from app.db import get_session_factory
from app.models import Episode

logger = logging.getLogger(__name__)

RESUME_MIN_SECONDS = 30
WATCHED_FRACTION = 0.92
PERSIST_MIN_DELTA_SECONDS = 5
# A mapped change to another playlist episode is accepted as genuine
# advancement when the new episode's reported position is plausible for a
# just-started/resumed next file (within this slack of its saved DB
# progress) or the previous episode is essentially finished; otherwise the
# poll is treated as a shutdown/next-item artifact and discarded.
ADVANCE_NEW_POSITION_SLACK_SECONDS = 60
# I1 sustained-change rule: a mapped poll to a different episode that
# fails the plausibility gates above does not advance on its own (it may
# be a shutdown/next-item artifact), but that rejection must not deadlock
# the session. After this many CONSECUTIVE mapped polls to the same
# different episode, the change is accepted as genuine advancement
# regardless of the plausibility gates. Polls attributed to the current
# episode reset the count; unmapped/keyless-unattributable polls neither
# count nor reset (they carry no episode evidence).
ADVANCE_SUSTAINED_POLLS = 2
# Positions beyond the player-reported length (plus this tolerance) are
# stale/transitional readings (e.g. the previous item's clock right after
# a track switch) and are never attributed.
MAX_POSITION_OVERRUN_SECONDS = 10


def compute_resume_seconds(progress_seconds, runtime_seconds) -> int:
    """Resume point: saved progress only when it is worth resuming from."""
    progress = int(progress_seconds or 0)
    if progress < RESUME_MIN_SECONDS:
        return 0
    if runtime_seconds and progress >= WATCHED_FRACTION * runtime_seconds:
        return 0
    return progress


def _default_mime_query(mimetype: str) -> str:
    try:
        out = subprocess.run(
            ["xdg-mime", "query", "default", mimetype],
            capture_output=True,
            text=True,
            timeout=5,
        )
    except (OSError, subprocess.TimeoutExpired):
        return ""
    return (out.stdout or "").strip()


def detect_player(preference, *, which_fn=None, mime_query_fn=None):
    """Resolve the configured preference to ``(mode, binary)``.

    ``mode`` is ``"vlc"``/``"mpv"`` with a ``which``-resolved binary, or
    ``(None, None)`` for fallback mode (preference ``none``, auto-detection
    miss, or the named binary missing from PATH).
    """
    which_fn = which_fn or shutil.which
    pref = str(preference or "auto").strip().lower()
    if pref == "none":
        return None, None
    if pref in ("vlc", "mpv"):
        binary = which_fn(pref)
        return (pref, binary) if binary else (None, None)
    mime_query_fn = mime_query_fn or _default_mime_query
    detected = None
    for mimetype in ("video/x-matroska", "video/mp4"):
        try:
            value = (mime_query_fn(mimetype) or "").lower()
        except Exception:  # noqa: BLE001 - detection never blocks playback
            logger.debug("xdg-mime query failed for %s", mimetype, exc_info=True)
            value = ""
        if "vlc" in value:
            detected = "vlc"
            break
        if "mpv" in value:
            detected = "mpv"
            break
    if detected is None:
        return None, None
    binary = which_fn(detected)
    return (detected, binary) if binary else (None, None)


def _free_loopback_port() -> int:
    with socket.socket(socket.AF_INET, socket.SOCK_STREAM) as sock:
        sock.bind(("127.0.0.1", 0))
        return int(sock.getsockname()[1])


async def _default_spawn(argv) -> asyncio.subprocess.Process:
    return await asyncio.create_subprocess_exec(
        *argv,
        stdout=asyncio.subprocess.DEVNULL,
        stderr=asyncio.subprocess.DEVNULL,
    )


def _vlc_current_key_from_status(root):
    """Current-item identifier from status.xml: the ``filename`` info
    value (basename only, verified live against VLC 3.0.24)."""
    for info_el in root.findall(".//info"):
        if info_el.get("name") == "filename" and info_el.text:
            return info_el.text.strip()
    return None


def _vlc_current_key_from_playlist(root):
    """Current-item full path from playlist.xml: the leaf marked
    ``current="current"`` carries its ``uri`` (verified live)."""
    for leaf in root.findall(".//leaf"):
        if leaf.get("current") == "current":
            uri = leaf.get("uri") or ""
            if uri:
                return unquote(urlsplit(uri).path) or uri
            name = leaf.get("name") or ""
            return name or None
    return None


async def _default_vlc_status_fetcher(session):
    """Fetch (position, length, current_key) from the VLC HTTP API.

    The current-item key prefers playlist.xml's current-leaf URI (exact
    path) and falls back to status.xml's filename info (basename). Both
    were verified live against the installed VLC 3.0.24 with a
    two-file playlist (filename info and current leaf both advance).
    """
    base = f"http://127.0.0.1:{session.port}/requests"
    async with httpx.AsyncClient(timeout=3.0) as client:
        response = await client.get(
            f"{base}/status.xml", auth=("", session.password or "")
        )
        response.raise_for_status()
        root = ET.fromstring(response.text)
        current_key = None
        try:
            playlist_response = await client.get(
                f"{base}/playlist.xml", auth=("", session.password or "")
            )
            playlist_response.raise_for_status()
            current_key = _vlc_current_key_from_playlist(
                ET.fromstring(playlist_response.text)
            )
        except Exception:  # noqa: BLE001 - status filename is the fallback
            logger.debug("VLC playlist.xml fetch failed; using status filename", exc_info=True)
        if current_key is None:
            current_key = _vlc_current_key_from_status(root)
    position = length = None
    time_el = root.find(".//time")
    if time_el is not None and time_el.text:
        position = int(float(time_el.text))
    length_el = root.find(".//length")
    if length_el is not None and length_el.text:
        length = int(float(length_el.text))
    return position, length, current_key


async def _default_mpv_position_fetcher(session):
    reader, writer = await asyncio.wait_for(
        asyncio.open_unix_connection(session.socket_path), timeout=3.0
    )
    try:
        writer.write(b'{"command": ["get_property", "time-pos"], "request_id": 1}\n')
        writer.write(b'{"command": ["get_property", "duration"], "request_id": 2}\n')
        writer.write(b'{"command": ["get_property", "playlist-pos"], "request_id": 3}\n')
        writer.write(b'{"command": ["get_property", "path"], "request_id": 4}\n')
        await writer.drain()
        position = duration = None
        playlist_pos = None
        current_path = None
        # mpv answers in request order, so once time-pos/duration have
        # arrived the playlist-pos/path replies are already buffered;
        # drain them with short reads without blocking the core pair.
        while position is None or duration is None:
            line = await asyncio.wait_for(reader.readline(), timeout=3.0)
            if not line:
                break
            try:
                payload = json.loads(line)
            except ValueError:
                continue
            data = payload.get("data")
            if data is None:
                continue
            if payload.get("request_id") == 1:
                position = float(data)
            elif payload.get("request_id") == 2:
                duration = float(data)
            elif payload.get("request_id") == 3:
                playlist_pos = int(data)
            elif payload.get("request_id") == 4:
                current_path = str(data)
        for _ in range(2):
            if current_path is not None and playlist_pos is not None:
                break
            try:
                line = await asyncio.wait_for(reader.readline(), timeout=0.2)
            except (TimeoutError, asyncio.TimeoutError):
                break
            if not line:
                break
            try:
                payload = json.loads(line)
            except ValueError:
                continue
            data = payload.get("data")
            if data is None:
                continue
            if payload.get("request_id") == 3:
                playlist_pos = int(data)
            elif payload.get("request_id") == 4:
                current_path = str(data)
        # Prefer the exact path (maps to an episode by dest_path);
        # fall back to the playlist index.
        current_key = current_path if current_path is not None else playlist_pos
        return position, duration, current_key
    finally:
        writer.close()
        try:
            await writer.wait_closed()
        except Exception:  # noqa: BLE001 - socket cleanup is best-effort
            pass


@dataclass(frozen=True)
class PlayResult:
    mode: str  # "vlc" | "mpv" | "fallback"
    episode_id: int
    resumed_from: int


@dataclass(frozen=True)
class PlaylistPlayResult:
    mode: str  # "vlc" | "mpv" | "fallback"
    episode_ids: list[int]
    player_episodes_started: int
    episode_id: int  # first (starting) episode
    resumed_from: int


@dataclass
class PlaybackSession:
    episode_id: int
    player: str  # "vlc" | "mpv"
    proc: object
    started_at: datetime
    last_position: float | None = None
    runtime_seconds: int | None = None
    password: str | None = None
    port: int | None = None
    socket_path: str | None = None
    poll_task: asyncio.Task | None = None
    wait_task: asyncio.Task | None = None
    finalized: bool = False
    last_db_position: float | None = None
    last_db_runtime: int | None = None
    # Playlist sessions: parallel episode ids/paths in play order;
    # episode_id always names the CURRENT item. Single-episode
    # sessions carry a one-item playlist ([episode_id], index 0).
    playlist_episode_ids: list[int] = field(default_factory=list)
    playlist_paths: list[str] = field(default_factory=list)
    playlist_index: int = 0
    # Sustained-change advancement tracking (see ADVANCE_SUSTAINED_POLLS):
    # playlist index of a plausible-rejected mapped poll, and how many
    # consecutive mapped polls have named that same different episode.
    pending_advance_index: int | None = None
    pending_advance_count: int = 0


class PlaybackService:
    """Single tracked host-playback session with progress persistence."""

    def __init__(
        self,
        settings: Settings | None = None,
        *,
        session_factory=None,
        spawn_fn=None,
        vlc_status_fetcher=None,
        mpv_position_fetcher=None,
        which_fn=None,
        mime_query_fn=None,
        poll_interval: float = 5.0,
        terminate_timeout: float = 5.0,
        on_episode_watched: Callable[[int], None] | None = None,
    ) -> None:
        self.settings = settings
        if session_factory is not None:
            self._session_factory = session_factory
        elif settings is not None:
            self._session_factory = lambda: get_session_factory(settings)()
        else:
            self._session_factory = lambda: get_session_factory()()
        self.spawn_fn = spawn_fn or _default_spawn
        self.vlc_status_fetcher = vlc_status_fetcher or _default_vlc_status_fetcher
        self.mpv_position_fetcher = mpv_position_fetcher or _default_mpv_position_fetcher
        self.which_fn = which_fn or shutil.which
        self.mime_query_fn = mime_query_fn or _default_mime_query
        self.poll_interval = poll_interval
        self.terminate_timeout = terminate_timeout
        # Optional keep-next hook: invoked (best-effort, after commit)
        # with the episode id exactly when finalization transitions an
        # episode to watched. Injected at app creation in main.py.
        self.on_episode_watched = on_episode_watched
        self._session: PlaybackSession | None = None
        self._lock: asyncio.Lock | None = None
        self._lock_loop: asyncio.AbstractEventLoop | None = None

    # ------------------------------------------------------------- registry

    def _get_lock(self) -> asyncio.Lock:
        loop = asyncio.get_running_loop()
        if self._lock is None or self._lock_loop is not loop:
            self._lock = asyncio.Lock()
            self._lock_loop = loop
        return self._lock

    @property
    def active_session(self) -> PlaybackSession | None:
        return self._session

    def active(self) -> dict | None:
        """Snapshot of the tracked session (last polled values, no fetch)."""
        session = self._session
        if session is None:
            return None
        playlist_ids = list(session.playlist_episode_ids) or [session.episode_id]
        index = session.playlist_index
        if session.episode_id in playlist_ids:
            index = playlist_ids.index(session.episode_id)
        return {
            "episode_id": session.episode_id,
            "player": session.player,
            "position_seconds": (
                int(session.last_position) if session.last_position is not None else None
            ),
            "runtime_seconds": session.runtime_seconds,
            "started_at": session.started_at.isoformat(),
            "playlist_episode_ids": playlist_ids,
            "playlist_index": index,
        }

    def _player_preference(self) -> str:
        return str(getattr(self.settings, "player", "auto") or "auto")

    # ------------------------------------------------------------------ play

    async def play(self, episode_id: int, path) -> PlayResult:
        """Start playback for ``episode_id`` at the already-resolved ``path``.

        Guards/file resolution are the caller's job (the endpoint mirrors
        ``/open``); this service reads progress/runtime from the DB.
        """
        async with self._get_lock():
            if self._session is not None:
                await self._stop_session(self._session)

            progress_seconds = 0
            runtime_seconds = None
            db_session = self._session_factory()
            try:
                episode = db_session.get(Episode, episode_id)
                if episode is None:
                    raise LookupError(f"Episode {episode_id} not found")
                progress_seconds = int(episode.progress_seconds or 0)
                runtime_seconds = episode.runtime_seconds
            finally:
                db_session.close()

            resume = compute_resume_seconds(progress_seconds, runtime_seconds)
            mode, binary = detect_player(
                self._player_preference(),
                which_fn=self.which_fn,
                mime_query_fn=self.mime_query_fn,
            )

            if mode is None:
                await self.spawn_fn(["xdg-open", str(path)])
                return PlayResult(
                    mode="fallback", episode_id=episode_id, resumed_from=resume
                )

            if mode == "vlc":
                port = _free_loopback_port()
                password = secrets.token_urlsafe(16)
                argv = [
                    binary,
                    "--extraintf",
                    "http",
                    "--http-host=127.0.0.1",
                    f"--http-port={port}",
                    f"--http-password={password}",
                    *(["--start-time", str(resume)] if resume else []),
                    # CircleFlix DB progress is the resume source of truth;
                    # disable Qt continue-playback so VLC does not seek
                    # (next) files to positions from standalone-VLC history.
                    "--qt-continue=0",
                    # Force an independent instance: with VLC's default
                    # one-instance behaviour a second spawn forwards the
                    # file to an already-running untracked VLC (no HTTP
                    # interface) and exits 0 before the first poll.
                    "--no-one-instance",
                    "--",
                    str(path),
                ]
                proc = await self.spawn_fn(argv)
                session = PlaybackSession(
                    episode_id=episode_id,
                    player="vlc",
                    proc=proc,
                    started_at=datetime.now(timezone.utc),
                    runtime_seconds=runtime_seconds,
                    password=password,
                    port=port,
                    last_db_position=float(progress_seconds),
                    last_db_runtime=runtime_seconds,
                    playlist_episode_ids=[episode_id],
                    playlist_paths=[str(path)],
                    playlist_index=0,
                )
            else:  # mpv
                token = secrets.token_urlsafe(8)
                socket_path = str(
                    Path(tempfile.gettempdir()) / f"circleflix-mpv-{token}.sock"
                )
                argv = [
                    binary,
                    f"--input-ipc-server={socket_path}",
                    # mpv 0.42 rejects a "1724s" suffix on --start (fatal);
                    # plain integer seconds is the verified-working form.
                    *([f"--start={int(resume)}"] if resume else []),
                    str(path),
                ]
                proc = await self.spawn_fn(argv)
                session = PlaybackSession(
                    episode_id=episode_id,
                    player="mpv",
                    proc=proc,
                    started_at=datetime.now(timezone.utc),
                    runtime_seconds=runtime_seconds,
                    socket_path=socket_path,
                    last_db_position=float(progress_seconds),
                    last_db_runtime=runtime_seconds,
                    playlist_episode_ids=[episode_id],
                    playlist_paths=[str(path)],
                    playlist_index=0,
                )

            self._session = session
            session.poll_task = asyncio.create_task(self._poll_loop(session))
            return PlayResult(mode=mode, episode_id=episode_id, resumed_from=resume)

    async def play_playlist(self, items) -> PlaylistPlayResult:
        """Start ONE tracked player process playing ``items`` — a list of
        ``(episode_id, path)`` in play order — as its native playlist
        (mpv: all files after the options; VLC: all files after ``--``).
        The poll loop maps the player's current item back to an episode
        and finalizes the previous episode when the current item changes.
        Fallback (no player) opens only the first file with xdg-open.
        """
        items = [(int(episode_id), str(path)) for episode_id, path in items]
        if not items:
            raise ValueError("playlist playback needs at least one episode")
        episode_ids = [episode_id for episode_id, _path in items]
        paths = [path for _episode_id, path in items]
        async with self._get_lock():
            if self._session is not None:
                await self._stop_session(self._session)

            progress_seconds = 0
            runtime_seconds = None
            db_session = self._session_factory()
            try:
                episode = db_session.get(Episode, items[0][0])
                if episode is None:
                    raise LookupError(f"Episode {items[0][0]} not found")
                progress_seconds = int(episode.progress_seconds or 0)
                runtime_seconds = episode.runtime_seconds
            finally:
                db_session.close()

            resume = compute_resume_seconds(progress_seconds, runtime_seconds)
            mode, binary = detect_player(
                self._player_preference(),
                which_fn=self.which_fn,
                mime_query_fn=self.mime_query_fn,
            )

            if mode is None:
                await self.spawn_fn(["xdg-open", paths[0]])
                return PlaylistPlayResult(
                    mode="fallback",
                    episode_ids=episode_ids,
                    player_episodes_started=1,
                    episode_id=items[0][0],
                    resumed_from=resume,
                )

            common = dict(
                episode_id=items[0][0],
                started_at=datetime.now(timezone.utc),
                runtime_seconds=runtime_seconds,
                last_db_position=float(progress_seconds),
                last_db_runtime=runtime_seconds,
                playlist_episode_ids=episode_ids,
                playlist_paths=paths,
                playlist_index=0,
            )
            if mode == "vlc":
                port = _free_loopback_port()
                password = secrets.token_urlsafe(16)
                argv = [
                    binary,
                    "--extraintf",
                    "http",
                    "--http-host=127.0.0.1",
                    f"--http-port={port}",
                    f"--http-password={password}",
                    *(["--start-time", str(resume)] if resume else []),
                    # CircleFlix DB progress is the resume source of truth;
                    # disable Qt continue-playback so VLC does not seek
                    # (next) files to positions from standalone-VLC history.
                    "--qt-continue=0",
                    # Independent instance (see single-play note): avoids
                    # forwarding-and-exiting into an untracked VLC.
                    "--no-one-instance",
                    "--",
                    *paths,
                ]
                proc = await self.spawn_fn(argv)
                session = PlaybackSession(
                    player="vlc", proc=proc, password=password, port=port, **common
                )
            else:  # mpv
                token = secrets.token_urlsafe(8)
                socket_path = str(
                    Path(tempfile.gettempdir()) / f"circleflix-mpv-{token}.sock"
                )
                argv = [
                    binary,
                    f"--input-ipc-server={socket_path}",
                    # Plain integer seconds only (see single-play note).
                    *([f"--start={int(resume)}"] if resume else []),
                    *paths,
                ]
                proc = await self.spawn_fn(argv)
                session = PlaybackSession(
                    player="mpv", proc=proc, socket_path=socket_path, **common
                )

            self._session = session
            session.poll_task = asyncio.create_task(self._poll_loop(session))
            return PlaylistPlayResult(
                mode=mode,
                episode_ids=episode_ids,
                player_episodes_started=len(items),
                episode_id=items[0][0],
                resumed_from=resume,
            )

    async def shutdown(self) -> None:
        """Stop the tracked session (if any): cancel polling, terminate the
        player, finalize progress, clean up the mpv socket. Never raises."""
        async with self._get_lock():
            if self._session is not None:
                await self._stop_session(self._session)

    # ------------------------------------------------------------ termination

    async def _stop_session(self, session: PlaybackSession) -> None:
        poll_task = session.poll_task
        if (
            poll_task is not None
            and not poll_task.done()
            and asyncio.current_task() is not poll_task
        ):
            poll_task.cancel()
            await asyncio.gather(poll_task, return_exceptions=True)

        proc = session.proc
        if proc is not None and getattr(proc, "returncode", None) is None:
            try:
                proc.terminate()
            except Exception:  # noqa: BLE001 - termination is best-effort
                logger.warning("playback terminate failed", exc_info=True)
            try:
                await asyncio.wait_for(proc.wait(), timeout=self.terminate_timeout)
            except (TimeoutError, asyncio.TimeoutError):
                try:
                    proc.kill()
                except Exception:  # noqa: BLE001
                    logger.warning("playback kill failed", exc_info=True)
                try:
                    await asyncio.wait_for(
                        proc.wait(), timeout=self.terminate_timeout
                    )
                except Exception:  # noqa: BLE001 - nothing more we can do
                    logger.warning(
                        "playback process did not exit after kill", exc_info=True
                    )
            except Exception:  # noqa: BLE001
                logger.warning("playback wait failed", exc_info=True)

        wait_task = session.wait_task
        if wait_task is not None and not wait_task.done():
            wait_task.cancel()
            await asyncio.gather(wait_task, return_exceptions=True)

        self._finalize_session(session)
        if session.socket_path:
            try:
                Path(session.socket_path).unlink(missing_ok=True)
            except OSError:
                logger.debug("mpv socket cleanup failed", exc_info=True)
        if self._session is session:
            self._session = None

    # --------------------------------------------------------------- polling

    async def _fetch_position(self, session: PlaybackSession):
        """Normalize a fetcher result to (position, runtime, current_key).

        Fetchers may return a 2-tuple (position, runtime) — current_key
        is then None and playlist advancement is impossible (single-
        episode tracking) — or a 3-tuple whose third element identifies
        the player's current item: an mpv ``path``/playlist index or a
        VLC filename/path.
        """
        fetcher = (
            self.vlc_status_fetcher
            if session.player == "vlc"
            else self.mpv_position_fetcher
        )
        result = await fetcher(session)
        position = result[0] if len(result) > 0 else None
        runtime = result[1] if len(result) > 1 else None
        current_key = result[2] if len(result) > 2 else None
        return (
            float(position) if position is not None else None,
            int(runtime) if runtime else None,
            current_key,
        )

    def _map_playlist_index(self, session: PlaybackSession, current_key) -> int | None:
        """Map a player current-item key to a playlist index: an int is
        an mpv playlist-pos; a string is matched exactly against the
        playlist paths, then by unique basename (VLC status filename)."""
        paths = session.playlist_paths or []
        if not paths:
            return None
        if isinstance(current_key, bool):
            return None
        if isinstance(current_key, int):
            return current_key if 0 <= current_key < len(paths) else None
        if isinstance(current_key, str) and current_key:
            candidates = [current_key, unquote(current_key)]
            for candidate in candidates:
                normalized = str(Path(candidate))
                if normalized in paths:
                    return paths.index(normalized)
                if candidate in paths:
                    return paths.index(candidate)
            wanted = Path(unquote(current_key)).name
            matches = [
                idx for idx, path in enumerate(paths)
                if Path(path).name == wanted
            ]
            if len(matches) == 1:
                return matches[0]
        return None

    def _advance_to_index(self, session: PlaybackSession, new_index: int) -> None:
        """Finalize the previous playlist episode (with ITS last polled
        position/runtime: >=92% watched, >=30s keeps progress, else
        cleared) and reset progress tracking for the new current item."""
        new_episode_id = session.playlist_episode_ids[new_index]
        self._clear_pending_advance(session)
        if new_episode_id == session.episode_id:
            session.playlist_index = new_index
            return
        self._finalize_current_episode(session)
        episode = None
        db_session = self._session_factory()
        try:
            episode = db_session.get(Episode, new_episode_id)
            progress_seconds = int(episode.progress_seconds or 0) if episode else 0
            runtime_seconds = episode.runtime_seconds if episode else None
        except Exception:  # noqa: BLE001 - tracking reset is best-effort
            logger.warning("playback advance DB read failed", exc_info=True)
            progress_seconds, runtime_seconds = 0, None
        finally:
            db_session.close()
        session.episode_id = new_episode_id
        session.playlist_index = new_index
        session.last_position = None
        session.runtime_seconds = runtime_seconds
        session.last_db_position = float(progress_seconds)
        session.last_db_runtime = runtime_seconds

    @staticmethod
    def _clear_pending_advance(session: PlaybackSession) -> None:
        session.pending_advance_index = None
        session.pending_advance_count = 0

    def _note_position(self, session: PlaybackSession, position, runtime) -> None:
        if position is not None:
            session.last_position = float(position)
        if runtime and runtime > 0:
            session.runtime_seconds = int(runtime)

    def _read_episode_progress(self, episode_id: int) -> int:
        """Best-effort saved DB progress for an episode (0 on any error)."""
        db_session = self._session_factory()
        try:
            episode = db_session.get(Episode, episode_id)
            return int(episode.progress_seconds or 0) if episode else 0
        except Exception:  # noqa: BLE001 - plausibility check is best-effort
            logger.warning("playback advance DB read failed", exc_info=True)
            return 0
        finally:
            db_session.close()

    def _advance_plausible(
        self, session: PlaybackSession, mapped: int, position
    ) -> bool:
        """Whether a poll mapped to a different playlist episode is a
        genuine advancement rather than a shutdown/next-item artifact.

        Accepted when nothing has been attributed to the current episode
        yet, when the current episode is essentially finished (>=92% of
        its known runtime — natural end-of-file advancement), or when the
        new position is plausible for a just-started/resumed next file
        (within slack of that episode's saved DB progress). A mid-episode
        jump to a foreign position (e.g. the next item's position read
        while the player is shutting down) is rejected and discarded, so
        it can never be persisted against either episode — temporarily:
        the sustained-change rule in ``_apply_poll`` accepts a rejection
        that persists across consecutive mapped polls.
        """
        if position is None or session.last_position is None:
            return True
        prev_runtime = session.runtime_seconds
        if (
            prev_runtime
            and prev_runtime > 0
            and session.last_position >= WATCHED_FRACTION * prev_runtime
        ):
            return True
        episode_ids = session.playlist_episode_ids or []
        if mapped >= len(episode_ids):
            return False
        new_progress = self._read_episode_progress(episode_ids[mapped])
        return position <= new_progress + ADVANCE_NEW_POSITION_SLACK_SECONDS

    def _apply_poll(
        self, session: PlaybackSession, position, runtime, current_key, *, final=False
    ) -> bool:
        """Attribute one fetched poll to an episode; note it there iff
        attributable. Returns True when the poll was noted.

        ``session.last_position``/``runtime_seconds`` (the values poll
        persistence and finalization write) are only ever updated here,
        for the episode the poll maps to — so finalization always uses
        the last position ATTRIBUTED to that episode.

        Rules:
        - A present current-item key must map to a playlist path/index.
          Unmapped keys are discarded (neither counting toward nor
          resetting sustained advancement, below). A key mapping to the
          current episode attributes normally (same-episode decreases
          are a legitimate user seek backwards) and resets any pending
          sustained advancement. A key mapping elsewhere is genuine
          advancement when plausible (see ``_advance_plausible``): the
          previous episode is finalized from its own last attributed
          position first, then the poll is noted against the new
          episode. Sustained-change rule (I1): a mapped poll that fails
          plausibility is discarded only temporarily — after
          ``ADVANCE_SUSTAINED_POLLS`` consecutive mapped polls to the
          same different episode the advancement is accepted regardless
          of the plausibility gates (the user seeked to the next file
          and pressed next within one poll window, or polls were lost),
          finalized the same way, and the triggering poll is noted
          against the new episode. Without this a mid-episode
          seek+next deadlocks: every later poll on the new file is
          implausible against the previous episode forever. On the
          final (process-exit) fetch a different-item reading is always
          discarded — never advance.
        - Keyless polls in a multi-episode session use the mapping-by-
          order fallback: attributed to the current episode only until
          its known length elapses, and only while non-decreasing
          (a keyless decrease cannot be distinguished from a foreign
          item's position, which is how cross-episode regression
          happened). Keyless polls in single-episode sessions (legacy
          2-tuple fetchers) attribute to the sole episode.
        - Positions beyond the player-reported length are stale
          transitional readings and are discarded.
        """
        if (
            position is not None
            and runtime
            and runtime > 0
            and position > runtime + MAX_POSITION_OVERRUN_SECONDS
        ):
            logger.debug(
                "playback poll position %s beyond reported length %s discarded",
                position,
                runtime,
            )
            return False
        episode_ids = session.playlist_episode_ids or [session.episode_id]
        paths = session.playlist_paths or []
        if current_key is None:
            if len(episode_ids) > 1:
                if position is None:
                    return False
                known_runtime = session.runtime_seconds
                if known_runtime and position > known_runtime:
                    logger.debug(
                        "keyless playback poll beyond current episode length discarded"
                    )
                    return False
                if (
                    session.last_position is not None
                    and position < session.last_position
                ):
                    logger.debug(
                        "keyless playback poll decrease for episode %s discarded",
                        session.episode_id,
                    )
                    return False
            # A keyless poll that attributes to the current episode is
            # evidence playback is still on it: reset sustained pending.
            # (Keyless polls discarded above carry no episode evidence
            # and neither count nor reset.)
            self._clear_pending_advance(session)
        elif paths:
            mapped = self._map_playlist_index(session, current_key)
            if mapped is None:
                logger.debug(
                    "playback poll with unmapped current key %r discarded",
                    current_key,
                )
                return False
            if mapped == session.playlist_index:
                # Still on the current episode: any pending sustained
                # advancement towards another episode is abandoned.
                self._clear_pending_advance(session)
            else:
                if final:
                    logger.debug(
                        "final playback poll mapped to a different item discarded"
                    )
                    return False
                if not self._advance_plausible(session, mapped, position):
                    # Implausible vs the previous episode right now, but
                    # track it: ADVANCE_SUSTAINED_POLLS consecutive mapped
                    # polls to this same episode accept the advancement
                    # regardless (I1 deadlock fix). This poll is not
                    # noted against either episode yet.
                    if session.pending_advance_index == mapped:
                        session.pending_advance_count += 1
                    else:
                        session.pending_advance_index = mapped
                        session.pending_advance_count = 1
                    if session.pending_advance_count < ADVANCE_SUSTAINED_POLLS:
                        logger.debug(
                            "playback poll mapped to episode %s rejected as "
                            "unattributable to current episode %s "
                            "(sustained advancement %s/%s)",
                            episode_ids[mapped] if mapped < len(episode_ids) else mapped,
                            session.episode_id,
                            session.pending_advance_count,
                            ADVANCE_SUSTAINED_POLLS,
                        )
                        return False
                    logger.info(
                        "playback sustained advancement accepted: episode %s "
                        "after %s consecutive mapped polls (was implausible "
                        "vs current episode %s)",
                        episode_ids[mapped] if mapped < len(episode_ids) else mapped,
                        session.pending_advance_count,
                        session.episode_id,
                    )
                # Advancement BEFORE noting: finalize the previous episode
                # from its own values, then note this poll against the new.
                # (_advance_to_index also clears the sustained pending.)
                self._advance_to_index(session, mapped)
        self._note_position(session, position, runtime)
        return True

    async def _poll_once(self, session: PlaybackSession) -> bool:
        """One fetch + attribute + persist cycle. Returns True iff the
        fetched poll was attributed and noted against an episode."""
        try:
            position, runtime, current_key = await self._fetch_position(session)
        except Exception:  # noqa: BLE001 - player may not be answering yet
            logger.debug(
                "playback position fetch failed for episode %s",
                session.episode_id,
                exc_info=True,
            )
            return False
        if not self._apply_poll(session, position, runtime, current_key):
            return False
        position_changed = position is not None and (
            session.last_db_position is None
            or abs(position - session.last_db_position) >= PERSIST_MIN_DELTA_SECONDS
        )
        runtime_new = (
            runtime is not None
            and runtime > 0
            and runtime != session.last_db_runtime
        )
        if position_changed or runtime_new:
            self._persist_poll(session)
        return True

    @staticmethod
    def _proc_exited(session: PlaybackSession, wait_task) -> bool:
        """Process-exit check usable on every loop iteration, including
        the fetch-failure path: the wait task is done, or the process
        returncode is already set (even if a ``wait()`` task has not
        been scheduled to completion yet / never completes)."""
        if wait_task is not None and wait_task.done():
            return True
        return getattr(session.proc, "returncode", None) is not None

    async def _poll_loop(self, session: PlaybackSession) -> None:
        wait_task = None
        poll_task = None
        try:
            if session.proc is not None:
                wait_task = asyncio.ensure_future(session.proc.wait())
                session.wait_task = wait_task
            attributed_poll = False
            while True:
                if self._proc_exited(session, wait_task) and attributed_poll:
                    break
                # Race each fetch against process exit: previously the
                # fetch was awaited directly, so a player that died
                # before answering (dead spawn -- no IPC socket/HTTP)
                # left a slow/hung fetch blocking this loop indefinitely
                # with the session stuck "active". Exit now wins the
                # race even mid-fetch; the pending fetch is cancelled.
                # No top-of-loop exit break before the first fetch: a
                # process that exits instantly may still complete one
                # attributed poll in this same race (both tasks finish),
                # which must be captured like any first poll.
                poll_task = asyncio.ensure_future(self._poll_once(session))
                proc_exited = False
                while not poll_task.done():
                    wait_set = {poll_task}
                    if wait_task is not None:
                        wait_set.add(wait_task)
                    await asyncio.wait(
                        wait_set,
                        timeout=self.poll_interval,
                        return_when=asyncio.FIRST_COMPLETED,
                    )
                    if self._proc_exited(session, wait_task):
                        proc_exited = True
                        break
                if poll_task.done() and not poll_task.cancelled():
                    poll_exc = poll_task.exception()
                    if poll_exc is not None:
                        logger.debug(
                            "playback poll failed for episode %s",
                            session.episode_id,
                            exc_info=(
                                type(poll_exc),
                                poll_exc,
                                poll_exc.__traceback__,
                            ),
                        )
                    elif poll_task.result():
                        attributed_poll = True
                if proc_exited:
                    if not poll_task.done():
                        poll_task.cancel()
                        await asyncio.gather(poll_task, return_exceptions=True)
                    break
                if self._proc_exited(session, wait_task):
                    break
                # Poll finished, process alive: wait until the next poll
                # is due or the process exits, whichever comes first.
                if wait_task is not None:
                    await asyncio.wait({wait_task}, timeout=self.poll_interval)
                    if self._proc_exited(session, wait_task):
                        break
                else:
                    await asyncio.sleep(self.poll_interval)
            # Natural exit: one final fetch attempt (through the same
            # attribution rules, but never advancing to a different item:
            # a different-item reading during shutdown is an artifact),
            # then finalize from the last attributed position. Skipped
            # when no poll was ever attributed (dead spawn / player
            # never answered): finalize straight from the saved DB
            # position instead of another failing/hung fetch round-trip.
            # Bounded by one poll cycle so a hung fetcher cannot block
            # cleanup either.
            if wait_task is not None:
                await asyncio.gather(wait_task, return_exceptions=True)
            if attributed_poll:
                try:
                    position, runtime, current_key = await asyncio.wait_for(
                        self._fetch_position(session), timeout=self.poll_interval
                    )
                    self._apply_poll(
                        session, position, runtime, current_key, final=True
                    )
                except (TimeoutError, asyncio.TimeoutError):
                    logger.debug("playback final fetch timed out")
                except Exception:  # noqa: BLE001 - final fetch is best-effort
                    logger.debug("playback final fetch failed", exc_info=True)
            else:
                logger.warning(
                    "playback process exited before first successful poll "
                    "for episode %s (returncode=%s); finalizing from saved "
                    "progress",
                    session.episode_id,
                    getattr(session.proc, "returncode", None),
                )
            self._finalize_session(session)
        except asyncio.CancelledError:
            pending = [
                task
                for task in (poll_task, wait_task)
                if task is not None and not task.done()
            ]
            for task in pending:
                task.cancel()
            if pending:
                try:
                    await asyncio.gather(*pending, return_exceptions=True)
                except asyncio.CancelledError:
                    pass
            raise
        except Exception:  # noqa: BLE001 - polling never crashes the server
            logger.warning(
                "playback poll loop failed for episode %s",
                session.episode_id,
                exc_info=True,
            )
        finally:
            if self._session is session:
                self._session = None

    # -------------------------------------------------------------- DB writes

    def _persist_poll(self, session: PlaybackSession) -> None:
        db_session = self._session_factory()
        try:
            episode = db_session.get(Episode, session.episode_id)
            if episode is None:
                return
            if session.last_position is not None:
                episode.progress_seconds = int(session.last_position)
            if session.runtime_seconds and session.runtime_seconds > 0:
                episode.runtime_seconds = int(session.runtime_seconds)
            db_session.commit()
            session.last_db_position = session.last_position
            session.last_db_runtime = session.runtime_seconds
        except Exception:  # noqa: BLE001 - persistence failure is logged only
            logger.warning("playback progress persist failed", exc_info=True)
            try:
                db_session.rollback()
            except Exception:  # noqa: BLE001
                pass
        finally:
            db_session.close()

    def _finalize_session(self, session: PlaybackSession) -> None:
        """Finalize the session's CURRENT episode exactly once (process
        exit / termination), from its last ATTRIBUTED poll position.
        Earlier playlist episodes were already finalized when the current
        item advanced away from them."""
        if session.finalized:
            return
        session.finalized = True
        self._finalize_current_episode(session)

    def _finalize_current_episode(self, session: PlaybackSession) -> None:
        newly_watched = False
        db_session = self._session_factory()
        try:
            episode = db_session.get(Episode, session.episode_id)
            if episode is None:
                return
            runtime_new = (
                int(session.runtime_seconds)
                if session.runtime_seconds and session.runtime_seconds > 0
                else None
            )
            if runtime_new is not None:
                episode.runtime_seconds = runtime_new
            effective_runtime = runtime_new or episode.runtime_seconds
            if session.last_position is not None:
                position = int(session.last_position)
                if (
                    effective_runtime
                    and effective_runtime > 0
                    and position >= WATCHED_FRACTION * effective_runtime
                ):
                    # Only a None -> watched transition counts as newly
                    # watched (and preserves the original timestamp);
                    # the keep-next callback fires for the transition
                    # only, never for an already-watched episode.
                    if episode.watched_at is None:
                        episode.watched_at = datetime.now(timezone.utc)
                        newly_watched = True
                    episode.progress_seconds = position
                elif position < RESUME_MIN_SECONDS:
                    episode.progress_seconds = 0
                else:
                    episode.progress_seconds = position
            db_session.commit()
            if newly_watched and self.on_episode_watched is not None:
                # Keep-next hook, after commit: best-effort only, a
                # callback failure must never fail finalization. The
                # callback runs with the finalize session still open
                # but committed; app wiring opens its own session.
                try:
                    self.on_episode_watched(session.episode_id)
                except Exception:  # noqa: BLE001 - hook failures logged only
                    logger.warning(
                        "on_episode_watched callback failed for episode %s",
                        session.episode_id,
                        exc_info=True,
                    )
        except Exception:  # noqa: BLE001 - finalize failure is logged only
            logger.warning("playback finalize failed", exc_info=True)
            try:
                db_session.rollback()
            except Exception:  # noqa: BLE001
                pass
        finally:
            db_session.close()
