"""Weekly update-check service: state file, version compare, GitHub fetch.

Kept as a dedicated module (rather than inside ``api/settings.py``) so the
pure logic — version comparison, the 7-day gate, state persistence — is
unit-testable without HTTP, and the settings routes stay thin wrappers.
The fetch seam mirrors the metadata/playback modules: callers may pass an
``httpx.AsyncClient`` (tests use ``httpx.MockTransport``) or a zero-arg
async ``fetcher`` callable returning ``{latest_version, release_url}``
(startup tests swap one in via ``app.state.update_check_fetcher``).

Manual checks (POST .../update-check/now) run even when the opt-in is off —
the toggle gates only the automatic startup check. A failed fetch never
raises to the caller: the prior state is returned with an ``error`` string
and the attempt timestamp recorded (so a dead network cannot make every
startup retry immediately).
"""

import asyncio
import json
import logging
import os
import re
import uuid
from contextlib import asynccontextmanager
from datetime import datetime, timedelta, timezone
from importlib import metadata
from pathlib import Path
from typing import Any

import httpx

logger = logging.getLogger(__name__)

REPO_ENV_VAR = "CIRCLEFLIX_UPDATE_REPO"
DEFAULT_REPO_SLUG = "zaheen4/circleflix"
CHECK_INTERVAL = timedelta(days=7)
_FETCH_TIMEOUT = 5.0
# Fallback when the package metadata is unavailable (uninstalled dev
# checkout): an unknown dev build compares older than any real release.
_FALLBACK_VERSION = "0.0.0+dev"


def current_version() -> str:
    """Installed ``circleflix`` distribution version (see fallback note)."""
    try:
        return metadata.version("circleflix")
    except metadata.PackageNotFoundError:
        return _FALLBACK_VERSION


def _strip_leading_v(version: str) -> str:
    text = str(version or "").strip()
    return text[1:] if text.lower().startswith("v") else text


def _version_parts(version: str | None) -> tuple[int, ...]:
    """Defensive numeric-segment parse: leading digits per segment,
    non-numeric segments count as 0 (e.g. ``1.2.0rc1`` -> (1, 2, 0))."""
    if not version:
        return ()
    parts: list[int] = []
    for chunk in re.split(r"[.\-+_]", _strip_leading_v(str(version)).lower()):
        match = re.match(r"\d+", chunk)
        parts.append(int(match.group()) if match else 0)
    return tuple(parts)


def is_newer_version(latest: str | None, current: str) -> bool:
    """Tuple-compare latest > current with zero-padding (1.2 == 1.2.0)."""
    latest_parts = _version_parts(latest)
    if not latest_parts:
        return False
    current_parts = _version_parts(current)
    width = max(len(latest_parts), len(current_parts))
    latest_parts += (0,) * (width - len(latest_parts))
    current_parts += (0,) * (width - len(current_parts))
    return latest_parts > current_parts


def repo_slug(explicit: str | None = None) -> str:
    """GitHub ``owner/repo`` slug: explicit arg, else env, else default.
    Tolerates a pasted full github.com URL or a trailing ``.git``."""
    slug = (explicit or os.environ.get(REPO_ENV_VAR) or DEFAULT_REPO_SLUG).strip()
    for prefix in ("https://github.com/", "http://github.com/", "github.com/"):
        if slug.lower().startswith(prefix):
            slug = slug[len(prefix) :]
            break
    return slug.strip().strip("/").removesuffix(".git")


def release_url_for(latest_version: str | None, slug: str | None = None) -> str | None:
    if not latest_version:
        return None
    tag = str(latest_version).strip()
    if not tag.lower().startswith("v"):
        tag = "v" + tag
    return f"https://github.com/{repo_slug(slug)}/releases/tag/{tag}"


def read_update_check_state(path: Path) -> dict[str, Any]:
    """State file as ``{last_checked_at: str|None, latest_version: str|None}``;
    missing/unreadable/malformed files read as never-checked."""
    state: dict[str, Any] = {"last_checked_at": None, "latest_version": None}
    try:
        raw = json.loads(Path(path).read_text(encoding="utf-8"))
    except Exception:  # noqa: BLE001 - any read failure means "never checked"
        return state
    if isinstance(raw, dict):
        for key in state:
            value = raw.get(key)
            state[key] = str(value) if value else None
    return state


def write_update_check_state(path: Path, state: dict[str, Any]) -> None:
    """Atomic same-dir temp + replace write of the state file."""
    target = Path(path)
    target.parent.mkdir(parents=True, exist_ok=True)
    tmp = target.with_name(f".{target.name}.tmp-{os.getpid()}-{uuid.uuid4().hex[:12]}")
    try:
        tmp.write_text(json.dumps(state, indent=2) + "\n", encoding="utf-8")
        os.replace(tmp, target)
    finally:
        try:
            tmp.unlink(missing_ok=True)
        except OSError:
            pass


def _parse_iso(value: str | None) -> datetime | None:
    if not value:
        return None
    try:
        parsed = datetime.fromisoformat(str(value).replace("Z", "+00:00"))
    except ValueError:
        return None
    return parsed if parsed.tzinfo is not None else parsed.replace(tzinfo=timezone.utc)


def should_check(state: dict[str, Any], now: datetime | None = None) -> bool:
    """7-day gate: due when never checked, unparseable, or >= 7 days old."""
    last = _parse_iso(state.get("last_checked_at"))
    if last is None:
        return True
    current = now or datetime.now(timezone.utc)
    if current.tzinfo is None:
        current = current.replace(tzinfo=timezone.utc)
    return current - last >= CHECK_INTERVAL


def build_payload(
    settings: Any,
    state: dict[str, Any],
    *,
    release_url: str | None = None,
    error: str | None = None,
) -> dict[str, Any]:
    current = current_version()
    latest = state.get("latest_version")
    payload: dict[str, Any] = {
        "enabled": bool(getattr(settings, "update_check_enabled", True)),
        "current_version": current,
        "latest_version": latest,
        "update_available": is_newer_version(latest, current),
        "checked_at": state.get("last_checked_at"),
        "release_url": release_url or release_url_for(latest),
    }
    if error is not None:
        payload["error"] = error
    return payload


@asynccontextmanager
async def _client_or_new(client: httpx.AsyncClient | None):
    if client is not None:
        yield client
    else:
        async with httpx.AsyncClient(timeout=_FETCH_TIMEOUT) as new_client:
            yield new_client


async def fetch_latest_release(
    client: httpx.AsyncClient | None = None, *, repo: str | None = None
) -> dict[str, Any]:
    """GET the repo's latest GitHub release. Raises on HTTP/network/
    malformed-payload failures (callers turn that into an error state)."""
    slug = repo_slug(repo)
    headers = {
        "Accept": "application/vnd.github+json",
        "User-Agent": f"CircleFlix/{current_version()}",
    }
    async with _client_or_new(client) as http:
        response = await http.get(
            f"https://api.github.com/repos/{slug}/releases/latest", headers=headers
        )
        response.raise_for_status()
        data = response.json()
    if not isinstance(data, dict) or not data.get("tag_name"):
        raise ValueError("GitHub release payload missing tag_name")
    latest = _strip_leading_v(str(data["tag_name"]))
    url = data.get("html_url")
    return {
        "latest_version": latest,
        "release_url": str(url) if url else release_url_for(latest, slug),
    }


async def perform_check(
    settings: Any,
    *,
    fetcher: Any = None,
    http_client: httpx.AsyncClient | None = None,
    now: datetime | None = None,
) -> dict[str, Any]:
    """Run one check now (manual or startup): fetch, persist, return payload.

    ``fetcher`` is an optional zero-arg async callable returning
    ``{latest_version, release_url}``; otherwise the GitHub fetch runs with
    ``http_client`` (or a fresh client). Never raises: failures return the
    prior latest_version with an ``error`` string and record the attempt.
    """
    path = Path(settings.update_check_path)
    state = read_update_check_state(path)
    checked_at = (now or datetime.now(timezone.utc)).isoformat()
    try:
        if fetcher is not None:
            result = await fetcher()
        elif http_client is not None:
            result = await fetch_latest_release(http_client)
        else:
            result = await fetch_latest_release()
        latest = _strip_leading_v(str((result or {}).get("latest_version") or ""))
        if not latest:
            raise ValueError("update fetch returned no latest version")
    except Exception as exc:  # noqa: BLE001 - network failure must never 500
        logger.warning("update check failed: %s", exc)
        state = {
            "last_checked_at": checked_at,
            "latest_version": state.get("latest_version"),
        }
        try:
            write_update_check_state(path, state)
        except OSError:
            logger.warning("could not persist update-check attempt", exc_info=True)
        return build_payload(settings, state, error=f"Update check failed: {exc}")
    state = {"last_checked_at": checked_at, "latest_version": latest}
    try:
        write_update_check_state(path, state)
    except OSError:
        logger.warning("could not persist update-check state", exc_info=True)
    release_url = result.get("release_url") if isinstance(result, dict) else None
    return build_payload(settings, state, release_url=release_url or None)


def schedule_startup_check(
    settings: Any,
    *,
    fetcher: Any = None,
    http_client: httpx.AsyncClient | None = None,
    now: datetime | None = None,
) -> asyncio.Task | None:
    """Schedule the once-per-7-days startup check; None when not due/disabled.

    Must be called from a running event loop (the app lifespan). The task
    is fire-and-forget: failures are logged inside ``perform_check`` and
    never propagate, so startup is neither delayed nor crashed.
    """
    if not getattr(settings, "update_check_enabled", True):
        return None
    state = read_update_check_state(Path(settings.update_check_path))
    if not should_check(state, now):
        return None

    async def _run() -> None:
        try:
            await perform_check(
                settings, fetcher=fetcher, http_client=http_client, now=now
            )
        except Exception:  # noqa: BLE001 - startup check must never crash the app
            logger.warning("startup update check failed", exc_info=True)

    return asyncio.create_task(_run())
