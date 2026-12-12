"""Shared metadata types, candidate merging, and applying metadata to titles.

TVmaze (``app.metadata.tvmaze``) is the primary source for TV; TMDB
(``app.metadata.tmdb``) is an optional supplement merged in by
:func:`find_candidates`. This module owns the shared dataclasses so the
clients can return them without circular imports (``find_candidates``
imports the clients lazily).
"""

from __future__ import annotations

import asyncio
import html
import inspect
import logging
import os
import re
from dataclasses import dataclass, field
from pathlib import Path
from typing import TYPE_CHECKING

from sqlalchemy.orm import Session

from app.config import Settings

# httpx imported lazily at first real use (idle server stays lean, Task 8).
if TYPE_CHECKING:
    import httpx

    from app.models import Title

logger = logging.getLogger(__name__)

__all__ = [
    "EpisodeMeta",
    "MetadataCandidate",
    "MetadataUnavailable",
    "apply_metadata",
    "download_episode_thumb",
    "ensure_tmdb_backdrop",
    "find_candidates",
    "normalize_kind",
    "normalize_name",
    "parse_year",
    "strip_html",
]

MAX_IMAGE_BYTES = 5_000_000


class MetadataUnavailable(Exception):
    """Raised when a required metadata lookup cannot be completed.

    TVmaze raises this after a 429 has been retried once, and for other
    HTTP/network failures. ``find_candidates`` re-raises it only when no
    fallback source produced any candidate.
    """


@dataclass(frozen=True)
class MetadataCandidate:
    """One external match for a show/movie from TVmaze or TMDB."""

    external_source: str  # "tvmaze" | "tmdb"
    external_id: int
    name: str
    year: int | None = None
    poster_url: str | None = None
    overview: str | None = None
    backdrop_url: str | None = None
    genres: list[str] = field(default_factory=list)
    rating: float | None = None
    # TVmaze ``externals.imdb`` when the show payload carries one; used to
    # resolve the TMDB id for backdrop backfill. Not stored on Title.
    imdb_id: str | None = None


@dataclass(frozen=True)
class EpisodeMeta:
    """One episode's season/number/title/airdate from TVmaze.

    ``runtime_seconds`` (TVmaze minutes x 60) and ``image_url`` (episode
    still, medium preferred) are enrichment-only; ``external_id`` is the
    TVmaze episode id used to name the downloaded still
    (``ep-<external_id>.jpg``). All default to ``None`` so older
    constructions keep working.
    """

    season: int | None
    number: int | None
    name: str | None
    airdate: str | None
    runtime_seconds: int | None = None
    image_url: str | None = None
    external_id: int | None = None


def strip_html(text: str | None) -> str | None:
    """Strip HTML tags (TVmaze summaries are HTML) to plain text."""
    if not text:
        return None
    cleaned = re.sub(r"</?(p|br)[^>]*>", " ", str(text), flags=re.IGNORECASE)
    cleaned = re.sub(r"<[^>]+>", "", cleaned)
    cleaned = html.unescape(cleaned)
    cleaned = re.sub(r"\s+", " ", cleaned).strip()
    return cleaned or None


def parse_year(value) -> int | None:
    """Extract a 4-digit year from an int or a date string like 2015-06-24."""
    if value is None:
        return None
    if isinstance(value, int):
        return value
    match = re.match(r"(\d{4})", str(value).strip())
    return int(match.group(1)) if match else None


def normalize_kind(kind) -> str:
    """Normalize a kind hint to "tv" or "movie". Defaults to "tv"."""
    if kind is None:
        return "tv"
    value = getattr(kind, "value", kind)
    text = str(value).strip().lower()
    if text.endswith(".tv"):
        text = "tv"
    elif text.endswith(".movie"):
        text = "movie"
    if text in ("tv", "series", "show", "television"):
        return "tv"
    if text in ("movie", "film"):
        return "movie"
    raise ValueError(f"Unknown metadata kind {kind!r}; expected 'tv' or 'movie'.")


def _normalize_name(name: str | None) -> str:
    text = re.sub(r"[^a-z0-9]+", " ", (name or "").lower()).strip()
    text = re.sub(r"\s+", " ", text)
    if text.startswith("the "):
        text = text[4:]
    return text


# Public alias for callers outside candidate dedupe (posts poster matching).
normalize_name = _normalize_name


def _is_duplicate(left: MetadataCandidate, right: MetadataCandidate) -> bool:
    if (
        left.external_source == right.external_source
        and left.external_id == right.external_id
    ):
        return True
    left_name = _normalize_name(left.name)
    if not left_name or left_name != _normalize_name(right.name):
        return False
    # Same normalized name counts as the same title when the years agree
    # (or either side does not know its year).
    return (
        left.year is None
        or right.year is None
        or left.year == right.year
    )


def _dedupe(candidates: list[MetadataCandidate]) -> list[MetadataCandidate]:
    kept: list[MetadataCandidate] = []
    for candidate in candidates:
        if not any(_is_duplicate(candidate, existing) for existing in kept):
            kept.append(candidate)
    return kept


async def find_candidates(
    name: str,
    year: int | None = None,
    client: httpx.AsyncClient | None = None,
    settings=None,
    api_key: str | None = None,
    kind: str = "tv",
    retry_delay: float = 1.0,
) -> list[MetadataCandidate]:
    """Find metadata candidates for ``name``/``year``, TVmaze first for TV.

    For TV (the default) the TVmaze results come first in TVmaze order,
    with TMDB results appended, de-duplicated by normalized name/year
    (same-source duplicate ids are also dropped). For movies TVmaze is
    skipped and only TMDB is searched. TMDB silently contributes nothing
    when no API key is configured. If TVmaze is unavailable but TMDB
    yields candidates those are returned as a graceful fallback; if
    nothing at all is found from a failed TVmaze lookup, the
    :class:`MetadataUnavailable` error is re-raised.
    """
    normalized_kind = normalize_kind(kind)

    primary: list[MetadataCandidate] = []
    tvmaze_error: MetadataUnavailable | None = None
    if normalized_kind == "tv":
        from app.metadata.tvmaze import tvmaze_search

        try:
            primary = await tvmaze_search(
                name, client=client, retry_delay=retry_delay
            )
        except MetadataUnavailable as exc:
            tvmaze_error = exc
            logger.warning("TVmaze search unavailable for %r: %s", name, exc)
    else:
        primary = []

    from app.metadata.tmdb import tmdb_search

    tmdb_candidates = await tmdb_search(
        name, normalized_kind, client=client, settings=settings, api_key=api_key
    )

    merged = _dedupe([*primary, *tmdb_candidates])
    if year is not None:
        # Exact-year matches rank first; the sort is stable, so relative
        # order within each group (TVmaze order, then TMDB) is preserved.
        merged.sort(key=lambda candidate: 0 if candidate.year == year else 1)
    if tvmaze_error is not None and not merged:
        raise tvmaze_error
    if tvmaze_error is not None:
        logger.warning(
            "Falling back to TMDB candidates for %r after TVmaze failure", name
        )
    return merged


def _write_image_file(dest: Path, data: bytes) -> None:
    dest.parent.mkdir(parents=True, exist_ok=True)
    dest.write_bytes(data)


async def _download_image(
    url: str, dest: Path, client: httpx.AsyncClient | httpx.Client | None
) -> Path | None:
    """Download ``url`` to ``dest``; return dest or None on any failure.

    Streamed: the body is accumulated chunk-by-chunk and discarded as
    soon as it exceeds the 5MB cap, instead of being buffered whole and
    measured afterwards. The status/content-type gates run before any
    body bytes are consumed; every failure is logged and swallowed.
    """
    try:
        # Gate shared by every path: HTTP 200 first, then the image
        # content-type (absent header tolerated, as MockTransport
        # responses omit it). Returns True when the download must stop.
        def _rejected(response) -> bool:
            if getattr(response, "status_code", None) != 200:
                logger.warning(
                    "Image download failed for %s (HTTP %s)",
                    url,
                    getattr(response, "status_code", None),
                )
                return True
            content_type = ""
            try:
                content_type = (response.headers.get("content-type") or "")
            except Exception:  # noqa: BLE001 - header access must never fail apply
                content_type = ""
            if content_type.strip() and not content_type.strip().lower().startswith(
                "image/"
            ):
                logger.warning(
                    "Image download rejected for %s (content-type %s)",
                    url,
                    content_type,
                )
                return True
            return False

        def _oversize(size: int) -> None:
            logger.warning(
                "Image download rejected for %s (%s bytes > %s cap)",
                url,
                size,
                MAX_IMAGE_BYTES,
            )

        async def _collect_async(response) -> bytes | None:
            body = bytearray()
            async for chunk in response.aiter_bytes():
                body.extend(chunk)
                if len(body) > MAX_IMAGE_BYTES:
                    _oversize(len(body))
                    return None
            return bytes(body)

        def _collect_sync(response) -> bytes | None:
            body = bytearray()
            for chunk in response.iter_bytes():
                body.extend(chunk)
                if len(body) > MAX_IMAGE_BYTES:
                    _oversize(len(body))
                    return None
            return bytes(body)

        async def _finish(data: bytes | None, *, empty_status=None) -> Path | None:
            if data is None:
                return None
            if not data:
                logger.warning(
                    "Image download failed for %s (HTTP %s)", url, empty_status
                )
                return None
            await asyncio.to_thread(_write_image_file, dest, data)
            return dest

        if client is None:
            import httpx  # lazy: see TYPE_CHECKING note above

            async with httpx.AsyncClient(
                timeout=10.0, follow_redirects=True
            ) as http:
                async with http.stream(
                    "GET", url, follow_redirects=True, timeout=10.0
                ) as response:
                    if _rejected(response):
                        return None
                    data = await _collect_async(response)
                    return await _finish(
                        data, empty_status=response.status_code
                    )
        elif inspect.iscoroutinefunction(getattr(client, "get", None)):
            if hasattr(client, "stream"):
                async with client.stream(  # type: ignore[attr-defined]
                    "GET", url, follow_redirects=True, timeout=10.0
                ) as response:
                    if _rejected(response):
                        return None
                    data = await _collect_async(response)
                    return await _finish(
                        data, empty_status=response.status_code
                    )
            response = await client.get(url, follow_redirects=True, timeout=10.0)  # type: ignore[attr-defined]
            if _rejected(response):
                return None
            content = response.content
            if len(content) > MAX_IMAGE_BYTES:
                _oversize(len(content))
                return None
            return await _finish(content, empty_status=response.status_code)
        else:
            # A synchronous httpx.Client (e.g. a sync MockTransport client).
            if hasattr(client, "stream"):
                with client.stream(  # type: ignore[attr-defined]
                    "GET", url, follow_redirects=True, timeout=10.0
                ) as response:
                    if _rejected(response):
                        return None
                    data = _collect_sync(response)
                return await _finish(data, empty_status=response.status_code)
            response = client.get(url, follow_redirects=True, timeout=10.0)  # type: ignore[attr-defined]
            if _rejected(response):
                return None
            content = response.content
            if len(content) > MAX_IMAGE_BYTES:
                _oversize(len(content))
                return None
            return await _finish(content, empty_status=response.status_code)
    except Exception as exc:  # noqa: BLE001 - poster failure must never fail apply
        logger.warning("Image download failed for %s: %s", url, exc)
        return None


def _relative_path(path: Path, root: Path) -> str:
    try:
        return path.resolve().relative_to(root.resolve()).as_posix()
    except ValueError:
        return Path(os.path.relpath(path, root)).as_posix()


def _posters_dir_and_root(
    posters_dir: Path | None, project_root: Path | None, settings=None
) -> tuple[Path, Path]:
    """(images_dir, relpath_root) for poster downloads.

    An explicit `project_root` keeps the legacy layout
    (`<root>/data/posters`, relpaths like `data/posters/<file>`) that
    tests/fixtures pin. The default derives from Settings: the state
    dir's posters folder, with relpaths relative to the state dir
    (`posters/<file>`). An explicit `posters_dir` wins either way.
    """
    if project_root is not None:
        root = Path(project_root)
        images_dir = (
            Path(posters_dir) if posters_dir is not None else root / "data" / "posters"
        )
        return images_dir, root
    resolved = settings if settings is not None else Settings()
    images_dir = (
        Path(posters_dir) if posters_dir is not None else Path(resolved.posters_dir)
    )
    return images_dir, images_dir.parent


async def download_episode_thumb(
    image_url: str | None,
    episode_external_id,
    client: httpx.AsyncClient | httpx.Client | None = None,
    posters_dir: Path | None = None,
    project_root: Path | None = None,
) -> str | None:
    """Download an episode still to the posters dir (legacy
    ``data/posters/ep-<tvmaze-episode-id>.jpg`` with explicit project_root).

    Reuses :func:`_download_image` (HTTP 200 required, image content-type
    when present, <=5MB, every failure logged and swallowed). Returns the
    relpath relative to the posters root (``posters/ep-<id>.jpg`` by
    default, served at
    ``/posters/ep-<id>.jpg``) or ``None`` when there is no image/id or the
    download failed — callers leave ``Episode.thumb_relpath`` unset then.
    """
    if not image_url:
        return None
    try:
        external_id = int(episode_external_id)  # type: ignore[arg-type]
    except (TypeError, ValueError):
        return None
    images_dir, root = _posters_dir_and_root(posters_dir, project_root)
    dest = images_dir / f"ep-{external_id}.jpg"
    downloaded = await _download_image(str(image_url), dest, client)
    if downloaded is None:
        return None
    return _relative_path(downloaded, root)


def _clean_genres(value) -> list[str]:
    if not value:
        return []
    if isinstance(value, str):
        cleaned = value.strip()
        return [cleaned] if cleaned else []
    cleaned: list[str] = []
    for item in value:
        text = str(item).strip() if item is not None else ""
        if text and text not in cleaned:
            cleaned.append(text)
    return cleaned


def _clean_rating(value) -> float | None:
    if value is None:
        return None
    try:
        return float(value)
    except (TypeError, ValueError):
        return None


def _resolve_tmdb_key(settings=None, api_key: str | None = None) -> str | None:
    """Explicit key resolution for backdrop backfill: ``api_key`` when
    given (empty = no key), else ``settings.tmdb_api_key``, else None.
    Deliberately no implicit ``Settings()`` fallback here — unit paths
    that pass neither stay fully offline; the library API passes the
    app-state settings explicitly."""
    if api_key is not None:
        return api_key or None
    if settings is not None:
        return getattr(settings, "tmdb_api_key", None) or None
    return None


async def ensure_tmdb_backdrop(
    title: "Title",
    *,
    client: httpx.AsyncClient | httpx.Client | None = None,
    posters_dir: Path | None = None,
    project_root: Path | None = None,
    settings=None,
    api_key: str | None = None,
    imdb_id: str | None = None,
) -> str | None:
    """Backfill ``title.backdrop_relpath`` from TMDB for TV titles.

    No-op (None, zero network) unless the title is TV, has no backdrop
    yet, and a TMDB key is resolved (see :func:`_resolve_tmdb_key`).
    Resolves the TMDB id from ``title.tmdb_id`` when set, else via the
    IMDb id (``imdb_id`` argument, else the TVmaze show's
    ``externals.imdb`` fetched by ``title.tvmaze_id``) through TMDB
    ``/find``; takes ``backdrop_path`` from the find result when present,
    else the detail fetch. Downloads to
    ``data/posters/tmdb-<id>-backdrop.jpg`` via :func:`_download_image`
    and sets ``backdrop_relpath`` (and ``tmdb_id`` when newly resolved).
    Never commits — callers persist. Every failure is logged and
    swallowed (returns None)."""
    if getattr(title, "backdrop_relpath", None):
        return title.backdrop_relpath
    kind_text = str(getattr(getattr(title, "kind", None), "value", getattr(title, "kind", None)) or "").strip().lower()
    if kind_text != "tv" and not kind_text.endswith(".tv"):
        return None
    key = _resolve_tmdb_key(settings=settings, api_key=api_key)
    if not key:
        return None
    try:
        from app.metadata.tmdb import fetch_backdrop_path, find_tmdb_result, tmdb_image_url

        tmdb_id = getattr(title, "tmdb_id", None)
        backdrop_path: str | None = None
        if tmdb_id:
            backdrop_path = await fetch_backdrop_path(
                "tv", tmdb_id, client=client, api_key=key
            )
        else:
            resolved_imdb = str(imdb_id).strip() if imdb_id else None
            if not resolved_imdb and getattr(title, "tvmaze_id", None):
                try:
                    from app.metadata.tvmaze import tvmaze_show

                    show = await tvmaze_show(title.tvmaze_id, client=client)
                    if show is not None:
                        show_imdb = getattr(show, "imdb_id", None)
                        resolved_imdb = str(show_imdb).strip() if show_imdb else None
                except Exception as exc:  # noqa: BLE001 - backfill never fails apply
                    logger.warning(
                        "TMDB backdrop: TVmaze show fetch failed for title %s: %s",
                        getattr(title, "id", None),
                        exc,
                    )
            if not resolved_imdb:
                return None
            result = await find_tmdb_result(
                "tv", resolved_imdb, client=client, api_key=key
            )
            if not result:
                return None
            try:
                tmdb_id = int(result["id"])
            except (KeyError, TypeError, ValueError):
                return None
            title.tmdb_id = tmdb_id  # type: ignore[assignment]
            raw_backdrop = result.get("backdrop_path")
            if isinstance(raw_backdrop, str) and raw_backdrop.strip():
                backdrop_path = raw_backdrop.strip()
            else:
                backdrop_path = await fetch_backdrop_path(
                    "tv", tmdb_id, client=client, api_key=key
                )
        if not tmdb_id or not backdrop_path:
            return None
        url = tmdb_image_url(backdrop_path)
        if not url:
            return None
        images_dir, root = _posters_dir_and_root(posters_dir, project_root, settings)
        dest = images_dir / f"tmdb-{tmdb_id}-backdrop.jpg"
        downloaded = await _download_image(url, dest, client)
        if downloaded is None:
            return None
        title.backdrop_relpath = _relative_path(downloaded, root)
        return title.backdrop_relpath
    except Exception as exc:  # noqa: BLE001 - backfill must never fail callers
        logger.warning(
            "TMDB backdrop backfill failed for title %s: %s",
            getattr(title, "id", None),
            exc,
        )
        return None


async def apply_metadata(
    session: Session,
    title: "Title",
    candidate: MetadataCandidate,
    client: httpx.AsyncClient | httpx.Client | None = None,
    posters_dir: Path | None = None,
    project_root: Path | None = None,
    settings=None,
    api_key: str | None = None,
) -> "Title":
    """Apply a chosen candidate to ``title`` and persist it (sync session).

    Sets the external id for the candidate's source (``tvmaze_id`` or
    ``tmdb_id``), ``synopsis`` from the candidate overview, and downloads
    the poster/backdrop (when the candidate has URLs) via httpx into
    the posters dir (legacy ``<project_root>/data/posters/...`` with an
    explicit project_root, else Settings' state posters dir), storing
    the path relative to that root in
    ``poster_relpath``/``backdrop_relpath``. A failed image download is
    logged and ignored — any existing relpath is preserved (only a
    successful download replaces it) and the rest of the apply still
    commits. ``client`` is injectable for offline tests.
    """
    images_dir, root = _posters_dir_and_root(posters_dir, project_root, settings)
    source = str(candidate.external_source or "").strip().lower()

    try:
        external_id = int(candidate.external_id)
    except (TypeError, ValueError):
        external_id = candidate.external_id  # type: ignore[assignment]

    if source == "tvmaze":
        title.tvmaze_id = external_id  # type: ignore[assignment]
    elif source in ("tmdb", "themoviedb", "the movie db"):
        title.tmdb_id = external_id  # type: ignore[assignment]

    if candidate.overview is not None:
        title.synopsis = candidate.overview

    # Genres/rating from the candidate. An empty candidate value (e.g. a
    # TMDB match, whose search payloads carry genre_ids without names)
    # preserves any previously stored genres/rating instead of erasing
    # them on re-match; a fresh title still ends up ``[]``/``None``.
    genres = _clean_genres(getattr(candidate, "genres", []))
    if genres:
        title.genres = genres
    elif getattr(title, "genres", None) is None:
        title.genres = []
    rating = _clean_rating(getattr(candidate, "rating", None))
    if rating is not None:
        title.rating = rating

    if candidate.poster_url:
        poster_path = images_dir / f"{source}-{external_id}.jpg"
        downloaded = await _download_image(
            candidate.poster_url, poster_path, client
        )
        if downloaded is not None:
            title.poster_relpath = _relative_path(downloaded, root)

    if candidate.backdrop_url:
        backdrop_path = images_dir / f"{source}-{external_id}-backdrop.jpg"
        downloaded = await _download_image(
            candidate.backdrop_url, backdrop_path, client
        )
        if downloaded is not None:
            title.backdrop_relpath = _relative_path(downloaded, root)

    # TV titles matched via TVmaze carry no backdrop; backfill from TMDB
    # when a key was explicitly supplied (library passes app settings).
    await ensure_tmdb_backdrop(
        title,
        client=client,
        posters_dir=posters_dir,
        project_root=project_root,
        settings=settings,
        api_key=api_key,
        imdb_id=getattr(candidate, "imdb_id", None),
    )

    session.add(title)
    session.commit()
    return title
