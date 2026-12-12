"""TVmaze metadata client (primary source, free, no API key).

Verified live in planning: search "mr robot" returns show id 1871 and
GET /shows/1871/episodes returns 45 episodes, S01E01 named
"eps1.0_hellofriend.mov" premiered 2015-06-24. TVmaze allows >=20
calls/10s per IP; on HTTP 429 the request is retried once after a short
backoff (honouring Retry-After when present) and a second 429 raises
:class:`MetadataUnavailable`.
"""

from __future__ import annotations

import asyncio
import logging
from contextlib import asynccontextmanager
from typing import TYPE_CHECKING

# httpx imported lazily at first real use (idle server stays lean, Task 8).
if TYPE_CHECKING:
    import httpx

from app.metadata.matcher import (
    EpisodeMeta,
    MetadataCandidate,
    MetadataUnavailable,
    parse_year,
    strip_html,
)

logger = logging.getLogger(__name__)

__all__ = [
    "BASE_URL",
    "EpisodeMeta",
    "MetadataCandidate",
    "MetadataUnavailable",
    "tvmaze_episodes",
    "tvmaze_search",
    "tvmaze_show",
]

BASE_URL = "https://api.tvmaze.com"

_DEFAULT_RETRY_DELAY = 1.0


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


def _retry_delay(response: httpx.Response, retry_delay: float) -> float:
    header = response.headers.get("Retry-After")
    if header:
        try:
            return max(0.0, min(float(header), 30.0))
        except ValueError:
            pass
    return max(0.0, retry_delay)


async def _get_with_retry(
    client: httpx.AsyncClient,
    url: str,
    params: dict | None = None,
    retry_delay: float = _DEFAULT_RETRY_DELAY,
) -> httpx.Response:
    import httpx  # lazy: for the HTTPError clause below

    for attempt in (0, 1):
        try:
            response = await client.get(
                url, params=params, follow_redirects=True, timeout=10.0
            )
        except httpx.HTTPError as exc:
            raise MetadataUnavailable(f"TVmaze request to {url} failed: {exc}") from exc
        if response.status_code == 429:
            if attempt == 0:
                delay = _retry_delay(response, retry_delay)
                logger.warning(
                    "TVmaze rate limited (429) for %s; retrying after %.1fs",
                    url,
                    delay,
                )
                await asyncio.sleep(delay)
                continue
            raise MetadataUnavailable(
                f"TVmaze rate limited (429) for {url} after one retry"
            )
        return response
    raise MetadataUnavailable(f"TVmaze request to {url} failed")  # unreachable


def _int_or_none(value) -> int | None:
    try:
        return int(value) if value is not None else None
    except (TypeError, ValueError):
        return None


def _float_or_none(value) -> float | None:
    try:
        return float(value) if value is not None else None
    except (TypeError, ValueError):
        return None


def _genres_from_show(show: dict) -> list[str]:
    raw = show.get("genres")
    if not isinstance(raw, list):
        return []
    genres: list[str] = []
    for item in raw:
        text = str(item).strip() if item is not None else ""
        if text and text not in genres:
            genres.append(text)
    return genres


def _rating_from_show(show: dict) -> float | None:
    rating = show.get("rating")
    if isinstance(rating, dict):
        return _float_or_none(rating.get("average"))
    return _float_or_none(rating)


def _image_url_from(data: dict) -> str | None:
    image = data.get("image") if isinstance(data.get("image"), dict) else {}
    return (image.get("medium") or image.get("original") or None)


def _runtime_seconds_from_episode(item: dict) -> int | None:
    """Episode ``runtime`` minutes -> seconds, falling back to the
    show-level ``averageRuntime`` minutes when the episode runtime is
    null (both keys may appear on TVmaze episode payloads)."""
    minutes = item.get("runtime")
    if minutes is None:
        minutes = item.get("averageRuntime")
    minutes_int = _int_or_none(minutes)
    return minutes_int * 60 if minutes_int is not None else None


def _candidate_from_show(show) -> MetadataCandidate | None:
    if not isinstance(show, dict):
        return None
    show_id = show.get("id")
    name = show.get("name")
    if show_id is None or not name:
        return None
    try:
        external_id = int(show_id)
    except (TypeError, ValueError):
        return None
    poster_url = _image_url_from(show)
    summary = show.get("summary")
    externals = show.get("externals") if isinstance(show.get("externals"), dict) else {}
    imdb_raw = externals.get("imdb")
    imdb_id = str(imdb_raw).strip() or None if imdb_raw else None
    return MetadataCandidate(
        external_source="tvmaze",
        external_id=external_id,
        name=str(name),
        year=parse_year(show.get("premiered")),
        poster_url=poster_url,
        overview=strip_html(summary if isinstance(summary, str) else None),
        backdrop_url=None,
        genres=_genres_from_show(show),
        rating=_rating_from_show(show),
        imdb_id=imdb_id,
    )


async def tvmaze_search(
    query: str,
    client: httpx.AsyncClient | None = None,
    retry_delay: float = _DEFAULT_RETRY_DELAY,
) -> list[MetadataCandidate]:
    """Search TVmaze shows by name. ``client`` is injectable for tests."""
    url = f"{BASE_URL}/search/shows"
    async with _client_or_new(client) as http:
        response = await _get_with_retry(
            http, url, params={"q": query}, retry_delay=retry_delay
        )
        if response.status_code == 404:
            return []
        if response.status_code != 200:
            raise MetadataUnavailable(
                f"TVmaze search failed with HTTP {response.status_code} for {url}"
            )
        try:
            payload = response.json()
        except ValueError as exc:
            raise MetadataUnavailable("TVmaze search returned invalid JSON") from exc

    if not isinstance(payload, list):
        return []
    candidates: list[MetadataCandidate] = []
    for item in payload:
        show = item.get("show") if isinstance(item, dict) else None
        if show is None and isinstance(item, dict) and "name" in item:
            show = item
        candidate = _candidate_from_show(show)
        if candidate is not None:
            candidates.append(candidate)
    return candidates


async def tvmaze_show(
    show_id: int | str,
    client: httpx.AsyncClient | None = None,
    retry_delay: float = _DEFAULT_RETRY_DELAY,
) -> MetadataCandidate | None:
    """Fetch one show by TVmaze id (``GET /shows/<id>``).

    Returns the candidate (genres/rating/poster parsed like search hits)
    or ``None`` on 404/unparseable payloads. HTTP/network failures raise
    :class:`MetadataUnavailable`, same as the other TVmaze fetches.
    """
    url = f"{BASE_URL}/shows/{show_id}"
    async with _client_or_new(client) as http:
        response = await _get_with_retry(http, url, retry_delay=retry_delay)
        if response.status_code == 404:
            return None
        if response.status_code != 200:
            raise MetadataUnavailable(
                f"TVmaze show failed with HTTP {response.status_code} for {url}"
            )
        try:
            payload = response.json()
        except ValueError as exc:
            raise MetadataUnavailable("TVmaze show returned invalid JSON") from exc
    return _candidate_from_show(payload)


async def tvmaze_episodes(
    show_id: int | str,
    client: httpx.AsyncClient | None = None,
    retry_delay: float = _DEFAULT_RETRY_DELAY,
) -> list[EpisodeMeta]:
    """Fetch the episode list for a TVmaze show id."""
    url = f"{BASE_URL}/shows/{show_id}/episodes"
    async with _client_or_new(client) as http:
        response = await _get_with_retry(http, url, retry_delay=retry_delay)
        if response.status_code != 200:
            raise MetadataUnavailable(
                f"TVmaze episodes failed with HTTP {response.status_code} for {url}"
            )
        try:
            payload = response.json()
        except ValueError as exc:
            raise MetadataUnavailable("TVmaze episodes returned invalid JSON") from exc

    if not isinstance(payload, list):
        return []
    episodes: list[EpisodeMeta] = []
    for item in payload:
        if not isinstance(item, dict):
            continue
        episodes.append(
            EpisodeMeta(
                season=_int_or_none(item.get("season")),
                number=_int_or_none(item.get("number")),
                name=item.get("name") or None,
                airdate=str(item.get("airdate")) if item.get("airdate") else None,
                runtime_seconds=_runtime_seconds_from_episode(item),
                image_url=_image_url_from(item),
                external_id=_int_or_none(item.get("id")),
            )
        )
    return episodes
