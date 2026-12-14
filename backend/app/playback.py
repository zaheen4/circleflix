"""Host playback sessions: spawn a local player and track progress.

One tracked session at a time. ``play()`` terminates any previous tracked
session first (SIGTERM, up to ``terminate_timeout`` grace, then kill),
finalizes its progress from the last polled position, and spawns the new
player — VLC (HTTP status polling), mpv (IPC socket polling; named pipe
on Windows), or MPC (web-interface polling, no seek-on-launch) — resuming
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
import glob
import json
import logging
import os
import re
import secrets
import shutil
import socket
import subprocess
import sys
import tempfile
import xml.etree.ElementTree as ET
from collections.abc import Callable, Mapping
from dataclasses import dataclass, field
from datetime import datetime, timezone
from typing import TypedDict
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
# Sustained-change rule: a mapped poll to a different episode that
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


TRACKED_PLAYER_MODES = ("vlc", "mpv", "mpc")
# MPC-HC/MPC-BE binary names (never bare "mpc": that is the MPD client
# on Linux and unrelated software).
_MPC_PATH_CANDIDATES = ("mpc-hc64", "mpc-hc", "mpc-be64", "mpc-be")
_PATH_CANDIDATES = {
    "vlc": ("vlc",),
    "mpv": ("mpv",),
    "mpc": _MPC_PATH_CANDIDATES,
}


@dataclass(frozen=True)
class PlayerDetection:
    """Richer discovery result behind :func:`detect_player`.

    ``mode``/``binary`` are the tracked protocol + executable to spawn
    (both None for the untracked fallback launch). ``source`` records
    which discovery stage produced the binary. ``default_player`` is the
    OS-association classification (``vlc``/``mpv``/``mpc``/``potplayer``/
    ``smplayer``/``wmplayer``/``other``) when one was identified.
    ``tracked`` is True exactly when mode/binary name a player we can
    poll for progress.
    """

    mode: str | None = None
    binary: str | None = None
    source: str | None = None
    default_player: str | None = None
    tracked: bool = False


def _classify_player_hint(text: str | None) -> str | None:
    """Classify a player from a ProgId / exe path / desktop-file hint."""
    if not text:
        return None
    hint = str(text).lower().replace("_", "-")
    if "potplayer" in hint:
        return "potplayer"
    if "smplayer" in hint:
        return "smplayer"
    if "wmplayer" in hint or "windows media player" in hint:
        return "wmplayer"
    if (
        "mediaplayerclassic" in hint
        or "mpc-hc" in hint
        or "mpc-be" in hint
        or "mpchc" in hint
        or "mpcbe" in hint
        or "mpc.exe" in hint
    ):
        return "mpc"
    if "vlc" in hint:
        return "vlc"
    if "mpv" in hint:
        return "mpv"
    return None


def _parse_open_command(
    command: str | None, env: Mapping[str, str] | None = None
) -> str | None:
    """Executable from a shell\\open\\command value: strip quotes and any
    arguments (`%1`, flags) and expand %VAR% references."""
    raw = (command or "").strip()
    if not raw:
        return None
    if raw.startswith('"'):
        end = raw.find('"', 1)
        exe = raw[1:end] if end > 0 else raw[1:]
    else:
        exe_end = raw.lower().find(".exe")
        exe = raw[: exe_end + 4] if exe_end != -1 else raw.split()[0]
    exe = exe.strip().strip('"')
    env_map = os.environ if env is None else env
    exe = re.sub(r"%([^%]+)%", lambda m: env_map.get(m.group(1), m.group(0)), exe)
    return exe or None


def _default_windows_association(
    env: Mapping[str, str] | None = None,
) -> tuple[str | None, str | None, str | None]:
    """(classification, exe, progid) for the Windows default video player.

    Reads HKCU FileExts UserChoice ProgId (.mkv, then .mp4), then the
    HKCR shell\\open\\command for that ProgId. winreg is imported here
    (platform-guarded) so this module imports cleanly elsewhere.
    """
    if not sys.platform.startswith("win"):
        return None, None, None
    try:
        import winreg
    except Exception:  # noqa: BLE001 - detection must never raise
        logger.debug("winreg unavailable", exc_info=True)
        return None, None, None
    # getattr bindings: the winreg stub is incomplete when pyright
    # analyses from a non-Windows platform, and detection must not gain
    # phantom attribute errors there.
    open_key = getattr(winreg, "OpenKey", None)
    query_value = getattr(winreg, "QueryValueEx", None)
    if open_key is None or query_value is None:
        return None, None, None
    progid = None
    for ext in (".mkv", ".mp4"):
        try:
            key_path = (
                rf"Software\Microsoft\Windows\CurrentVersion\Explorer"
                rf"\FileExts\{ext}\UserChoice"
            )
            with open_key(getattr(winreg, "HKEY_CURRENT_USER"), key_path) as key:
                value, _kind = query_value(key, "ProgId")
            progid = str(value) if value else None
        except Exception:  # noqa: BLE001 - missing keys are normal here
            logger.debug("no UserChoice ProgId for %s", ext, exc_info=True)
            progid = None
        if progid:
            break
    if not progid:
        return None, None, None
    command = None
    try:
        with open_key(
            getattr(winreg, "HKEY_CLASSES_ROOT"), rf"{progid}\shell\open\command"
        ) as key:
            value, _kind = query_value(key, "")
        command = str(value) if value else None
    except Exception:  # noqa: BLE001 - classification can use the ProgId alone
        logger.debug("no open command for ProgId %s", progid, exc_info=True)
    exe = _parse_open_command(command, env) if command else None
    classification = _classify_player_hint(f"{progid} {exe or ''}") or "other"
    return classification, exe, progid


def _windows_probe_candidates(
    env: Mapping[str, str],
) -> list[tuple[str, str]]:
    """Environment-derived candidate exe paths (glob patterns kept as-is).

    Roots come only from env vars (ProgramFiles, ProgramFiles(x86),
    LOCALAPPDATA, USERPROFILE for scoop) — never literal absolute dirs.
    """
    candidates: list[tuple[str, str]] = []

    def add(mode: str, path: Path) -> None:
        candidates.append((mode, str(path)))

    roots = [
        Path(env[var]) for var in ("ProgramFiles", "ProgramFiles(x86)") if env.get(var)
    ]
    for root in roots:
        add("vlc", root / "VideoLAN" / "VLC" / "vlc.exe")
        add("mpv", root / "mpv" / "mpv.exe")
        add("mpc", root / "MPC-HC" / "mpc-hc64.exe")
        add("mpc", root / "MPC-HC" / "mpc-hc.exe")
        add("mpc", root / "MPC-BE" / "mpc-be64.exe")
        add("mpc", root / "MPC-BE" / "mpc-be.exe")
    localappdata = env.get("LOCALAPPDATA")
    if localappdata:
        local = Path(localappdata)
        add("vlc", local / "Programs" / "VideoLAN" / "VLC" / "vlc.exe")
        add("mpv", local / "Programs" / "mpv" / "mpv.exe")
        add("mpc", local / "Programs" / "MPC-HC" / "mpc-hc64.exe")
        add("mpc", local / "Programs" / "mpc-be" / "mpc-be64.exe")
        winget = local / "Microsoft" / "WinGet" / "Packages"
        candidates.append(("vlc", str(winget / "VideoLAN.VLC_*" / "vlc.exe")))
        candidates.append(("mpv", str(winget / "*mpv*" / "mpv.exe")))
        candidates.append(("mpc", str(winget / "*MPC*" / "mpc-hc64.exe")))
    profile = env.get("USERPROFILE")
    if profile:
        scoop = Path(profile) / "scoop" / "apps"
        add("vlc", scoop / "vlc" / "current" / "vlc.exe")
        add("mpv", scoop / "mpv" / "current" / "mpv.exe")
        add("mpc", scoop / "mpc-hc" / "current" / "mpc-hc64.exe")
    return candidates


def _which_first(mode: str, which_fn) -> str | None:
    for name in _PATH_CANDIDATES.get(mode, (mode,)):
        try:
            found = which_fn(name)
        except Exception:  # noqa: BLE001 - detection seams must not raise
            logger.debug("which(%s) failed", name, exc_info=True)
            continue
        if found:
            return str(found)
    return None


def _resolve_player_path(player_path, which_fn, exists_fn) -> str | None:
    """Verify an explicit player_path: as-is when it is an existing file,
    else (bare names only) via PATH lookup."""
    raw = str(player_path or "").strip()
    if not raw:
        return None
    try:
        if exists_fn(raw):
            return raw
    except Exception:  # noqa: BLE001 - treated as invalid below
        logger.debug("player_path existence check failed for %r", raw, exc_info=True)
    if "/" not in raw and "\\" not in raw:
        try:
            found = which_fn(raw)
        except Exception:  # noqa: BLE001 - treated as invalid below
            logger.debug("player_path which(%s) failed", raw, exc_info=True)
            return None
        return str(found) if found else None
    return None


def detect_player_detailed(
    preference,
    *,
    player_path=None,
    which_fn=None,
    mime_query_fn=None,
    registry_reader=None,
    platform_name=None,
    env=None,
    frozen_exe_dir=None,
    exists_fn=None,
) -> PlayerDetection:
    """Layered discovery; never raises.

    Order (auto): explicit `player_path` (verified to exist; tracked
    classification only) → OS default association → PATH → env-derived
    probes (Windows) → bundled mpv beside a frozen exe. An untracked OS
    default (PotPlayer etc.) short-circuits to the fallback launch and
    is reported via `default_player`/`tracked=False`, as is a verified
    but unclassifiable explicit path when nothing tracked is found. A
    named preference skips association and tries the explicit path
    (protocol from the named mode), then that mode's PATH names, probes,
    and (mpv) the bundled candidate. `none` always means fallback.
    """
    try:
        return _detect_player_detailed(
            preference,
            player_path=player_path,
            which_fn=which_fn,
            mime_query_fn=mime_query_fn,
            registry_reader=registry_reader,
            platform_name=platform_name,
            env=env,
            frozen_exe_dir=frozen_exe_dir,
            exists_fn=exists_fn,
        )
    except Exception:  # noqa: BLE001 - detection must never block playback
        logger.warning("player detection failed unexpectedly", exc_info=True)
        return PlayerDetection()


def _detect_player_detailed(
    preference,
    *,
    player_path=None,
    which_fn=None,
    mime_query_fn=None,
    registry_reader=None,
    platform_name=None,
    env=None,
    frozen_exe_dir=None,
    exists_fn=None,
) -> PlayerDetection:
    which_fn = which_fn or shutil.which
    exists_fn = exists_fn or os.path.isfile
    env_map: Mapping[str, str] = os.environ if env is None else env
    plat = (platform_name or sys.platform).lower()
    is_windows = plat.startswith("win")
    pref = str(preference or "auto").strip().lower()
    if pref == "none":
        return PlayerDetection()

    resolved_path = None
    path_classification = None
    if player_path:
        resolved_path = _resolve_player_path(player_path, which_fn, exists_fn)
        if resolved_path:
            path_classification = _classify_player_hint(resolved_path)
        else:
            logger.info(
                "Configured player_path %r not found; falling through to discovery",
                player_path,
            )

    def probe_hit(mode_filter: str | None) -> tuple[str, str] | None:
        if not is_windows:
            return None
        for mode, pattern in _windows_probe_candidates(env_map):
            if mode_filter is not None and mode != mode_filter:
                continue
            if "*" in pattern:
                for hit in sorted(glob.glob(pattern)):
                    try:
                        if exists_fn(hit):
                            return mode, hit
                    except Exception:  # noqa: BLE001 - probe must not raise
                        continue
            elif exists_fn(pattern):
                return mode, pattern
        return None

    def bundled_hit(mode_filter: str | None) -> tuple[str, str] | None:
        if mode_filter not in (None, "mpv"):
            return None
        exe_dir = frozen_exe_dir
        if exe_dir is None and getattr(sys, "frozen", False):
            exe_dir = Path(sys.executable).resolve().parent
        if exe_dir is None:
            return None
        name = "mpv.exe" if is_windows else "mpv"
        candidate = Path(exe_dir) / "mpv" / name
        return ("mpv", str(candidate)) if exists_fn(str(candidate)) else None

    if pref in TRACKED_PLAYER_MODES:
        if resolved_path:
            return PlayerDetection(pref, resolved_path, "player_path", None, True)
        found = _which_first(pref, which_fn)
        if found:
            return PlayerDetection(pref, found, "path", None, True)
        probed = probe_hit(pref)
        if probed:
            return PlayerDetection(probed[0], probed[1], "probe", None, True)
        bundled = bundled_hit(pref)
        if bundled:
            return PlayerDetection(bundled[0], bundled[1], "bundled", None, True)
        return PlayerDetection()

    # auto: explicit path first (tracked classifications only)
    untracked_fallback: PlayerDetection | None = None
    if resolved_path:
        if path_classification in TRACKED_PLAYER_MODES:
            return PlayerDetection(
                path_classification,
                resolved_path,
                "player_path",
                path_classification,
                True,
            )
        untracked_fallback = PlayerDetection(
            None,
            resolved_path,
            "player_path",
            path_classification or "other",
            False,
        )

    # OS default association
    assoc_classification: str | None = None
    assoc_binary: str | None = None
    if is_windows:
        reader = registry_reader or _default_windows_association
        try:
            assoc_classification, assoc_binary, _progid = reader(env_map)
        except Exception:  # noqa: BLE001 - detection must never raise
            logger.debug("windows association reader failed", exc_info=True)
            assoc_classification, assoc_binary = None, None
    else:
        mime_query_fn = mime_query_fn or _default_mime_query
        first_untracked = None
        for mimetype in ("video/x-matroska", "video/mp4"):
            try:
                value = (mime_query_fn(mimetype) or "").lower()
            except Exception:  # noqa: BLE001 - detection never blocks playback
                logger.debug("xdg-mime query failed for %s", mimetype, exc_info=True)
                value = ""
            classified = _classify_player_hint(value)
            if classified in TRACKED_PLAYER_MODES:
                assoc_classification = classified
                break
            if value and first_untracked is None:
                first_untracked = classified or "other"
        if assoc_classification is None:
            assoc_classification = first_untracked

    if assoc_classification in TRACKED_PLAYER_MODES:
        binary = None
        if assoc_binary:
            try:
                if exists_fn(assoc_binary):
                    binary = assoc_binary
            except Exception:  # noqa: BLE001 - fall through to PATH/probes
                logger.debug("association exe check failed", exc_info=True)
        if not binary:
            binary = _which_first(assoc_classification, which_fn)
        if binary:
            return PlayerDetection(
                assoc_classification, binary, "association", assoc_classification, True
            )
    elif assoc_classification is not None:
        # Untracked OS default (PotPlayer, Totem, ...): respect it via
        # the fallback launch instead of overriding with a tracked PATH hit.
        return PlayerDetection(
            None, assoc_binary, "association", assoc_classification, False
        )

    for mode in TRACKED_PLAYER_MODES:
        found = _which_first(mode, which_fn)
        if found:
            return PlayerDetection(mode, found, "path", None, True)
    probed = probe_hit(None)
    if probed:
        return PlayerDetection(probed[0], probed[1], "probe", None, True)
    bundled = bundled_hit(None)
    if bundled:
        return PlayerDetection(bundled[0], bundled[1], "bundled", None, True)
    if untracked_fallback is not None:
        return untracked_fallback
    return PlayerDetection()


def detect_player(preference, *, player_path=None, **kwargs):
    """Resolve the configured preference to ``(mode, binary)``.

    Thin wrapper over :func:`detect_player_detailed` (all keyword seams
    pass through). ``mode`` is ``"vlc"``/``"mpv"``/``"mpc"`` with a
    resolved binary, or ``(None, None)`` for fallback mode (preference
    ``none``, an untracked OS default, or no usable player found).
    """
    detected = detect_player_detailed(preference, player_path=player_path, **kwargs)
    # Backward-compatible sentinel: untracked detections (whose binary
    # is informational for the settings surface) read as (None, None).
    return detected.mode, detected.binary if detected.mode else None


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
            logger.debug(
                "VLC playlist.xml fetch failed; using status filename", exc_info=True
            )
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


_MPV_PIPE_PREFIX = "\\\\.\\pipe\\"  # \\.\pipe\<name> on Windows


def _mpv_socket_path() -> str:
    """mpv IPC endpoint: a named pipe on Windows, a temp unix socket else."""
    token = secrets.token_urlsafe(8)
    if sys.platform.startswith("win"):
        return f"{_MPV_PIPE_PREFIX}circleflix-mpv-{token}"
    return str(Path(tempfile.gettempdir()) / f"circleflix-mpv-{token}.sock")


def _named_pipe_connect(path: str):
    """Blocking AF_PIPE client connect (Windows mpv IPC listener).

    `asyncio.open_unix_connection` cannot address named pipes, and a
    Proactor `sock_connect` to a pipe is unreliable across builds, so
    the pipe fetcher runs this blocking socket in a thread and bridges
    the parsed result back — protocol framing mirrors the unix fetcher.
    """
    af_pipe = getattr(socket, "AF_PIPE", None)
    if af_pipe is None:
        raise OSError("AF_PIPE unavailable on this platform")
    sock = socket.socket(af_pipe, socket.SOCK_STREAM)
    sock.settimeout(3.0)
    sock.connect(path)
    return sock


def _mpv_pipe_sync_fetch(socket_path: str, connect_fn) -> tuple:
    """One IPC query round-trip over a blocking pipe socket (in a thread)."""
    sock = connect_fn(socket_path)
    try:
        requests = [
            (1, "time-pos"),
            (2, "duration"),
            (3, "playlist-pos"),
            (4, "path"),
        ]
        payload = b"".join(
            json.dumps({"command": ["get_property", prop], "request_id": rid}).encode()
            + b"\n"
            for rid, prop in requests
        )
        sock.settimeout(3.0)
        sock.sendall(payload)
        reader = sock.makefile("rb")
        position = duration = None
        playlist_pos = None
        current_path = None

        def consume(line: bytes) -> None:
            nonlocal position, duration, playlist_pos, current_path
            try:
                reply = json.loads(line)
            except ValueError:
                return
            data = reply.get("data")
            if data is None:
                return
            if reply.get("request_id") == 1:
                position = float(data)
            elif reply.get("request_id") == 2:
                duration = float(data)
            elif reply.get("request_id") == 3:
                playlist_pos = int(data)
            elif reply.get("request_id") == 4:
                current_path = str(data)

        while position is None or duration is None:
            try:
                line = reader.readline()
            except (TimeoutError, OSError):
                break
            if not line:
                break
            consume(line)
        sock.settimeout(0.2)
        for _ in range(2):
            if current_path is not None and playlist_pos is not None:
                break
            try:
                line = reader.readline()
            except (TimeoutError, OSError):
                break
            if not line:
                break
            consume(line)
        current_key = current_path if current_path is not None else playlist_pos
        return position, duration, current_key
    finally:
        try:
            sock.close()
        except Exception:  # noqa: BLE001 - socket cleanup is best-effort
            pass


async def _mpv_pipe_position_fetcher(session, *, connect_fn=None):
    connect_fn = connect_fn or _named_pipe_connect
    return await asyncio.to_thread(
        _mpv_pipe_sync_fetch, session.socket_path, connect_fn
    )


async def _default_mpv_position_fetcher(session):
    if session.socket_path and session.socket_path.startswith(_MPV_PIPE_PREFIX):
        return await _mpv_pipe_position_fetcher(session)
    reader, writer = await asyncio.wait_for(
        asyncio.open_unix_connection(session.socket_path), timeout=3.0
    )
    try:
        writer.write(b'{"command": ["get_property", "time-pos"], "request_id": 1}\n')
        writer.write(b'{"command": ["get_property", "duration"], "request_id": 2}\n')
        writer.write(
            b'{"command": ["get_property", "playlist-pos"], "request_id": 3}\n'
        )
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


# --------------------------------------------------------------------- MPC web

MPC_WEB_BASE = "http://127.0.0.1:13579"
_MPC_FIELD_NAMES = (
    "state",
    "position",
    "duration",
    "positionstring",
    "durationstring",
    "filename",
    "filedir",
    "file",
)
_MPC_ELEMENT_RE = re.compile(
    r"id=[\"'](" + "|".join(_MPC_FIELD_NAMES) + r")[\"'][^>]*>([^<]*)",
    re.IGNORECASE,
)
_MPC_ASSIGN_RE = re.compile(
    r"\b(" + "|".join(_MPC_FIELD_NAMES) + r")\s*[:=]\s*[\"']?([^;\"'<\n]+)",
    re.IGNORECASE,
)


def _parse_mpc_time_value(raw) -> float | None:
    """MPC webui time value -> seconds.

    `positionstring`/`durationstring` fields are `H:MM:SS` clocks.
    Bare numeric `position`/`duration` fields are milliseconds in the
    MPC-HC web interface, while status payloads may already be seconds;
    values >= 10000 are therefore treated as milliseconds (a position
    past ~2.8 hours is vanishingly unlikely to be reported in seconds
    by these endpoints, and ms values for any real position exceed it).
    """
    if raw is None:
        return None
    text = str(raw).strip().strip(",;")
    if not text:
        return None
    if ":" in text:
        parts = text.split(":")
        try:
            values = [float(part) for part in parts]
        except ValueError:
            return None
        total = 0.0
        for value in values:
            total = total * 60 + value
        return total
    try:
        number = float(text)
    except ValueError:
        return None
    return number / 1000.0 if abs(number) >= 10000 else number


def _parse_mpc_state(raw) -> int | None:
    if raw is None:
        return None
    text = str(raw).strip().lower()
    named = {"stopped": 0, "paused": 1, "playing": 2}
    if text in named:
        return named[text]
    try:
        return int(float(text))
    except ValueError:
        return None


def _mpc_current_key(fields: Mapping[str, object]) -> str | None:
    filename = str(fields.get("filename") or "").strip()
    filedir = str(fields.get("filedir") or "").strip()
    if filename and filedir:
        separator = "\\" if "\\" in filedir else "/"
        return filedir.rstrip("\\/") + separator + filename.lstrip("\\/")
    if filename:
        return filename
    file_value = str(fields.get("file") or "").strip()
    return file_value or None


def _parse_mpc_fields(fields: Mapping[str, object]) -> tuple:
    """(position_s, duration_s, current_key, state) from a field dict
    keyed by lowercase webui field names."""
    position = _parse_mpc_time_value(fields.get("positionstring"))
    if position is None:
        position = _parse_mpc_time_value(fields.get("position"))
    duration = _parse_mpc_time_value(fields.get("durationstring"))
    if duration is None:
        duration = _parse_mpc_time_value(fields.get("duration"))
    state = _parse_mpc_state(fields.get("state"))
    if state == 0:
        position = None
    return position, duration, _mpc_current_key(fields), state


def _parse_mpc_variables_html(text: str) -> tuple:
    """Parse MPC-HC/BE `variables.html` into (position, duration, key, state).

    Accepts the documented element shapes (`<... id="positionstring">`
    etc.) and falls back to `name = value` JS assignments for any field
    the element pass missed. Field names are matched case-insensitively.
    """
    fields: dict[str, str] = {}
    for name, value in _MPC_ELEMENT_RE.findall(text or ""):
        fields.setdefault(name.lower(), value.strip())
    for name, value in _MPC_ASSIGN_RE.findall(text or ""):
        fields.setdefault(name.lower(), value.strip())
    return _parse_mpc_fields(fields)


def _parse_mpc_status_json(payload: Mapping[str, object]) -> tuple:
    """Parse an MPC `status.json`-shaped payload (tolerant key aliases)."""
    lowered = {str(key).lower(): value for key, value in payload.items()}
    fields: dict[str, object] = {}
    for canonical, aliases in (
        ("position", ("positionseconds", "timepos", "time-pos")),
        ("duration", ("durationseconds", "length")),
        ("filename", ("file", "path")),
        ("filedir", ("directory", "folder")),
        ("state", ("status",)),
    ):
        if canonical in lowered:
            fields[canonical] = lowered[canonical]
        else:
            for alias in aliases:
                if alias in lowered:
                    fields[canonical] = lowered[alias]
                    break
    return _parse_mpc_fields(fields)


async def _default_mpc_status_fetcher(session):
    """Fetch (position, length, current_key) from the MPC web interface.

    Tries `/variables.html` first (MPC-HC/BE default webui), then
    `/status.json`. Raises on total failure (web interface disabled is
    the default in MPC options); callers log and finalize from saved
    progress. Resume seek-on-launch is deliberately NOT attempted: the
    documented HTTP API exposes no reliable seek-to-position command
    (`command.html` takes numeric WM_COMMAND ids; positioning is done
    by the webui slider script), so playback starts at 0 and the poller
    saves progress from wherever the user actually watches.
    """
    async with httpx.AsyncClient(timeout=3.0) as client:
        try:
            response = await client.get(f"{MPC_WEB_BASE}/variables.html")
            response.raise_for_status()
            position, duration, current_key, _state = _parse_mpc_variables_html(
                response.text
            )
            if position is not None or duration is not None or current_key is not None:
                return position, duration, current_key
        except Exception:  # noqa: BLE001 - status.json is the fallback below
            logger.debug(
                "MPC variables.html fetch failed; trying status.json", exc_info=True
            )
        response = await client.get(f"{MPC_WEB_BASE}/status.json")
        response.raise_for_status()
        payload = response.json()
        if not isinstance(payload, Mapping):
            raise ValueError("MPC status.json payload is not an object")
        position, duration, current_key, _state = _parse_mpc_status_json(payload)
        return position, duration, current_key


@dataclass(frozen=True)
class PlayResult:
    mode: str  # "vlc" | "mpv" | "mpc" | "fallback"
    episode_id: int
    resumed_from: int


@dataclass(frozen=True)
class PlaylistPlayResult:
    mode: str  # "vlc" | "mpv" | "mpc" | "fallback"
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
    # MPC only: the one-time web-interface-unreachable warning (see
    # _poll_once) so a disabled webui logs the enable step exactly once.
    mpc_unreachable_warned: bool = False


class _SessionCommon(TypedDict):
    """Fields shared by every playlist-session construction (typed so
    `**common` unpacking into PlaybackSession checks cleanly)."""

    episode_id: int
    started_at: datetime
    runtime_seconds: int | None
    last_db_position: float | None
    last_db_runtime: int | None
    playlist_episode_ids: list[int]
    playlist_paths: list[str]
    playlist_index: int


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
        mpc_status_fetcher=None,
        which_fn=None,
        mime_query_fn=None,
        platform_name=None,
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
        self.mpv_position_fetcher = (
            mpv_position_fetcher or _default_mpv_position_fetcher
        )
        self.mpc_status_fetcher = mpc_status_fetcher or _default_mpc_status_fetcher
        self.which_fn = which_fn or shutil.which
        self.mime_query_fn = mime_query_fn or _default_mime_query
        # Detection platform seam (None = host platform): tests simulating
        # a Linux desktop inject "linux" so xdg-mime simulation is
        # hermetic on any host OS.
        self.platform_name = platform_name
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
                int(session.last_position)
                if session.last_position is not None
                else None
            ),
            "runtime_seconds": session.runtime_seconds,
            "started_at": session.started_at.isoformat(),
            "playlist_episode_ids": playlist_ids,
            "playlist_index": index,
        }

    def _player_preference(self) -> str:
        return str(getattr(self.settings, "player", "auto") or "auto")

    def _player_path(self) -> str | None:
        path = getattr(self.settings, "player_path", None)
        return str(path) if path else None

    async def _launch_fallback(self, path) -> None:
        """Untracked launch: Windows default association via startfile,
        xdg-open elsewhere (byte-identical to the previous Linux path)."""
        if sys.platform.startswith("win"):
            starter = getattr(os, "startfile", None)
            if starter is not None:
                starter(str(path))
                return
        await self.spawn_fn(["xdg-open", str(path)])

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
                player_path=self._player_path(),
                which_fn=self.which_fn,
                mime_query_fn=self.mime_query_fn,
                platform_name=self.platform_name,
            )

            if mode is None:
                await self._launch_fallback(path)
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
            elif mode == "mpc":
                # No resume seek attempted (see _default_mpc_status_fetcher
                # for the evidence): MPC starts at 0, resumed_from below
                # reports 0 honestly, and the poller saves progress from
                # wherever playback actually happens.
                argv = [binary, str(path)]
                proc = await self.spawn_fn(argv)
                session = PlaybackSession(
                    episode_id=episode_id,
                    player="mpc",
                    proc=proc,
                    started_at=datetime.now(timezone.utc),
                    runtime_seconds=runtime_seconds,
                    last_db_position=float(progress_seconds),
                    last_db_runtime=runtime_seconds,
                    playlist_episode_ids=[episode_id],
                    playlist_paths=[str(path)],
                    playlist_index=0,
                )
            else:  # mpv
                socket_path = _mpv_socket_path()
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
            return PlayResult(
                mode=mode,
                episode_id=episode_id,
                resumed_from=0 if mode == "mpc" else resume,
            )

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
                player_path=self._player_path(),
                which_fn=self.which_fn,
                mime_query_fn=self.mime_query_fn,
                platform_name=self.platform_name,
            )

            if mode is None:
                await self._launch_fallback(paths[0])
                return PlaylistPlayResult(
                    mode="fallback",
                    episode_ids=episode_ids,
                    player_episodes_started=1,
                    episode_id=items[0][0],
                    resumed_from=resume,
                )

            common: _SessionCommon = dict(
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
            elif mode == "mpc":
                # No resume seek for MPC (see play() note); starts at 0.
                argv = [binary, *paths]
                proc = await self.spawn_fn(argv)
                session = PlaybackSession(player="mpc", proc=proc, **common)
            else:  # mpv
                socket_path = _mpv_socket_path()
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
                resumed_from=0 if mode == "mpc" else resume,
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
                    await asyncio.wait_for(proc.wait(), timeout=self.terminate_timeout)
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
        if session.socket_path and not session.socket_path.startswith(_MPV_PIPE_PREFIX):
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
        if session.player == "vlc":
            fetcher = self.vlc_status_fetcher
        elif session.player == "mpc":
            fetcher = self.mpc_status_fetcher
        else:
            fetcher = self.mpv_position_fetcher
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
                idx for idx, path in enumerate(paths) if Path(path).name == wanted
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
          episode. Sustained-change rule: a mapped poll that fails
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
                    # regardless (deadlock fix). This poll is not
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
                            episode_ids[mapped]
                            if mapped < len(episode_ids)
                            else mapped,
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
            if session.player == "mpc" and not session.mpc_unreachable_warned:
                session.mpc_unreachable_warned = True
                logger.warning(
                    "MPC web interface unreachable for episode %s; progress "
                    "tracking unavailable until it is enabled (MPC Options "
                    "→ Player → Web Interface, port 13579); finalizing from "
                    "saved progress",
                    session.episode_id,
                )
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
            runtime is not None and runtime > 0 and runtime != session.last_db_runtime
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
