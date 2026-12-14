"""In-app settings API.

Reads come from the startup ``Settings`` singleton on ``app.state``;
writes persist to ``<config_dir>/settings.json`` under the canonical
env-alias keys the settings layering reads
(``CIRCLEFLIX_PLAYER``/``CIRCLEFLIX_PLAYER_PATH``/``CIRCLEFLIX_LIBRARY``/
``CIRCLEFLIX_TMDB_API_KEY``), so a fresh ``Settings()`` construction
picks them up whenever no OS env/.env value overrides the json layer.
Because the running app (PlaybackService, worker, metadata paths) holds
that startup singleton — preference fields are read off it per request,
never re-read from disk — every settings change reports
``restart_required: true`` and takes effect on next restart. The TMDB
key is write-only: responses carry only ``configured: bool``.
"""

import json
import logging
import os
import re
import shutil
import stat
import subprocess
import sys
import threading
import uuid
from pathlib import Path

from fastapi import APIRouter, HTTPException, Request

from app.api.library import _existing_ancestor, _settings_for
from app.playback import detect_player_detailed
from app.schemas import (
    LibrarySettingsPatchRequest,
    PlayerSettingsPatchRequest,
    PlayerTestRequest,
    SettingsOut,
    TmdbSettingsPatchRequest,
    UpdateCheckSettingsPatchRequest,
)
from app.update_check import (
    build_payload,
    current_version,
    perform_check,
    read_update_check_state,
)

router = APIRouter(tags=["settings"])

logger = logging.getLogger(__name__)

_ALLOWED_MODES = {"auto", "vlc", "mpv", "mpc", "none"}

# Serializes the load-merge-replace cycle in _write_settings_json:
# concurrent PATCHes (FastAPI runs sync endpoints in a threadpool) must
# not read the same base document and clobber each other's keys.
_SETTINGS_WRITE_LOCK = threading.Lock()


def _normalize_mode(value: str) -> str:
    mode = str(value or "").strip().lower()
    if mode not in _ALLOWED_MODES:
        raise HTTPException(
            status_code=422,
            detail=f"Invalid player mode {value!r}: expected one of "
            f"{sorted(_ALLOWED_MODES)}",
        )
    return mode


def _settings_json_path(request: Request) -> Path:
    return Path(_settings_for(request).config_dir) / "settings.json"


def _load_settings_json(path: Path) -> dict:
    try:
        raw = json.loads(path.read_text(encoding="utf-8"))
    except FileNotFoundError:
        return {}
    except (OSError, ValueError):
        logger.warning(
            "settings.json at %s is unreadable; treating as empty for write",
            path,
            exc_info=True,
        )
        return {}
    return raw if isinstance(raw, dict) else {}


def _write_settings_json(path: Path, updates: dict) -> None:
    """Merge `updates` into settings.json atomically (same-dir unique
    temp + fsync + replace), serialized across threads so concurrent
    PATCHes cannot lose each other's keys. A None value deletes the
    key (clears the setting)."""
    with _SETTINGS_WRITE_LOCK:
        data = _load_settings_json(path)
        for key, value in updates.items():
            if value is None:
                data.pop(key, None)
            else:
                data[key] = value
        path.parent.mkdir(parents=True, exist_ok=True)
        tmp = path.with_name(f".{path.name}.tmp-{os.getpid()}-{uuid.uuid4().hex}")
        try:
            with open(tmp, "w", encoding="utf-8") as handle:
                handle.write(json.dumps(data, indent=2) + "\n")
                handle.flush()
                try:
                    os.fsync(handle.fileno())
                except OSError:
                    pass  # best-effort durability; replace stays atomic
            os.replace(tmp, path)
        finally:
            try:
                tmp.unlink(missing_ok=True)
            except OSError:
                pass


def _worker_for(request: Request):
    return getattr(request.app.state, "download_worker", None)


def _safe_resolve(path) -> Path | None:
    """Path.resolve() that returns None instead of raising (symlink loops
    raise RuntimeError from pathlib; resolution failures OSError; a NUL
    byte in the path raises ValueError from the underlying stat call)."""
    try:
        return Path(path).resolve()
    except (OSError, RuntimeError, ValueError):
        return None


def _existing_but_unstattable(path: Path) -> bool:
    """True when lstat succeeds but stat fails (symlink loop / broken
    link): the path exists as a link yet cannot be used. Deterministic
    on every Python version — does not depend on resolve() raising,
    which differs between releases for looped links."""
    try:
        path.stat()
        return False
    except (OSError, ValueError):
        pass
    try:
        return bool(os.path.lexists(path))
    except (OSError, ValueError):
        return False


def _is_writable_dir(path: Path) -> bool:
    """Deterministic writability of an existing directory: stat must
    succeed and show a directory, the owner-write bit must be present
    in the mode, and os.access(W_OK) must agree. The mode bit is the
    portable signal: Windows os.access ignores the readonly attribute,
    while POSIX mode bits are exposed by stat on both OSes (a chmod
    0o555 ancestor reads read-only everywhere)."""
    try:
        st = path.stat()
    except (OSError, ValueError):
        return False
    if not stat.S_ISDIR(st.st_mode):
        return False
    if not (st.st_mode & stat.S_IWRITE):
        return False
    try:
        return bool(os.access(path, os.W_OK))
    except (OSError, ValueError):
        return False


def _library_info(library_path) -> dict:
    """Filesystem facts about the configured library path. Never raises:
    an unresolvable path (e.g. symlink loop) reads as all-neutral
    (exists/is_dir/writable False, free_bytes None); other OSError on
    any probe degrades likewise per-field.

    When the nearest existing ancestor is a regular FILE (the library
    path sits under a file, or is one), writable is False: no directory
    at or under that ancestor can receive library files. free_bytes
    still reports the filesystem stats (disk_usage accepts a file path
    and reports its volume) so the UI can show space on that volume.
    """
    target = _safe_resolve(Path(library_path).expanduser())
    if target is None:
        return {
            "exists": False,
            "is_dir": False,
            "free_bytes": None,
            "writable": False,
        }
    if _existing_but_unstattable(target):
        # Exists-but-unstattable (symlink loop / broken link: lstat
        # succeeds, stat fails with ELOOP) reads all-neutral — never
        # fall through to a writable parent verdict.
        return {
            "exists": False,
            "is_dir": False,
            "free_bytes": None,
            "writable": False,
        }
    try:
        target_stat = target.stat()
    except (OSError, ValueError):
        # Merely missing (or otherwise unstattable-but-absent): the
        # ancestor probes below still apply.
        exists = False
        is_dir = False
    else:
        exists = True
        is_dir = stat.S_ISDIR(target_stat.st_mode)
    ancestor = _existing_ancestor(target)
    try:
        free_bytes = shutil.disk_usage(ancestor).free
    except (OSError, ValueError):
        free_bytes = None
    try:
        ancestor_is_file = ancestor.exists() and not ancestor.is_dir()
    except (OSError, ValueError):
        ancestor_is_file = False
    if ancestor_is_file:
        writable = False
    else:
        probe = target if is_dir else ancestor
        writable = _is_writable_dir(probe)
    return {
        "exists": bool(exists),
        "is_dir": bool(is_dir),
        "free_bytes": free_bytes,
        "writable": bool(writable),
    }


_PICKER_UNAVAILABLE_DETAIL = (
    "No folder picker available on this system — type the path manually"
)
_PICKER_TIMEOUT_SECONDS = 180


def _run_picker(argv: list[str], run_fn):
    try:
        return run_fn(
            argv,
            capture_output=True,
            text=True,
            encoding="utf-8",
            errors="replace",
            timeout=_PICKER_TIMEOUT_SECONDS,
        )
    except subprocess.TimeoutExpired as exc:
        raise HTTPException(status_code=502, detail="Folder picker timed out") from exc
    except OSError as exc:
        raise HTTPException(
            status_code=502, detail=f"Could not launch folder picker: {exc}"
        ) from exc


def _picker_choice(completed, *, cancel_codes=(0,)) -> str | None:
    chosen = (completed.stdout or "").strip()
    if chosen:
        return chosen
    if completed.returncode in cancel_codes:
        return None
    detail_text = ((completed.stderr or "").strip().splitlines() or [""])[0]
    suffix = f": {detail_text}" if detail_text else ""
    raise HTTPException(
        status_code=502,
        detail=f"Folder picker failed (exit {completed.returncode}){suffix}",
    )


def _pick_folder_windows(run_fn) -> str | None:
    script = (
        "Add-Type -AssemblyName System.Windows.Forms; "
        "$folder = New-Object System.Windows.Forms.FolderBrowserDialog; "
        "if ($folder.ShowDialog() -eq [System.Windows.Forms.DialogResult]::OK) "
        "{ $folder.SelectedPath }"
    )
    completed = _run_picker(
        ["powershell", "-NoProfile", "-STA", "-Command", script], run_fn
    )
    return _picker_choice(completed, cancel_codes=(0,))


def _pick_folder_linux(which_fn, run_fn) -> str | None:
    # Headless fast-fail: zenity/kdialog without a display server block
    # until the picker timeout instead of failing promptly.
    if not (os.environ.get("DISPLAY") or os.environ.get("WAYLAND_DISPLAY")):
        raise HTTPException(status_code=501, detail=_PICKER_UNAVAILABLE_DETAIL)
    zenity = which_fn("zenity")
    if zenity:
        completed = _run_picker([zenity, "--file-selection", "--directory"], run_fn)
        # zenity exits 1 with empty stdout on cancel.
        return _picker_choice(completed, cancel_codes=(0, 1))
    kdialog = which_fn("kdialog")
    if kdialog:
        completed = _run_picker(
            [kdialog, "--getexistingdirectory", str(Path.home())], run_fn
        )
        return _picker_choice(completed, cancel_codes=(0, 1))
    raise HTTPException(status_code=501, detail=_PICKER_UNAVAILABLE_DETAIL)


@router.get("/api/settings", response_model=SettingsOut)
def get_settings(request: Request) -> dict:
    settings = _settings_for(request)
    detected = detect_player_detailed(settings.player, player_path=settings.player_path)
    worker = _worker_for(request)
    queue_paused = False
    if worker is not None:
        try:
            queue_paused = bool(worker.get_limits().queue_paused)
        except Exception:  # noqa: BLE001 - settings read must not fail on worker state
            logger.debug("queue_paused read failed", exc_info=True)
    return {
        "player_mode": settings.player,
        "player_path": settings.player_path,
        "detected": {
            "default_player": detected.default_player,
            "tracked": detected.tracked,
            "binary": detected.binary,
            "source": detected.source,
        },
        "library_path": str(settings.library_path),
        "library_info": _library_info(settings.library_path),
        "tmdb_configured": bool(settings.tmdb_api_key),
        "queue_paused": queue_paused,
        "app_version": current_version(),
        "platform": sys.platform,
        "config_dir": str(settings.config_dir),
        "state_dir": str(settings.state_dir),
        "log_file": str(Path(settings.state_dir) / "logs" / "circleflix.log"),
    }


@router.get("/api/settings/update-check")
def get_update_check(request: Request) -> dict:
    """Persisted update-check state only — never performs a network call."""
    settings = _settings_for(request)
    state = read_update_check_state(Path(settings.update_check_path))
    return build_payload(settings, state)


@router.patch("/api/settings/update-check")
def patch_update_check(
    payload: UpdateCheckSettingsPatchRequest, request: Request
) -> dict:
    """Persist the opt-in flag; also update the running singleton so the
    toggle applies immediately (unlike player/library, nothing long-lived
    holds this flag — it is read per request and at startup)."""
    settings = _settings_for(request)
    _write_settings_json(
        _settings_json_path(request),
        {"CIRCLEFLIX_UPDATE_CHECK_ENABLED": payload.enabled},
    )
    try:
        settings.update_check_enabled = payload.enabled
    except Exception:  # noqa: BLE001 - persistence already succeeded above
        logger.debug("could not update running settings singleton", exc_info=True)
    return {"ok": True, "enabled": payload.enabled, "restart_required": False}


@router.post("/api/settings/update-check/now")
async def check_update_now(request: Request) -> dict:
    """Manual check: runs even when the startup opt-in is off; fetch
    failures return 200 with an `error` field (see app.update_check)."""
    settings = _settings_for(request)
    fetcher = getattr(request.app.state, "update_check_fetcher", None)
    return await perform_check(settings, fetcher=fetcher)


def _validate_player_path_at_save(path_value: str) -> None:
    """Existence check at save time (the Test endpoint remains the probe
    for actually running it). Path-like values (separator or drive
    colon) must be an existing file — and executable on POSIX, where
    the X_OK bit is meaningful (skipped on Windows). Bare names must
    resolve on PATH."""
    has_separator = "/" in path_value or "\\" in path_value
    has_drive = (
        len(path_value) >= 2 and path_value[1] == ":" and path_value[0].isalpha()
    )
    if has_separator or has_drive:
        candidate = Path(path_value)
        if not candidate.is_file():
            raise HTTPException(
                status_code=422,
                detail="Player executable not found at that path.",
            )
        if not sys.platform.startswith("win") and not os.access(candidate, os.X_OK):
            raise HTTPException(
                status_code=422,
                detail="Player executable at that path is not executable.",
            )
    elif shutil.which(path_value) is None:
        raise HTTPException(
            status_code=422,
            detail="Player executable not found on PATH.",
        )


@router.patch("/api/settings/player")
def patch_player_settings(
    payload: PlayerSettingsPatchRequest, request: Request
) -> dict:
    fields = payload.model_fields_set
    if not fields:
        raise HTTPException(status_code=422, detail="Nothing to update")
    updates: dict = {}
    mode_value = None
    path_value = None
    path_sent = "player_path" in fields
    if payload.mode is not None:
        mode_value = _normalize_mode(payload.mode)
        updates["CIRCLEFLIX_PLAYER"] = mode_value
    if path_sent:
        raw_path = (payload.player_path or "").strip()
        path_value = str(Path(raw_path).expanduser()) if raw_path else None
        if path_value:
            _validate_player_path_at_save(path_value)
        updates["CIRCLEFLIX_PLAYER_PATH"] = path_value
    _write_settings_json(_settings_json_path(request), updates)
    return {
        "ok": True,
        "restart_required": True,
        "player_mode": mode_value,
        "player_path": path_value if path_sent else None,
    }


@router.patch("/api/settings/library")
def patch_library_settings(
    payload: LibrarySettingsPatchRequest, request: Request
) -> dict:
    raw_path = (payload.path or "").strip()
    if not raw_path:
        raise HTTPException(status_code=422, detail="Library path is required")
    worker = _worker_for(request)
    if worker is not None and not worker.is_idle:
        raise HTTPException(
            status_code=409,
            detail="Cannot change library path while downloads are "
            "active or queued; wait for the queue to drain first",
        )
    settings = _settings_for(request)
    resolved = _safe_resolve(Path(raw_path).expanduser())
    if resolved is None or _existing_but_unstattable(resolved):
        # Unresolvable (symlink loop / broken link): resolve() raising
        # is version-dependent, the lexists+stat check is not.
        raise HTTPException(
            status_code=422,
            detail=f"Library path cannot be resolved: {raw_path}",
        )
    for base in (settings.config_dir, settings.state_dir):
        base_resolved = _safe_resolve(base)
        if base_resolved is None:
            logger.warning(
                "Library containment base %s cannot be resolved; skipping "
                "containment check for it",
                base,
            )
            continue
        if resolved == base_resolved or resolved.is_relative_to(base_resolved):
            raise HTTPException(
                status_code=422,
                detail="Library path cannot be inside the config/state "
                f"directory: {resolved}",
            )
    if resolved.exists() and not resolved.is_dir():
        raise HTTPException(
            status_code=422,
            detail=f"Library path exists and is not a directory: {resolved}",
        )
    ancestor = _existing_ancestor(resolved)
    if ancestor.exists() and not ancestor.is_dir():
        raise HTTPException(
            status_code=422,
            detail="Nearest existing parent of the library path is a "
            f"file, not a directory: {ancestor}",
        )
    if not _is_writable_dir(ancestor):
        raise HTTPException(
            status_code=422,
            detail="Nearest existing parent of the library path is not "
            f"writable: {ancestor}",
        )
    new_path = str(resolved)
    _write_settings_json(_settings_json_path(request), {"CIRCLEFLIX_LIBRARY": new_path})
    return {"ok": True, "restart_required": True, "library_path": new_path}


@router.post("/api/settings/library/pick")
def pick_library_folder() -> dict:
    """OS folder picker for the library path field. Sync endpoint (runs
    in FastAPI's threadpool) so the potentially long user-browse never
    blocks the event loop. Cancel is a 200 with path=null — the user
    simply keeps whatever they typed before."""
    if sys.platform.startswith("win"):
        chosen = _pick_folder_windows(subprocess.run)
    elif sys.platform.startswith("linux"):
        chosen = _pick_folder_linux(shutil.which, subprocess.run)
    else:
        raise HTTPException(status_code=501, detail=_PICKER_UNAVAILABLE_DETAIL)
    return {"path": chosen, "cancelled": chosen is None}


@router.patch("/api/settings/tmdb")
def patch_tmdb_settings(payload: TmdbSettingsPatchRequest, request: Request) -> dict:
    api_key = (payload.api_key or "").strip()
    if api_key and (
        len(api_key) < 32
        or any(ch.isspace() for ch in api_key)
        or re.fullmatch(r"[A-Za-z0-9._-]+", api_key) is None
    ):
        # Sanity floor only: TMDB v3 keys are 32 hex chars and v4 read
        # tokens are long JWTs — both satisfy this. Anything shorter or
        # with stray whitespace/characters is a paste mistake, caught
        # here instead of surfacing later as matcher 401s.
        raise HTTPException(
            status_code=422,
            detail="TMDB API key looks incomplete. Paste the full key "
            "from your TMDB account settings.",
        )
    _write_settings_json(
        _settings_json_path(request),
        {"CIRCLEFLIX_TMDB_API_KEY": api_key or None},
    )
    return {
        "ok": True,
        "restart_required": True,
        "configured": bool(api_key),
    }


def _stderr_tail(value) -> str | None:
    """Last ~300 chars of captured stderr, stripped; None when empty."""
    if value is None:
        return None
    if isinstance(value, bytes):
        value = value.decode("utf-8", errors="replace")
    text = str(value).strip()
    return text[-300:] if text else None


@router.post("/api/settings/player/test")
def test_player(payload: PlayerTestRequest) -> dict:
    """Probe a candidate player binary with `--version` (no shell, 3s
    timeout). Never raises: bad paths return ok=false with a reason."""
    mode = None
    if payload.mode:
        try:
            mode = _normalize_mode(payload.mode)
        except HTTPException as exc:
            return {
                "ok": False,
                "binary": None,
                "version_first_line": None,
                "error": str(exc.detail),
                "detail": None,
            }
    if mode == "none":
        return {
            "ok": False,
            "binary": None,
            "version_first_line": None,
            "error": "player is disabled (mode=none); nothing to probe",
            "detail": None,
        }
    binary = None
    if payload.player_path and str(payload.player_path).strip():
        raw = str(Path(str(payload.player_path).strip()).expanduser())
        if os.path.isfile(raw):
            binary = raw
        elif "/" not in raw and "\\" not in raw:
            binary = shutil.which(raw)
        if not binary:
            return {
                "ok": False,
                "binary": None,
                "version_first_line": None,
                "error": f"player binary not found: {payload.player_path!r}",
                "detail": None,
            }
    elif mode in ("vlc", "mpv", "mpc"):
        detected = detect_player_detailed(mode)
        binary = detected.binary
        if not binary:
            return {
                "ok": False,
                "binary": None,
                "version_first_line": None,
                "error": f"no {mode} binary found by discovery",
                "detail": None,
            }
    else:
        detected = detect_player_detailed(payload.mode or "auto")
        binary = detected.binary
        if not binary:
            return {
                "ok": False,
                "binary": None,
                "version_first_line": None,
                "error": "no trackable player binary found by discovery",
                "detail": None,
            }
    try:
        completed = subprocess.run(
            [binary, "--version"],
            capture_output=True,
            text=True,
            encoding="utf-8",
            errors="replace",
            timeout=3,
        )
    except subprocess.TimeoutExpired as exc:
        return {
            "ok": False,
            "binary": binary,
            "version_first_line": None,
            "error": "timed out after 3s running --version",
            "detail": _stderr_tail(getattr(exc, "stderr", None)),
        }
    except OSError as exc:
        return {
            "ok": False,
            "binary": binary,
            "version_first_line": None,
            "error": f"could not execute {binary!r}: {exc}",
            "detail": None,
        }
    output = (completed.stdout or "") or (completed.stderr or "")
    first_line = output.strip().splitlines()[0].strip() if output.strip() else None
    if completed.returncode != 0 or first_line is None:
        stderr_tail = _stderr_tail(completed.stderr)
        error = (
            f"--version exited {completed.returncode} without output"
            if first_line is None
            else f"--version exited {completed.returncode}"
        )
        if stderr_tail:
            error = f"{error}: {stderr_tail}"
        return {
            "ok": False,
            "binary": binary,
            "version_first_line": first_line,
            "error": error,
            "detail": stderr_tail,
        }
    return {
        "ok": True,
        "binary": binary,
        "version_first_line": first_line,
        "error": None,
        "detail": None,
    }
