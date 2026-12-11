"""TMDB metadata client (optional supplement; no key -> no results).

With no API key configured (``CIRCLEFLIX_TMDB_API_KEY``/``TMDB_API_KEY``
unset — the default in this environment, where TMDB returns 401),
:func:`tmdb_search` returns ``[]`` cleanly and never raises or touches
the network. With a key it searches ``/3/search/{tv|movie}`` using
Bearer auth. HTTP/network failures also degrade to ``[]`` so TMDB can
never break the TVmaze-primary flow.

Ratings map from ``vote_average``. Genres stay ``[]``: search payloads
carry only ``genre_ids`` (numbers), and this client never fetches the
TMDB genre-list endpoints needed to map ids to names.
"""

from __future__ import annotations

import logging
from contextlib import asynccontextmanager
from typing import TYPE_CHECKING

# httpx imported lazily at first real use (idle server stays lean, Task 8).
if TYPE_CHECKING:
    import httpx

from app.config import Settings
from app.metadata.matcher import MetadataCandidate, normalize_kind, parse_year

logger = logging.getLogger(__name__)

__all__ = ["BASE_URL", "tmdb_image_url", "tmdb_search"]

BASE_URL = "https://api.themoviedb.org/3"


@asynccontextmanager
async def _client_or_new(client: httpx.AsyncClient | None):
    if client is not None:
        yield client
    else:
        import httpx  # lazy: see TYPE_CHECKING note above

        async with httpx.AsyncClient(
            timeout=10.0, follow_redirects=True
        ) as new_client:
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


def _candidate_from_result(item, kind: str) -> MetadataCandidate | None:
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
        str(overview_raw).strip() or None
        if isinstance(overview_raw, str)
        else None
    )
    try:
        rating = float(item["vote_average"]) if item.get("vote_average") is not None else None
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
        # genre_ids in search results are numeric ids without names; no
        # genre-list fetch exists here (see module docstring).
        genres=[],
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

    candidates: list[MetadataCandidate] = []
    for item in results:
        candidate = _candidate_from_result(item, normalized)
        if candidate is not None:
            candidates.append(candidate)
    return candidates
