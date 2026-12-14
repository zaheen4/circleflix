"""TMDB metadata client (optional supplement; no key -> no results).

With no API key configured (``CIRCLEFLIX_TMDB_API_KEY``/``TMDB_API_KEY``
unset — the default in this environment, where TMDB returns 401),
:func:`tmdb_search` returns ``[]`` cleanly and never raises or touches
the network. With a key it searches ``/3/search/{tv|movie}`` using
Bearer auth. HTTP/network failures also degrade to ``[]`` so TMDB can
never break the TVmaze-primary flow.

Ratings map from ``vote_average``. Search payloads carry only numeric
``genre_ids``; names come from the TMDB genre-list endpoints
(``/genre/{movie,tv}/list``), fetched once per kind and cached in
process for 24h (successful responses only — failures degrade to
``[]`` and retry on the next search).
"""

from __future__ import annotations

import logging
import time
from contextlib import asynccontextmanager
from typing import TYPE_CHECKING

# httpx imported lazily at first real use (idle server stays lean).
if TYPE_CHECKING:
    import httpx

from app.config import Settings
from app.metadata.matcher import MetadataCandidate, normalize_kind, parse_year

logger = logging.getLogger(__name__)

__all__ = [
    "BASE_URL",
    "fetch_backdrop_path",
    "find_tmdb_id_by_external",
    "find_tmdb_result",
    "tmdb_image_url",
    "tmdb_search",
]

BASE_URL = "https://api.themoviedb.org/3"

_now = time.monotonic
_GENRE_CACHE_TTL_SECONDS = 24 * 60 * 60
_genre_map_cache: dict[str, tuple[float, dict[int, str]]] = {}
# /find results by (kind, external id), cached 24h (hits only, like genres).
_find_cache: dict[tuple[str, str], tuple[float, dict]] = {}


@asynccontextmanager
async def _client_or_new(client: httpx.AsyncClient | None):
    if client is not None:
        yield client
    else:
        import httpx  # lazy: see TYPE_CHECKING note above

        async with httpx.AsyncClient(timeout=10.0, follow_redirects=True) as new_client:
            yield new_client


def tmdb_image_url(path: str | None, size: str = "w500") -> str | None:
    """Build a TMDB image URL, e.g. https://image.tmdb.org/t/p/w500/<path>."""
    if not path:
        return None
    cleaned = str(path).strip()
    if not cleaned:
        return None
    if cleaned.startswith(("http://", "https://")):
        return cleaned
    if not cleaned.startswith("/"):
        cleaned = "/" + cleaned
    return f"https://image.tmdb.org/t/p/{size}{cleaned}"


def _resolve_api_key(
    settings: Settings | None = None, api_key: str | None = None
) -> str | None:
    if api_key is not None:
        return api_key or None
    if settings is not None:
        return getattr(settings, "tmdb_api_key", None) or None
    try:
        return Settings().tmdb_api_key or None
    except Exception:  # noqa: BLE001 - missing key must never raise
        logger.debug("Could not load Settings for TMDB key lookup", exc_info=True)
        return None


async def _fetch_genre_map(
    kind: str,
    http: "httpx.AsyncClient",
    headers: dict[str, str],
) -> dict[int, str]:
    """TMDB genre id -> name map for ``kind``, cached 24h (successes only)."""
    cached = _genre_map_cache.get(kind)
    if cached is not None and _now() - cached[0] < _GENRE_CACHE_TTL_SECONDS:
        return cached[1]
    import httpx  # lazy: for the HTTPError clause below

    try:
        response = await http.get(
            f"{BASE_URL}/genre/{kind}/list",
            headers=headers,
            follow_redirects=True,
            timeout=10.0,
        )
    except httpx.HTTPError as exc:
        logger.warning("TMDB genre list (%s) failed: %s", kind, exc)
        return {}
    if response.status_code != 200:
        logger.warning(
            "TMDB genre list (%s) failed with HTTP %s", kind, response.status_code
        )
        return {}
    try:
        payload = response.json()
    except ValueError:
        logger.warning("TMDB genre list (%s) returned invalid JSON", kind)
        return {}
    genres = payload.get("genres") if isinstance(payload, dict) else None
    if not isinstance(genres, list):
        return {}
    mapping: dict[int, str] = {}
    for entry in genres:
        if not isinstance(entry, dict):
            continue
        try:
            genre_id = int(entry["id"])
        except (KeyError, TypeError, ValueError):
            continue
        name = entry.get("name")
        if isinstance(name, str) and name.strip():
            mapping[genre_id] = name.strip()
    if mapping:
        _genre_map_cache[kind] = (_now(), mapping)
    return mapping


def _candidate_from_result(
    item, kind: str, genre_map: dict[int, str] | None = None
) -> MetadataCandidate | None:
    if not isinstance(item, dict):
        return None
    item_id = item.get("id")
    if item_id is None:
        return None
    if kind == "tv":
        name = item.get("name") or item.get("title")
        date = item.get("first_air_date") or item.get("release_date")
    else:
        name = item.get("title") or item.get("name")
        date = item.get("release_date") or item.get("first_air_date")
    if not name:
        return None
    try:
        external_id = int(item_id)
    except (TypeError, ValueError):
        return None
    overview_raw = item.get("overview")
    overview = (
        str(overview_raw).strip() or None if isinstance(overview_raw, str) else None
    )
    try:
        rating = (
            float(item["vote_average"])
            if item.get("vote_average") is not None
            else None
        )
    except (TypeError, ValueError):
        rating = None
    return MetadataCandidate(
        external_source="tmdb",
        external_id=external_id,
        name=str(name),
        year=parse_year(date),
        poster_url=tmdb_image_url(item.get("poster_path")),
        overview=overview,
        backdrop_url=tmdb_image_url(item.get("backdrop_path")),
        genres=[
            genre_map[gid]
            for gid in (item.get("genre_ids") or [])
            if isinstance(gid, int) and genre_map and gid in genre_map
        ]
        if genre_map
        else [],
        rating=rating,
    )


async def tmdb_search(
    query: str,
    kind: str = "tv",
    client: httpx.AsyncClient | None = None,
    settings: Settings | None = None,
    api_key: str | None = None,
) -> list[MetadataCandidate]:
    """Search TMDB by name/kind. Returns [] (no network call) without a key.

    ``kind`` is "tv" or "movie". The API key comes from ``api_key`` when
    given, else ``settings.tmdb_api_key``, else a fresh ``Settings()``.
    ``client`` is injectable for offline tests (``httpx.MockTransport``).
    """
    key = _resolve_api_key(settings=settings, api_key=api_key)
    if not key:
        return []

    import httpx  # lazy: for the HTTPError clause below (after the no-key return)

    normalized = normalize_kind(kind)
    url = f"{BASE_URL}/search/{normalized}"
    headers = {
        "Authorization": f"Bearer {key}",
        "Accept": "application/json",
    }
    try:
        async with _client_or_new(client) as http:
            response = await http.get(
                url,
                params={"query": query},
                headers=headers,
                follow_redirects=True,
                timeout=10.0,
            )
    except httpx.HTTPError as exc:
        logger.warning("TMDB search failed for %r: %s", query, exc)
        return []

    if response.status_code != 200:
        logger.warning(
            "TMDB search for %r failed with HTTP %s", query, response.status_code
        )
        return []
    try:
        payload = response.json()
    except ValueError:
        logger.warning("TMDB search for %r returned invalid JSON", query)
        return []

    if isinstance(payload, dict):
        results = payload.get("results")
    elif isinstance(payload, list):
        results = payload
    else:
        results = None
    if not isinstance(results, list):
        return []

    genre_map: dict[int, str] = {}
    if any(isinstance(item, dict) and item.get("genre_ids") for item in results):
        async with _client_or_new(client) as http:
            genre_map = await _fetch_genre_map(normalized, http, headers)

    candidates: list[MetadataCandidate] = []
    for item in results:
        candidate = _candidate_from_result(item, normalized, genre_map)
        if candidate is not None:
            candidates.append(candidate)
    return candidates


def _int_or_none(value) -> int | None:
    try:
        return int(value) if value is not None else None
    except (TypeError, ValueError):
        return None


async def _tmdb_get_json(
    url: str,
    key: str,
    client: "httpx.AsyncClient | None",
    params: dict | None = None,
) -> object | None:
    """One authenticated TMDB GET; None (logged) on any failure."""
    import httpx  # lazy: for the HTTPError clause below

    headers = {
        "Authorization": f"Bearer {key}",
        "Accept": "application/json",
    }
    try:
        async with _client_or_new(client) as http:
            response = await http.get(
                url,
                params=params,
                headers=headers,
                follow_redirects=True,
                timeout=10.0,
            )
    except httpx.HTTPError as exc:
        logger.warning("TMDB request to %s failed: %s", url, exc)
        return None
    if response.status_code != 200:
        logger.warning(
            "TMDB request to %s failed with HTTP %s", url, response.status_code
        )
        return None
    try:
        return response.json()
    except ValueError:
        logger.warning("TMDB request to %s returned invalid JSON", url)
        return None


async def find_tmdb_result(
    kind: str,
    imdb_id: str,
    client: "httpx.AsyncClient | None" = None,
    settings: Settings | None = None,
    api_key: str | None = None,
) -> dict | None:
    """First TMDB hit for an IMDb id via ``GET /3/find/{imdb_id}``
    (``external_source=imdb_id``), or None. No key -> None, no network.
    Successful hits are cached in-process for 24h (genre-cache pattern);
    failures are not cached. The result dict usually carries both ``id``
    and ``backdrop_path``."""
    key = _resolve_api_key(settings=settings, api_key=api_key)
    external_id = str(imdb_id or "").strip()
    if not key or not external_id:
        return None
    normalized = normalize_kind(kind)
    cache_key = (normalized, external_id)
    cached = _find_cache.get(cache_key)
    if cached is not None and _now() - cached[0] < _GENRE_CACHE_TTL_SECONDS:
        return cached[1]
    payload = await _tmdb_get_json(
        f"{BASE_URL}/find/{external_id}",
        key,
        client,
        params={"external_source": "imdb_id"},
    )
    if not isinstance(payload, dict):
        return None
    results_key = "tv_results" if normalized == "tv" else "movie_results"
    results = payload.get(results_key)
    if not isinstance(results, list) or not results:
        # Fall back to the other kind's bucket / a plain results list.
        for fallback_key in ("tv_results", "movie_results", "results"):
            candidate_results = payload.get(fallback_key)
            if isinstance(candidate_results, list) and candidate_results:
                results = candidate_results
                break
    if not isinstance(results, list):
        return None
    for item in results:
        if isinstance(item, dict) and item.get("id") is not None:
            _find_cache[cache_key] = (_now(), item)
            return item
    return None


async def find_tmdb_id_by_external(
    kind: str,
    imdb_id: str,
    client: "httpx.AsyncClient | None" = None,
    settings: Settings | None = None,
    api_key: str | None = None,
) -> int | None:
    """TMDB id for an IMDb id (cached 24h via :func:`find_tmdb_result`)."""
    result = await find_tmdb_result(
        kind, imdb_id, client=client, settings=settings, api_key=api_key
    )
    if result is None:
        return None
    return _int_or_none(result.get("id"))


async def fetch_backdrop_path(
    kind: str,
    tmdb_id: int,
    client: "httpx.AsyncClient | None" = None,
    settings: Settings | None = None,
    api_key: str | None = None,
) -> str | None:
    """Raw TMDB ``backdrop_path`` for a title id via ``GET /3/{tv|movie}/{id}``.
    No key / any failure -> None (never raises)."""
    key = _resolve_api_key(settings=settings, api_key=api_key)
    if not key or tmdb_id is None:
        return None
    normalized = normalize_kind(kind)
    payload = await _tmdb_get_json(f"{BASE_URL}/{normalized}/{tmdb_id}", key, client)
    if not isinstance(payload, dict):
        return None
    backdrop_path = payload.get("backdrop_path")
    if isinstance(backdrop_path, str) and backdrop_path.strip():
        return backdrop_path.strip()
    return None
