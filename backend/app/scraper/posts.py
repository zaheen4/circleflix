"""CircleFTP posts API: search, detail fetch, and poster downloads.

Bridge to ``new.circleftp.net:5000`` (the site's own API), politely:

* every fetch goes through the resolver's guarded-redirect GET helper
  (circleftp allowlist re-validated per hop, CIRCLEFLIX_UA header,
  retry-once backoff on 429/5xx);
* fetches are sequential (single requests, never parallel scraping);
* search results are cached in-memory for 300s keyed by
  ``query.strip().lower()``. Only successful (HTTP 200, parseable)
  responses are cached — including successful empty result lists.
  Errors are never cached, so a transient failure retries next time.

The resolver's ``_resolve_content`` reuses :func:`fetch_post_detail`
from here (imported lazily there, since this module imports the guarded
helpers from the resolver — one direction at module load, no cycle).
"""

from __future__ import annotations

import asyncio
import logging
import re
import time
from dataclasses import dataclass, field
from pathlib import Path
from typing import TYPE_CHECKING
from urllib.parse import unquote, urlencode, urlsplit

if TYPE_CHECKING:
    import httpx

from app.config import Settings
from app.metadata.matcher import normalize_name
from app.scraper.resolver import (
    _client_or_new,
    get_with_guarded_redirects,
    stream_with_guarded_redirects,
)

logger = logging.getLogger(__name__)

__all__ = [
    "POSTS_API",
    "UPLOADS_BASE",
    "PostsApiError",
    "PostSummary",
    "search_posts",
    "fetch_post_detail",
    "fetch_poster_bytes",
    "ensure_circleftp_poster",
    "ensure_poster_from_posts_search",
    "find_exact_post_match",
    "valid_image_filename",
]

POSTS_API = "http://new.circleftp.net:5000/api"
UPLOADS_BASE = "http://new.circleftp.net:5000/uploads"

SEARCH_CACHE_TTL_SECONDS = 300.0
SEARCH_CACHE_MAX_ENTRIES = 256
MAX_POSTER_BYTES = 5_000_000

# Module-level clock + cache; monkeypatchable in tests (see resolver note).
_monotonic = time.monotonic
_search_cache: dict[str, tuple[float, list["PostSummary"]]] = {}

# Single-flight guard: concurrent misses for the same query share one
# upstream fetch (fetches here are sequential by design anyway). Created
# lazily per running loop, like the resolver's index lock.
_search_lock: asyncio.Lock | None = None
_search_lock_loop: asyncio.AbstractEventLoop | None = None


def _get_search_lock() -> asyncio.Lock:
    global _search_lock, _search_lock_loop
    loop = asyncio.get_running_loop()
    if _search_lock is None or _search_lock_loop is not loop:
        _search_lock = asyncio.Lock()
        _search_lock_loop = loop
    return _search_lock


def _clear_search_cache() -> None:
    """Drop cached search results (used by tests)."""
    _search_cache.clear()


def _cached_search_results(cache_key: str) -> list["PostSummary"] | None:
    cached = _search_cache.get(cache_key)
    if cached is None:
        return None
    cached_at, results = cached
    if _monotonic() - cached_at < SEARCH_CACHE_TTL_SECONDS:
        return list(results)
    del _search_cache[cache_key]
    return None


def _store_search_results(cache_key: str, results: list["PostSummary"]) -> None:
    _search_cache[cache_key] = (_monotonic(), list(results))
    while len(_search_cache) > SEARCH_CACHE_MAX_ENTRIES:
        oldest_key = min(_search_cache, key=lambda key: _search_cache[key][0])
        del _search_cache[oldest_key]


class PostsApiError(Exception):
    """A posts-API fetch failed (HTTP error, network, or unparseable)."""


@dataclass(frozen=True)
class PostSummary:
    """One search hit from ``GET /api/posts?searchTerm=...``."""

    post_id: int
    name: str
    year: str | None = None
    quality: str | None = None
    type: str = ""
    image_url: str | None = None
    image_filename: str | None = None
    categories: list[str] = field(default_factory=list)


def valid_image_filename(image) -> str | None:
    """Return ``image`` if it is a bare uploads filename, else ``None``.

    Rejects anything containing ``/``, ``\\`` or ``..`` (path traversal),
    plus empty/non-string values.
    """
    if not isinstance(image, str):
        return None
    name = image.strip()
    if not name or "/" in name or "\\" in name or ".." in name:
        return None
    return name


def _clean_optional(value) -> str | None:
    if value is None:
        return None
    text = str(value).strip()
    return text or None


def _summary_from_post(post) -> PostSummary | None:
    if not isinstance(post, dict):
        return None
    try:
        post_id = int(post.get("id"))
    except (TypeError, ValueError):
        return None
    name = str(post.get("name") or post.get("title") or "").strip()
    image = valid_image_filename(post.get("image"))
    categories: list[str] = []
    raw_categories = post.get("categories")
    if isinstance(raw_categories, list):
        for item in raw_categories:
            if isinstance(item, dict):
                cat_name = str(item.get("name") or "").strip()
            elif isinstance(item, str):
                cat_name = item.strip()
            else:
                continue
            if cat_name:
                categories.append(cat_name)
    return PostSummary(
        post_id=post_id,
        name=name,
        year=_clean_optional(post.get("year")),
        quality=_clean_optional(post.get("quality")),
        type=str(post.get("type") or "").strip(),
        image_url=f"{UPLOADS_BASE}/{image}" if image else None,
        image_filename=image,
        categories=categories,
    )


async def search_posts(
    query: str, client: "httpx.AsyncClient | None" = None
) -> list[PostSummary]:
    """Search posts via ``GET /posts?searchTerm=<q>&order=desc`` (guarded).

    Results are cached 300s (see module docstring: successes incl. empty
    lists cached, errors not). Raises :class:`PostsApiError` on upstream
    failure.
    """
    cleaned = (query or "").strip()
    cache_key = cleaned.lower()
    cached = _cached_search_results(cache_key)
    if cached is not None:
        return cached

    async with _get_search_lock():
        # Single-flight: a concurrent same-query search may have filled
        # the cache while we waited on the lock.
        cached = _cached_search_results(cache_key)
        if cached is not None:
            return cached

        url = f"{POSTS_API}/posts?" + urlencode(
            {"searchTerm": cleaned, "order": "desc"}
        )
        try:
            async with _client_or_new(client) as http:
                response = await get_with_guarded_redirects(http, url)
        except PostsApiError:
            raise
        except Exception as exc:  # noqa: BLE001 - surfaced as PostsApiError
            raise PostsApiError(f"search failed: {exc}") from exc
        if response.status_code != 200:
            raise PostsApiError(
                f"search failed (HTTP {response.status_code} from {url})"
            )
        try:
            payload = response.json()
        except ValueError as exc:
            raise PostsApiError("search failed (unexpected response)") from exc

        if isinstance(payload, dict):
            raw_posts = payload.get("posts")
            if not isinstance(raw_posts, list):
                raw_posts = []
        elif isinstance(payload, list):
            raw_posts = payload
        else:
            raw_posts = []

        results = [
            summary
            for summary in (_summary_from_post(post) for post in raw_posts)
            if summary is not None
        ]
        _store_search_results(cache_key, results)
        return results


async def fetch_post_detail(post_id, client: "httpx.AsyncClient | None" = None) -> dict:
    """Fetch ``GET /api/posts/<id>`` (guarded); raise PostsApiError on failure."""
    url = f"{POSTS_API}/posts/{post_id}"
    try:
        async with _client_or_new(client) as http:
            response = await get_with_guarded_redirects(http, url)
    except PostsApiError:
        raise
    except Exception as exc:  # noqa: BLE001 - surfaced as PostsApiError
        raise PostsApiError(f"post {post_id} fetch failed: {exc}") from exc
    if response.status_code != 200:
        raise PostsApiError(
            f"post {post_id} fetch failed (HTTP {response.status_code} from {url})"
        )
    try:
        payload = response.json()
    except ValueError as exc:
        raise PostsApiError(
            f"post {post_id} fetch failed (unexpected response)"
        ) from exc
    if not isinstance(payload, dict):
        raise PostsApiError(f"post {post_id} fetch failed (unexpected response)")
    return payload


async def fetch_poster_bytes(
    image_filename, client: "httpx.AsyncClient | None" = None
) -> bytes | None:
    """Download an uploads poster; ``None`` on any rejection/failure.

    The filename must be a bare basename (no ``/``/``..``); the URL goes
    through the guarded helper, must return 200 with an ``image/*``
    (or empty) content-type, and at most 5,000,000 bytes.
    """
    image = valid_image_filename(image_filename)
    if image is None:
        return None
    url = f"{UPLOADS_BASE}/{image}"
    try:
        async with _client_or_new(client) as http:
            async with stream_with_guarded_redirects(http, url) as response:
                if response.status_code != 200:
                    return None
                content_type = (
                    (response.headers.get("content-type") or "").strip().lower()
                )
                if content_type and not content_type.startswith("image/"):
                    return None
                # Streamed cap: abort and discard as soon as the body
                # exceeds the limit instead of buffering it whole first.
                body = bytearray()
                async for chunk in response.aiter_bytes():
                    body.extend(chunk)
                    if len(body) > MAX_POSTER_BYTES:
                        return None
                return bytes(body)
    except Exception as exc:  # noqa: BLE001 - poster failure is never fatal
        logger.warning("CircleFTP poster fetch failed for %s: %s", image, exc)
        return None


_CONTENT_ID_RE = re.compile(r"^/content/(\d+)/?$")


async def ensure_circleftp_poster(
    session,
    title,
    client: "httpx.AsyncClient | None" = None,
    posters_dir: "Path | None" = None,
) -> str | None:
    """Download the CircleFTP post poster when a title has none.

    Only applies when ``title.poster_relpath`` is empty AND
    ``title.source_url`` is ``new.circleftp.net/content/<id>``. Downloads
    via :func:`fetch_poster_bytes` into ``<posters>/circleftp-<id>.jpg``
    (default ``data/posters/`` under the project root, like the metadata
    matcher), sets ``poster_relpath="data/posters/circleftp-<id>.jpg"``
    and commits. Every failure is swallowed with a log line — this must
    never fail an add/match. Returns the relpath or ``None``.
    """
    if getattr(title, "poster_relpath", None):
        return None
    source_url = getattr(title, "source_url", None) or ""
    from urllib.parse import urlsplit

    split = urlsplit(source_url)
    if (split.hostname or "").lower() != "new.circleftp.net":
        return None
    match = _CONTENT_ID_RE.match(split.path or "")
    if not match:
        return None
    post_id = match.group(1)
    try:
        async with _client_or_new(client) as http:
            payload = await fetch_post_detail(post_id, client=http)
            image = valid_image_filename(payload.get("image"))
            if image is None:
                return None
            data = await fetch_poster_bytes(image, client=http)
            if data is None:
                return None
            dest_dir = (
                Path(posters_dir) if posters_dir is not None else Settings().posters_dir
            )
            dest_dir.mkdir(parents=True, exist_ok=True)
            dest = dest_dir / f"circleftp-{post_id}.jpg"
            dest.write_bytes(data)
        title.poster_relpath = f"data/posters/circleftp-{post_id}.jpg"
        session.add(title)
        session.commit()
        return title.poster_relpath
    except Exception as exc:  # noqa: BLE001 - never fail add/match
        logger.warning(
            "CircleFTP poster fallback failed for title %s: %s",
            getattr(title, "id", None),
            exc,
        )
        try:
            session.rollback()
        except Exception:  # noqa: BLE001
            pass
        return None


_TV_POST_TYPES = {"series"}
_MOVIE_POST_TYPES = {"singleVideo", "multiFile", "multiVideo"}


def _title_kind_text(title) -> str:
    kind = getattr(title, "kind", None)
    return str(getattr(kind, "value", kind) or "").strip().lower()


def _result_year_matches(result_year, year) -> bool:
    if year is None:
        return True
    text = "" if result_year is None else str(result_year).strip()
    year_text = str(year)
    return (
        text == year_text
        or text.startswith(f"{year_text}-")
        or text.startswith(f"{year_text} ")
    )


def find_exact_post_match(title, results) -> "PostSummary | None":
    """First search result exactly matching ``title``, or ``None``.

    Exact means: normalized name (matcher normalization) equal, year
    compatible (title year unknown, or result year equals it / starts
    with ``<year>-`` / ``<year> ``), and post type compatible with the
    title kind (tv -> ``series``; movie -> ``singleVideo`` /
    ``multiFile`` / ``multiVideo``).
    """
    target = normalize_name(getattr(title, "name", None))
    if not target:
        return None
    kind = _title_kind_text(title)
    if kind == "tv":
        allowed_types = _TV_POST_TYPES
    elif kind == "movie":
        allowed_types = _MOVIE_POST_TYPES
    else:
        return None
    year = getattr(title, "year", None)
    for result in results or []:
        if normalize_name(getattr(result, "name", None)) != target:
            continue
        if not _result_year_matches(getattr(result, "year", None), year):
            continue
        if str(getattr(result, "type", "") or "").strip() not in allowed_types:
            continue
        return result
    return None


def _valid_filename_from_url(image_url) -> str | None:
    """Validated basename from an uploads URL (traversal segments rejected)."""
    if not isinstance(image_url, str) or not image_url.strip():
        return None
    try:
        split = urlsplit(image_url.strip())
    except ValueError:
        return None
    parts = split.path.split("/")
    if any(part in (".", "..") for part in parts):
        return None
    if not parts:
        return None
    return valid_image_filename(unquote(parts[-1]))


async def _poster_filename_for_summary(summary, client=None) -> str | None:
    """Image filename for a search hit: validated summary fields first,
    then the post-detail ``image`` field. ``None`` when none is valid."""
    direct = valid_image_filename(getattr(summary, "image_filename", None))
    if direct is not None:
        return direct
    from_url = _valid_filename_from_url(getattr(summary, "image_url", None))
    if from_url is not None:
        return from_url
    try:
        payload = await fetch_post_detail(getattr(summary, "post_id"), client=client)
    except Exception as exc:  # noqa: BLE001 - detail fetch is best-effort
        logger.warning(
            "CircleFTP post detail fetch failed for poster fallback (post %s): %s",
            getattr(summary, "post_id", None),
            exc,
        )
        return None
    if not isinstance(payload, dict):
        return None
    return valid_image_filename(payload.get("image"))


async def ensure_poster_from_posts_search(
    session,
    title,
    client: "httpx.AsyncClient | None" = None,
    posters_dir: "Path | None" = None,
) -> tuple[str | None, int | None]:
    """Name-search poster fallback for a title with no poster yet.

    Searches via the cached :func:`search_posts` path, picks the first
    exact match (:func:`find_exact_post_match`), downloads its image via
    :func:`fetch_poster_bytes`, and writes it atomically to
    ``data/posters/circleftp-<post_id>.jpg``. On success sets
    ``title.poster_relpath`` and commits. Every failure is swallowed and
    logged (returns ``(None, None)``) — this must never fail add/match.
    Returns ``(poster_relpath, source_post_id)``; an already-set poster
    returns ``(existing_relpath, None)`` with zero upstream calls.
    """
    if getattr(title, "poster_relpath", None):
        return title.poster_relpath, None
    try:
        query = f"{getattr(title, 'name', '')} {getattr(title, 'year', None) or ''}"
        results = await search_posts(query, client=client)
    except Exception as exc:  # noqa: BLE001 - fallback must never fail callers
        logger.warning(
            "CircleFTP poster name-search failed for title %s: %s",
            getattr(title, "id", None),
            exc,
        )
        return None, None
    match = find_exact_post_match(title, results)
    if match is None:
        return None, None
    post_id = getattr(match, "post_id", None)
    tmp_path: Path | None = None
    try:
        image = await _poster_filename_for_summary(match, client=client)
        if image is None:
            logger.warning(
                "CircleFTP poster fallback: no valid image for post %s (title %s)",
                post_id,
                getattr(title, "id", None),
            )
            return None, None
        data = await fetch_poster_bytes(image, client=client)
        if data is None:
            return None, None
        dest_dir = (
            Path(posters_dir) if posters_dir is not None else Settings().posters_dir
        )
        dest_dir.mkdir(parents=True, exist_ok=True)
        dest = dest_dir / f"circleftp-{post_id}.jpg"
        tmp_path = dest_dir / f".circleftp-{post_id}.jpg.tmp"
        tmp_path.write_bytes(data)
        tmp_path.replace(dest)
        tmp_path = None
    except Exception as exc:  # noqa: BLE001 - never fail add/match
        logger.warning(
            "CircleFTP poster fallback failed for title %s (post %s): %s",
            getattr(title, "id", None),
            post_id,
            exc,
        )
        if tmp_path is not None:
            try:
                tmp_path.unlink(missing_ok=True)
            except OSError:
                pass
        try:
            session.rollback()
        except Exception:  # noqa: BLE001
            pass
        return None, None
    title.poster_relpath = f"data/posters/circleftp-{post_id}.jpg"
    try:
        session.add(title)
        session.commit()
    except Exception as exc:  # noqa: BLE001
        logger.warning(
            "CircleFTP poster fallback commit failed for title %s: %s",
            getattr(title, "id", None),
            exc,
        )
        try:
            session.rollback()
        except Exception:  # noqa: BLE001
            pass
        return None, None
    try:
        source_post_id = int(post_id)  # type: ignore[arg-type]
    except (TypeError, ValueError):
        source_post_id = None
    return title.poster_relpath, source_post_id
