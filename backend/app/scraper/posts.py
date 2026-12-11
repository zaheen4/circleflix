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

import logging
import re
import time
from dataclasses import dataclass, field
from pathlib import Path
from typing import TYPE_CHECKING
from urllib.parse import urlencode

if TYPE_CHECKING:
    import httpx

from app.config import PROJECT_ROOT
from app.scraper.resolver import (
    _client_or_new,
    get_with_guarded_redirects,
)

logger = logging.getLogger(__name__)

__all__ = [
    "POSTS_API",
    "UPLOADS_BASE",
    "POSTERS_DIR",
    "PostsApiError",
    "PostSummary",
    "search_posts",
    "fetch_post_detail",
    "fetch_poster_bytes",
    "ensure_circleftp_poster",
    "valid_image_filename",
]

POSTS_API = "http://new.circleftp.net:5000/api"
UPLOADS_BASE = "http://new.circleftp.net:5000/uploads"
POSTERS_DIR = PROJECT_ROOT / "data" / "posters"

SEARCH_CACHE_TTL_SECONDS = 300.0
MAX_POSTER_BYTES = 5_000_000

# Module-level clock + cache; monkeypatchable in tests (see resolver note).
_monotonic = time.monotonic
_search_cache: dict[str, tuple[float, list["PostSummary"]]] = {}


def _clear_search_cache() -> None:
    """Drop cached search results (used by tests)."""
    _search_cache.clear()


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
    cached = _search_cache.get(cache_key)
    if cached is not None:
        cached_at, results = cached
        if _monotonic() - cached_at < SEARCH_CACHE_TTL_SECONDS:
            return list(results)
        del _search_cache[cache_key]

    url = f"{POSTS_API}/posts?" + urlencode({"searchTerm": cleaned, "order": "desc"})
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
    _search_cache[cache_key] = (_monotonic(), list(results))
    return results


async def fetch_post_detail(
    post_id, client: "httpx.AsyncClient | None" = None
) -> dict:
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
        raise PostsApiError(f"post {post_id} fetch failed (unexpected response)") from exc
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
            response = await get_with_guarded_redirects(http, url)
    except Exception as exc:  # noqa: BLE001 - poster failure is never fatal
        logger.warning("CircleFTP poster fetch failed for %s: %s", image, exc)
        return None
    if response.status_code != 200:
        return None
    content_type = (response.headers.get("content-type") or "").strip().lower()
    if content_type and not content_type.startswith("image/"):
        return None
    content = response.content
    if len(content) > MAX_POSTER_BYTES:
        return None
    return content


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
            dest_dir = Path(posters_dir) if posters_dir is not None else POSTERS_DIR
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
