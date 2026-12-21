"""Resolve any CircleFTP URL to structured source folders.

Direct ``ftp*``/``index*`` folder URLs are fetched and parsed as directory
listings. When a folder contains season subfolders (``Mr.Robot.S01...``,
``Season 1 1080p`` ...) the resolver recurses one level into them and
returns one :class:`SourceFolder` per season folder, whose entries are the
episode files. A season folder URL returns a single folder of files; a
single video-file URL returns its parent folder with that one file. A
collection root (e.g. a TV-series index with show subfolders) is *not*
recursed into — it returns one folder whose entries are the show folders.

Spike findings for ``new.circleftp.net/content/<id>`` (probed 2026-12-11)
------------------------------------------------------------------------
The SPA at ``http://new.circleftp.net/content/73467`` is a React shell. Its
bundle (``/static/js/main.c4cd587c.js``) sets the API base to
``http://new.circleftp.net:5000/api`` and, in the bundle, only calls
``GET /index-links`` and ``/categories`` (plus admin variants); there is no
``/posts`` or ``/api/content`` string in the bundle. Live probes:

* ``GET http://new.circleftp.net/content/73467``        -> 200, React shell
* ``GET http://new.circleftp.net:5000/api/content/73467`` -> 404 JSON
* ``GET http://new.circleftp.net:5000/api/categories`` -> 200 JSON
* ``GET http://new.circleftp.net:5000/api/index-links`` -> 200 JSON
  ``{"indexLinks": [{"name": ..., "link": ..., "children": [...]}, ...]}``
* ``GET http://new.circleftp.net:5000/api/posts/73467`` -> **200 JSON**,
  contrary to the earlier planning assumption. The post is
  ``Example Title (TV Series 2015-2019) [Dual Audio] [Hin+Eng]`` with
  ``content: [{seasonName, episodes: [{link, title}, ...]}, ...]`` whose
  links point at ``ftp16.circleftp.net`` dubbed season folders
  (Seasons 1-3 only; no Season 4 in this post).

Decision: implement the ``/api/posts/<id>`` mapping — episode links are
grouped by their parent folder, preserving season order — because the
endpoint demonstrably works. It is undocumented (not referenced by the
current SPA bundle), so it is treated as best-effort: any failure (HTTP
error, non-JSON, no links) raises :class:`UnresolvableSourceError` with a
message telling the user to paste a direct CircleFTP folder URL instead.
All tests run offline against captured fixtures / ``httpx.MockTransport``.
"""

from __future__ import annotations

import asyncio
import logging
import re
import time
from collections import OrderedDict
from contextlib import asynccontextmanager
from dataclasses import dataclass, field, replace
from typing import TYPE_CHECKING
from urllib.parse import unquote, urljoin, urlsplit, urlunsplit

# httpx imported lazily at first real use (idle server stays lean).
if TYPE_CHECKING:
    import httpx

from app.scraper.listing import DirEntry, parse_listing
from app.scraper.naming import (
    is_video_file,
    parse_episode_tag,
    parse_season_folders,
    parse_season_number,
)

__all__ = [
    "API_BASE",
    "CIRCLEFLIX_UA",
    "INDEX_ROOTS",
    "IndexGroup",
    "IndexRoot",
    "SourceFolder",
    "TooManyRedirectsError",
    "UnresolvableSourceError",
    "UnsafeRedirectError",
    "circleftp_url_error",
    "fetch_index_roots",
    "fetch_index_tree",
    "get_with_guarded_redirects",
    "stream_with_guarded_redirects",
    "parse_index_tree",
    "parse_post_payload",
    "parse_season_folders",
    "resolve_source_url",
    "source_folders_from_post",
    "validate_circleftp_url",
]

API_BASE = "http://new.circleftp.net:5000/api"
INDEX_LINKS_URL = f"{API_BASE}/index-links"

# Descriptive User-Agent on every CircleFTP fetch we make (politeness pack):
# identifies the tool instead of httpx's fingerprintable default.
CIRCLEFLIX_UA = (
    "CircleFlix/0.2 (personal local media organizer — sequential listing fetches)"
)
# httpx encodes header values as latin-1/ascii, so the em-dash above cannot
# go on the wire verbatim; send the identical string with a hyphen instead.
_HEADER_UA = CIRCLEFLIX_UA.replace("—", "-")

# Retry-once backoff for the guarded GET helper (429 / 5xx per hop).
# ``_sleep`` / ``_monotonic`` are module attributes so tests can inject
# fakes without patching the stdlib globally.
RETRY_DELAY_SECONDS = 2.0
_sleep = asyncio.sleep
_monotonic = time.monotonic

# Live index-links payload cache (politeness pack): TTL 3600s, successful
# live payloads ONLY — the embedded fallback is never cached, and a failed
# live fetch never populates the cache.
INDEX_CACHE_TTL_SECONDS = 3600.0
_index_links_cache: tuple[float, object] | None = None

logger = logging.getLogger(__name__)

# Single-flight guard for the TTL cache below: concurrent misses share one
# upstream fetch. The lock is created lazily per running loop (tests use
# ``asyncio.run`` per case, and a lock must not bind to a dead loop).
_index_links_lock: asyncio.Lock | None = None
_index_links_lock_loop: asyncio.AbstractEventLoop | None = None


def _get_index_links_lock() -> asyncio.Lock:
    global _index_links_lock, _index_links_lock_loop
    loop = asyncio.get_running_loop()
    if _index_links_lock is None or _index_links_lock_loop is not loop:
        _index_links_lock = asyncio.Lock()
        _index_links_lock_loop = loop
    return _index_links_lock


def _clear_index_cache() -> None:
    """Drop the cached index-links payload (used by tests)."""
    global _index_links_cache
    _index_links_cache = None


_CONTENT_PATH_RE = re.compile(r"^/content/(\d+)/?$")

_FOLDER_GUIDANCE = (
    "Please paste a direct CircleFTP folder URL instead "
    "(an ftp*/index* folder link, e.g. "
    "http://ftp6.circleftp.net/FILE/English%20%26%20Foreign%20TV%20Series/)."
)


class UnresolvableSourceError(Exception):
    """Raised when a URL cannot be mapped to CircleFTP source folders.

    The message is user-facing and always contains folder guidance.
    """


class UnsafeRedirectError(ValueError):
    """A fetch (initial URL or a redirect hop) targets a non-CircleFTP host.

    Raised before the disallowed target is ever requested, so a
    ``*.circleftp.net`` URL redirecting to localhost/another host is
    never fetched server-side.
    """


class TooManyRedirectsError(ValueError):
    """A fetch exceeded the bounded manual redirect hop count."""


MAX_REDIRECTS = 5
_REDIRECT_STATUSES = {301, 302, 303, 307, 308}


def circleftp_url_error(url: str) -> str | None:
    """Shared SSRF allowlist: http/https on circleftp.net or a subdomain.

    Returns a user-facing error detail, or ``None`` when the URL passes.
    Used for initial URLs and re-validated on every redirect hop.
    """
    split = urlsplit(url)
    host = (split.hostname or "").rstrip(".").lower()
    if split.scheme.lower() not in {"http", "https"}:
        return (
            f"Unsupported scheme '{split.scheme or '(none)'}': "
            "only http/https CircleFTP URLs can be fetched"
        )
    if host != "circleftp.net" and not host.endswith(".circleftp.net"):
        return (
            f"Unsupported host '{host or url}': only circleftp.net hosts can be fetched"
        )
    return None


def validate_circleftp_url(url: str) -> None:
    """Raise :class:`UnsafeRedirectError` unless ``url`` passes the allowlist."""
    error = circleftp_url_error(url)
    if error is not None:
        raise UnsafeRedirectError(error)


async def get_with_guarded_redirects(
    client: "httpx.AsyncClient",
    url: str,
    *,
    max_redirects: int = MAX_REDIRECTS,
    retry_delay: float = RETRY_DELAY_SECONDS,
) -> "httpx.Response":
    """GET ``url`` following at most ``max_redirects`` redirects manually.

    Automatic redirect following is never used: the initial URL and every
    ``Location`` target are re-validated against the circleftp allowlist
    *before* being requested, so a redirect to a disallowed host raises
    :class:`UnsafeRedirectError` without fetching it. Exceeding the hop
    bound raises :class:`TooManyRedirectsError`.

    Politeness pack: every request (including injected clients) carries
    :data:`CIRCLEFLIX_UA`, and a 429 / 5xx response is retried ONCE per
    hop after ``retry_delay`` seconds (re-validating the URL first).
    Redirect handling is otherwise unchanged.
    """
    current = url
    redirects = 0
    while True:
        validate_circleftp_url(current)
        response = await client.get(
            current,
            follow_redirects=False,
            headers={"User-Agent": _HEADER_UA},
        )
        if response.status_code == 429 or response.status_code >= 500:
            await _sleep(retry_delay)
            validate_circleftp_url(current)
            response = await client.get(
                current,
                follow_redirects=False,
                headers={"User-Agent": _HEADER_UA},
            )
        if response.status_code not in _REDIRECT_STATUSES:
            return response
        location = response.headers.get("location")
        if not location:
            return response
        redirects += 1
        if redirects > max_redirects:
            raise TooManyRedirectsError(
                f"Too many redirects (>{max_redirects}) fetching {url}"
            )
        next_url = urljoin(current, location)
        validate_circleftp_url(next_url)
        current = next_url


@asynccontextmanager
async def stream_with_guarded_redirects(
    client: "httpx.AsyncClient",
    url: str,
    *,
    max_redirects: int = MAX_REDIRECTS,
    retry_delay: float = RETRY_DELAY_SECONDS,
):
    """Streaming twin of :func:`get_with_guarded_redirects`.

    Yields the final response inside ``client.stream(...)`` so callers can
    consume (and abandon) the body chunk-by-chunk — used by the poster
    fetch, which must abort as soon as the 5MB cap is exceeded instead of
    buffering the whole body first. Redirect re-validation, the hop bound,
    and the once-per-hop 429/5xx retry match the non-streaming helper.
    """
    current = url
    redirects = 0
    retried = False
    while True:
        validate_circleftp_url(current)
        advance = False
        pause = False
        async with client.stream(
            "GET",
            current,
            follow_redirects=False,
            headers={"User-Agent": _HEADER_UA},
            timeout=30,
        ) as response:
            if response.status_code == 429 or response.status_code >= 500:
                if not retried:
                    retried = True
                    advance = True
                    pause = True
                else:
                    yield response
                    return
            elif response.status_code in _REDIRECT_STATUSES:
                location = response.headers.get("location")
                if not location:
                    yield response
                    return
                redirects += 1
                if redirects > max_redirects:
                    raise TooManyRedirectsError(
                        f"Too many redirects (>{max_redirects}) fetching {url}"
                    )
                next_url = urljoin(current, location)
                validate_circleftp_url(next_url)
                current = next_url
                retried = False
                advance = True
            else:
                yield response
                return
        if pause:
            validate_circleftp_url(current)
            await _sleep(retry_delay)
        if advance:
            continue


@dataclass(frozen=True)
class IndexRoot:
    """One leaf link from ``GET /api/index-links`` (name + folder URL)."""

    name: str
    url: str

    @property
    def link(self) -> str:
        """Alias matching the API's ``link`` field name."""
        return self.url


@dataclass(frozen=True)
class IndexGroup:
    """A named group of index roots (one top-level tree node + its leaves)."""

    name: str
    roots: list[IndexRoot] = field(default_factory=list)


# Fallback mirror of GET /api/index-links, captured live 2026-12-11.
# fetch_index_roots() prefers the live API and falls back to this list.
INDEX_ROOTS: list[IndexRoot] = [
    IndexRoot("Animation Movies", "http://ftp5.circleftp.net/FILE/Animation%20Movies/"),
    IndexRoot(
        "Animation Dubbed Movies",
        "http://ftp5.circleftp.net/FILE/Animation%20Dubbed%20Movies/",
    ),
    IndexRoot(
        "English Movies 1 (1995-2015)",
        "http://index.circleftp.net/FILE/English%20Movies/",
    ),
    IndexRoot(
        "English Movies 2 (2016-2024)",
        "http://index2.circleftp.net/FILE/English%20Movies/",
    ),
    IndexRoot(
        "English & Foreign Dubbed 1  (1995-2015)",
        "http://index.circleftp.net/FILE/English%20%26%20Foreign%20Dubbed%20Movies/",
    ),
    IndexRoot(
        "English & Foreign Dubbed 2 (2016-2024)",
        "http://index2.circleftp.net/FILE/English%20%26%20Foreign%20Dubbed%20Movies/",
    ),
    IndexRoot(
        "Foreign Language Movies ",
        "http://ftp5.circleftp.net/FILE/Foreign%20Language%20Movies/",
    ),
    IndexRoot("Hindi Movies", "http://index1.circleftp.net/FILE/Hindi%20Movies/"),
    IndexRoot(
        "Tamil Telugu & Others (2000-2023)",
        "http://ftp17.circleftp.net/FILE/Tamil%20Telugu%20%26%20Others/",
    ),
    IndexRoot(
        "Tamil Telugu & Others (2024-)",
        "http://ftp13.circleftp.net/FILE/Tamil%20Telugu%20%26%20Others/",
    ),
    IndexRoot(
        "Tamil Telugu & Others Hindi Dubbed (2000-2023)",
        "http://ftp17.circleftp.net/FILE/Tamil%20Telugu%20%26%20Others%20Hindi%20Dubbed/",
    ),
    IndexRoot(
        "Tamil Telugu & Others Hindi Dubbed (2024-)",
        "http://ftp13.circleftp.net/FILE/Tamil%20Telugu%20%26%20Others%20Hindi%20Dubbed/",
    ),
    IndexRoot(
        "English & Foreign TV Series FTP 4",
        "http://ftp4.circleftp.net/FILE/English%20%26%20Foreign%20TV%20Series/",
    ),
    IndexRoot(
        "English & Foreign TV Series FTP 6",
        "http://ftp6.circleftp.net/FILE/English%20%26%20Foreign%20TV%20Series/",
    ),
    IndexRoot(
        "English & Foreign TV Series FTP 9",
        "http://ftp9.circleftp.net/FILE/English%20%26%20Foreign%20TV%20Series/",
    ),
    IndexRoot(
        "English & Foreign TV Series FTP 10",
        "http://ftp10.circleftp.net/FILE/File/English%20%26%20Foreign%20TV%20Series/",
    ),
    IndexRoot(
        "English & Foreign TV Series FTP 12",
        "http://ftp12.circleftp.net/FILE/English%20%26%20Foreign%20TV%20Series/",
    ),
    IndexRoot(
        "English & Foreign TV Series FTP 11",
        "http://ftp11.circleftp.net/FILE/English%20%26%20Foreign%20TV%20Series/",
    ),
    IndexRoot(
        "English & Foreign TV Series FTP 7",
        "http://ftp7.circleftp.net/FILE/English%20%26%20Foreign%20TV%20Series/",
    ),
    IndexRoot(
        "English & Foreign Anime TV Series 1",
        "http://ftp15.circleftp.net/FILE/English%20%26%20Foreign%20Anime%20Series/",
    ),
    IndexRoot(
        "English & Foreign Anime TV Series 2",
        "http://ftp17.circleftp.net/FILE/English%20%26%20Foreign%20Anime%20Series/",
    ),
    IndexRoot("Hindi TV Series", "http://ftp8.circleftp.net/FILE/Hindi%20TV%20Series/"),
    IndexRoot(
        "Dubbed TV Series & Shows",
        "http://ftp16.circleftp.net/FILE/Dubbed%20TV%20Series%20%26%20Shows/",
    ),
    IndexRoot("Indian TV Shows", "http://ftp8.circleftp.net/FILE/Indian%20TV%20Shows/"),
    IndexRoot(
        "English Awards", "http://ftp5.circleftp.net/FILE/English%20Awards%20Show/"
    ),
    IndexRoot("Hindi Awards", "http://ftp8.circleftp.net/FILE/Hindi%20Awards%20Shows/"),
    IndexRoot(
        "Mobile Apps & Games",
        "http://ftp3.circleftp.net/FILE/Android%20Apps%20%26%20Games/",
    ),
    IndexRoot("Software", "http://ftp3.circleftp.net/FILE/Software/"),
    IndexRoot("Games 1", "http://ftp2.circleftp.net/FILE/GAMES%20-%20PC/"),
    IndexRoot("Games 2", "http://ftp14.circleftp.net/FILE/GAMES%20-%20PC%202/"),
    IndexRoot("Games 3", "http://ftp18.circleftp.net/FILE/GAMES%20-%20PC%203/"),
    IndexRoot("PC Games Backup", "http://ftp14.circleftp.net/FILE/PC%20Game%20Backup/"),
    IndexRoot("Console Games", "http://ftp14.circleftp.net/FILE/Consoles%20Game/"),
    IndexRoot("WWE", "http://ftp5.circleftp.net/FILE/WWE%20Wrestling/"),
    IndexRoot(
        "Tutorial & Courses",
        "http://ftp3.circleftp.net/FILE/Tutorials%20%26%20Training/",
    ),
    IndexRoot("Documentary", "http://ftp5.circleftp.net/FILE/Documentary/"),
]


@dataclass
class SourceFolder:
    """A resolved folder: its URL, host, guessed kind, and listing entries."""

    base_url: str
    host: str
    kind_guess: str
    entries: list[DirEntry] = field(default_factory=list)


@asynccontextmanager
async def _client_or_new(client: httpx.AsyncClient | None):
    if client is not None:
        yield client
    else:
        import httpx  # lazy: see TYPE_CHECKING note above

        async with httpx.AsyncClient(
            timeout=30,
            follow_redirects=False,
            headers={"User-Agent": _HEADER_UA},
        ) as new_client:
            yield new_client


def _flatten_index_links(payload) -> list[IndexRoot]:
    roots: list[IndexRoot] = []
    seen: set[str] = set()

    def walk(nodes) -> None:
        if not isinstance(nodes, list):
            return
        for node in nodes:
            if not isinstance(node, dict):
                continue
            link = str(node.get("link") or "").strip()
            name = str(node.get("name") or "").strip()
            if link.startswith("http") and link not in seen:
                seen.add(link)
                roots.append(IndexRoot(name=name, url=link))
            walk(node.get("children"))

    if isinstance(payload, dict):
        walk(payload.get("indexLinks"))
    elif isinstance(payload, list):
        walk(payload)
    return roots


async def _fetch_index_links_payload(
    client: httpx.AsyncClient | None = None,
):
    """Live index-links payload, cached 3600s (successful payloads only).

    Returns ``None`` when the live fetch fails (or yields no roots), so
    callers degrade to the embedded fallback. Fallback payloads are never
    cached: the next call retries the live fetch.
    """
    global _index_links_cache
    if _index_links_cache is not None:
        cached_at, payload = _index_links_cache
        if _monotonic() - cached_at < INDEX_CACHE_TTL_SECONDS:
            return payload
        _index_links_cache = None
    # Single-flight: concurrent misses queue on the lock; waiters re-check
    # the cache inside and share the one upstream fetch.
    async with _get_index_links_lock():
        if _index_links_cache is not None:
            cached_at, payload = _index_links_cache
            if _monotonic() - cached_at < INDEX_CACHE_TTL_SECONDS:
                return payload
            _index_links_cache = None
        async with _client_or_new(client) as http:
            response = await get_with_guarded_redirects(http, INDEX_LINKS_URL)
            if response.status_code != 200:
                return None
            payload = response.json()
            if not _flatten_index_links(payload):
                return None
            _index_links_cache = (_monotonic(), payload)
            return payload


async def fetch_index_roots(
    client: httpx.AsyncClient | None = None,
) -> list[IndexRoot]:
    """Fetch index roots live; degrade to the embedded INDEX_ROOTS offline."""
    import httpx  # lazy: for the HTTPError clause below

    try:
        payload = await _fetch_index_links_payload(client)
        if payload is None:
            return list(INDEX_ROOTS)
        roots = _flatten_index_links(payload)
        return roots or list(INDEX_ROOTS)
    except (httpx.HTTPError, ValueError) as exc:
        # Expected fetch/parse failures (transport, bad JSON, unsafe
        # redirects — the latter two are ValueErrors): quiet fallback.
        logger.warning(
            "index roots live fetch failed, using embedded fallback: %s", exc
        )
        return list(INDEX_ROOTS)
    except Exception:  # noqa: BLE001 - fallback stands, but programming
        # errors must not vanish silently: surface with a traceback.
        logger.warning(
            "index roots live fetch failed unexpectedly, using embedded fallback",
            exc_info=True,
        )
        return list(INDEX_ROOTS)


def _fallback_group_name(root: IndexRoot) -> str:
    """Best-effort group for an embedded INDEX_ROOTS entry (no tree data)."""
    name = root.name.lower()
    if "award" in name:
        return "Award Shows"
    if "movie" in name:
        return "Movies"
    if "tv" in name or "series" in name or "shows" in name:
        return "TV Series"
    if "game" in name or "software" in name or "apps" in name:
        return "Apps & Games"
    return "Other"


def _fallback_index_tree() -> list[IndexGroup]:
    groups: "OrderedDict[str, list[IndexRoot]]" = OrderedDict()
    for root in INDEX_ROOTS:
        groups.setdefault(_fallback_group_name(root), []).append(root)
    return [IndexGroup(name=name, roots=roots) for name, roots in groups.items()]


def parse_index_tree(payload) -> list[IndexGroup]:
    """Parse an ``index-links`` payload into top-level groups + leaf roots.

    Top-level nodes with children become one group named after the node
    (``Movies``, ``TV Series``, ``Games`` ...); top-level leaf links are
    collected into a trailing ``Other`` group. Duplicate URLs keep only
    their first occurrence.
    """
    nodes = []
    if isinstance(payload, dict):
        nodes = payload.get("indexLinks") or []
    elif isinstance(payload, list):
        nodes = payload
    if not isinstance(nodes, list):
        return []

    groups: list[IndexGroup] = []
    other: list[IndexRoot] = []
    seen: set[str] = set()

    def collect(node_list) -> list[IndexRoot]:
        roots: list[IndexRoot] = []

        def walk(items) -> None:
            if not isinstance(items, list):
                return
            for item in items:
                if not isinstance(item, dict):
                    continue
                link = str(item.get("link") or "").strip()
                name = str(item.get("name") or "").strip()
                if link.startswith("http") and link not in seen:
                    seen.add(link)
                    roots.append(IndexRoot(name=name, url=link))
                walk(item.get("children"))

        walk(node_list)
        return roots

    for node in nodes:
        if not isinstance(node, dict):
            continue
        children = node.get("children")
        link = str(node.get("link") or "").strip()
        name = str(node.get("name") or "").strip()
        if isinstance(children, list) and children:
            roots = collect(children)
            if roots:
                groups.append(IndexGroup(name=name or "Other", roots=roots))
        elif link.startswith("http"):
            roots = collect([node])
            other.extend(roots)
    if other:
        groups.append(IndexGroup(name="Other", roots=other))
    return groups


async def fetch_index_tree(
    client: httpx.AsyncClient | None = None,
) -> list[IndexGroup]:
    """Fetch the grouped index tree live; degrade to a grouped fallback.

    Successful live payloads are cached for 3600s (see
    :func:`_fetch_index_links_payload`); fallbacks are not cached.
    """
    try:
        payload = await _fetch_index_links_payload(client)
        if payload is None:
            return _fallback_index_tree()
        groups = parse_index_tree(payload)
        return groups or _fallback_index_tree()
    except Exception:
        return _fallback_index_tree()


def _guess_kind(
    base_url: str,
    entries: list[DirEntry],
    payload_type: str | None = None,
) -> str:
    if payload_type:
        mapped = {
            "series": "tv",
            "tv": "tv",
            "show": "tv",
            "movie": "movie",
        }.get(payload_type.strip().lower())
        if mapped:
            return mapped
    for entry in entries:
        if (
            not entry.is_dir
            and is_video_file(entry.name)
            and parse_episode_tag(entry.name)
        ):
            return "tv"
    for entry in entries:
        if entry.is_dir and parse_season_number(entry.name) is not None:
            return "tv"
    unquoted_path = unquote(urlsplit(base_url).path).lower()
    if "tv series" in unquoted_path or "tv shows" in unquoted_path:
        return "tv"
    if any(not e.is_dir and is_video_file(e.name) for e in entries):
        return "movie"
    return "unknown"


def _ensure_trailing_slash(url: str) -> str:
    """Folder URL with exactly one trailing ``/`` on the path.

    Query and fragment are stripped first, so a base URL carrying ``?x=1``
    never degenerates into ``.../?x=1/...``.
    """
    split = urlsplit(url)
    path = split.path or ""
    if not path.endswith("/"):
        path += "/"
    return urlunsplit((split.scheme, split.netloc, path, "", ""))


def _parent_folder_url(file_url: str) -> str:
    split = urlsplit(file_url)
    parent_path = split.path.rsplit("/", 1)[0] + "/"
    return urlunsplit((split.scheme, split.netloc, parent_path, "", ""))


def _entry_name(url: str) -> str:
    return unquote(urlsplit(url).path.rstrip("/").rsplit("/", 1)[-1])


def source_folders_from_post(payload) -> list[SourceFolder]:
    """Map a ``/api/posts/<id>`` payload to folders grouped by parent link.

    Structured ``content[].episodes[].link`` entries are used first (in
    season order); otherwise every ``link`` string in the payload is
    collected recursively. Sizes/dates are absent from the post API, so
    entries carry ``size_bytes=None`` and ``modified=None``.
    """
    if not isinstance(payload, dict):
        return []
    payload_type = payload.get("type") if isinstance(payload.get("type"), str) else None

    groups: "OrderedDict[str, list[DirEntry]]" = OrderedDict()
    seen: set[str] = set()

    def add_link(link: str) -> None:
        if not isinstance(link, str) or not link.startswith("http"):
            return
        link = link.strip()
        if link in seen:
            return
        seen.add(link)
        parent = _parent_folder_url(link)
        entry = DirEntry(
            name=_entry_name(link),
            url=link,
            size_bytes=None,
            is_dir=urlsplit(link).path.endswith("/"),
            modified=None,
        )
        groups.setdefault(parent, []).append(entry)

    content = payload.get("content")
    if isinstance(content, str):
        # singleVideo posts: content is a direct file URL string.
        add_link(content.strip())
    if isinstance(content, list):
        for item in content:
            if isinstance(item, str):
                add_link(item.strip())
            elif isinstance(item, dict) and isinstance(item.get("episodes"), list):
                for episode in item["episodes"]:
                    if isinstance(episode, dict):
                        add_link(str(episode.get("link") or ""))

    if not groups:

        def walk(node) -> None:
            if isinstance(node, dict):
                for key, value in node.items():
                    if key == "link" and isinstance(value, str):
                        add_link(value)
                    else:
                        walk(value)
            elif isinstance(node, list):
                for value in node:
                    walk(value)

        walk(payload)

    folders: list[SourceFolder] = []
    for parent_url, entries in groups.items():
        folders.append(
            SourceFolder(
                base_url=parent_url,
                host=urlsplit(parent_url).hostname or "",
                kind_guess=_guess_kind(parent_url, entries, payload_type),
                entries=entries,
            )
        )
    return folders


# Alias with a parser-flavoured name for callers/tests that prefer it.
parse_post_payload = source_folders_from_post


async def _fetch_listing(url: str, client: httpx.AsyncClient) -> list[DirEntry]:
    try:
        response = await get_with_guarded_redirects(client, url)
    except (UnsafeRedirectError, TooManyRedirectsError) as exc:
        raise UnresolvableSourceError(f"{exc}. " + _FOLDER_GUIDANCE) from exc
    if response.status_code != 200:
        raise UnresolvableSourceError(
            f"Could not fetch folder {url} (HTTP {response.status_code}). "
            + _FOLDER_GUIDANCE
        )
    return parse_listing(response.text, url)


#: Cap for posts size enrichment: at most this many distinct parent
#: folders are fetched (sequentially) to fill sizes; the rest stay None.
MAX_ENRICH_FOLDERS = 12


async def _enrich_post_folder_sizes(
    folders: list[SourceFolder], client: httpx.AsyncClient
) -> list[SourceFolder]:
    """Fill ``size_bytes`` for posts-resolved entries from folder listings.

    The posts API carries no sizes, so for each distinct parent folder
    (at most :data:`MAX_ENRICH_FOLDERS`, sequentially, guarded) the folder
    listing is fetched ONCE and sizes are matched by exact URL-decoded
    basename. A missing/failed folder leaves its entries at ``None`` —
    sizes are never fabricated — and never fails the resolve.
    """
    for folder in folders[:MAX_ENRICH_FOLDERS]:
        try:
            listing = await _fetch_listing(folder.base_url, client)
        except Exception:  # noqa: BLE001 - enrichment is best-effort only
            continue
        sizes = {
            unquote(entry.name): entry.size_bytes
            for entry in listing
            if entry.size_bytes is not None
        }
        if not sizes:
            continue
        folder.entries = [
            replace(entry, size_bytes=sizes[entry.name])
            if entry.name in sizes
            else entry
            for entry in folder.entries
        ]
    return folders


async def _resolve_content(
    content_id: str, client: httpx.AsyncClient
) -> list[SourceFolder]:
    # Deferred import: posts.py imports the guarded helpers from this
    # module, so importing it at module load would be a cycle.
    from app.scraper.posts import PostsApiError, fetch_post_detail

    try:
        payload = await fetch_post_detail(content_id, client=client)
    except PostsApiError as exc:
        raise UnresolvableSourceError(
            f"Could not resolve this content link ({exc}). " + _FOLDER_GUIDANCE
        ) from exc
    folders = source_folders_from_post(payload)
    if not folders:
        raise UnresolvableSourceError(
            "This content link contains no downloadable folder links. "
            + _FOLDER_GUIDANCE
        )
    return await _enrich_post_folder_sizes(folders, client)


async def _resolve_source_url(
    url: str, client: httpx.AsyncClient
) -> list[SourceFolder]:
    import httpx  # lazy: for the HTTPError clauses below

    split = urlsplit(url)
    host = (split.hostname or "").lower()

    content_match = _CONTENT_PATH_RE.match(split.path)
    if content_match and host == "new.circleftp.net":
        return await _resolve_content(content_match.group(1), client)

    is_circleftp = host == "circleftp.net" or host.endswith(".circleftp.net")
    if not is_circleftp or host == "new.circleftp.net":
        raise UnresolvableSourceError(
            f"Unsupported URL host '{host or url}'. " + _FOLDER_GUIDANCE
        )

    if is_video_file(split.path) and not split.path.endswith("/"):
        entry = DirEntry(
            name=_entry_name(url),
            url=urlunsplit((split.scheme, split.netloc, split.path, split.query, "")),
            size_bytes=None,
            is_dir=False,
            modified=None,
        )
        return [
            SourceFolder(
                base_url=_parent_folder_url(url),
                host=host,
                kind_guess=_guess_kind(url, [entry]),
                entries=[entry],
            )
        ]

    folder_url = _ensure_trailing_slash(url)
    try:
        entries = await _fetch_listing(folder_url, client)
    except httpx.HTTPError as exc:
        raise UnresolvableSourceError(
            f"Could not fetch folder {folder_url} ({exc}). " + _FOLDER_GUIDANCE
        ) from exc
    if not entries:
        raise UnresolvableSourceError(
            f"No entries found in folder {folder_url}. " + _FOLDER_GUIDANCE
        )

    seasons = parse_season_folders(entries)
    if seasons:
        folders: list[SourceFolder] = []
        for _number, season_entry in seasons:
            season_url = _ensure_trailing_slash(season_entry.url)
            try:
                season_entries = await _fetch_listing(season_url, client)
            except (httpx.HTTPError, UnresolvableSourceError):
                continue
            if season_entries:
                folders.append(
                    SourceFolder(
                        base_url=season_url,
                        host=urlsplit(season_url).hostname or host,
                        kind_guess="tv",
                        entries=season_entries,
                    )
                )
        if folders:
            return folders
        raise UnresolvableSourceError(
            f"Could not fetch any season folder under {folder_url}. " + _FOLDER_GUIDANCE
        )

    return [
        SourceFolder(
            base_url=folder_url,
            host=host,
            kind_guess=_guess_kind(folder_url, entries),
            entries=entries,
        )
    ]


async def resolve_source_url(
    url: str, client: httpx.AsyncClient | None = None
) -> list[SourceFolder]:
    """Resolve a CircleFTP URL to structured source folders.

    Supports direct ``ftp*``/``index*`` folder URLs (recursing one level
    into season subfolders), direct video-file URLs, and
    ``new.circleftp.net/content/<id>`` via the ``/api/posts/<id>`` mapping
    described in the module docstring. Anything else — or any fetch failure
    on the content path — raises :class:`UnresolvableSourceError` with
    folder guidance. ``client`` is injectable for offline tests
    (``httpx.MockTransport``); production callers omit it.
    """
    cleaned = (url or "").strip()
    if not cleaned:
        raise UnresolvableSourceError("Empty URL. " + _FOLDER_GUIDANCE)
    async with _client_or_new(client) as http:
        return await _resolve_source_url(cleaned, http)
