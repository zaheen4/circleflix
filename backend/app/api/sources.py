"""Scrape-only source preview: ``POST /api/sources/resolve``.

The preview turns the resolver's leaf ``SourceFolder`` list into the shape
the Add flow renders (folders, per-file season/episode tags, size totals
per quality). Size honesty is load-bearing: posts-API imports carry
``size_bytes=None``, so any total covering an unknown size is ``null`` —
never a fabricated ``0``. Files in a TV folder that fail episode-tag
parsing are listed explicitly as unmatched (with the folder-derived
season number when the folder name carries one).
"""

import logging
import os
import re
import tempfile
from pathlib import Path, PurePosixPath
from typing import TYPE_CHECKING
from urllib.parse import unquote, urlsplit

from fastapi import APIRouter, Depends, HTTPException
from fastapi.responses import Response
from sqlalchemy.orm import Session

from app.config import resolve_state_dir
from app.db import get_session
from app.models import Title
from app.scraper.listing import DirEntry, parse_listing
from app.scraper.naming import (
    is_video_file,
    parse_episode_tag,
    parse_quality,
    parse_season_number,
    parse_show_folder,
)
from app.scraper.posts import fetch_poster_bytes, search_posts, valid_image_filename
from app.scraper.resolver import (
    SourceFolder,
    TooManyRedirectsError,
    UnresolvableSourceError,
    UnsafeRedirectError,
    _client_or_new,
    circleftp_url_error,
    fetch_index_tree,
    get_with_guarded_redirects,
    resolve_source_url,
)
from app.schemas import (
    FolderEntryOut,
    FolderListOut,
    IndexRootOut,
    PostSearchOut,
    PostSummaryOut,
    PossibleDuplicateOut,
    PreviewEpisodeOut,
    PreviewFolderOut,
    QualityTotalOut,
    ResolveOut,
    ResolveRequest,
    SourceRootsOut,
    TitleOut,
    UnifiedSearchOut,
)

if TYPE_CHECKING:
    import httpx

logger = logging.getLogger(__name__)

router = APIRouter(prefix="/api/sources", tags=["sources"])
# Unified search lives at /api/search (not under the /api/sources prefix);
# it is wired alongside this router in app.main.
search_router = APIRouter(tags=["search"])

__all__ = [
    "aggregate_kind",
    "build_preview",
    "derive_identity",
    "find_possible_duplicate",
    "folder_season_number",
    "router",
    "search_router",
    "total_or_none",
]


def folder_season_number(folder: SourceFolder) -> int | None:
    """Season number encoded in the folder URL's last path segment, if any."""
    last = unquote(urlsplit(folder.base_url).path).rstrip("/").rsplit("/", 1)[-1]
    return parse_season_number(last) if last else None


def _video_entries(folder: SourceFolder):
    return [e for e in folder.entries if not e.is_dir and is_video_file(e.name)]


def aggregate_kind(folders: list[SourceFolder]) -> str:
    """Overall kind for a resolved folder set: ``"tv"`` | ``"movie"`` | ``"unknown"``.

    A parseable episode tag anywhere is the strongest TV signal; otherwise
    the resolver's per-folder guesses decide, and a folder of untagged
    video files with no guess is treated as a movie.
    """
    guesses = {(f.kind_guess or "").strip().lower() for f in folders}
    videos = [e for f in folders for e in _video_entries(f)]
    if any(parse_episode_tag(e.name) is not None for e in videos):
        return "tv"
    if "tv" in guesses:
        return "tv"
    if "movie" in guesses:
        return "movie"
    if videos:
        return "movie"
    return "unknown"


def total_or_none(sizes: list[int | None]) -> int | None:
    """Sum of sizes, or ``None`` when empty or any size is unknown."""
    if not sizes or any(s is None for s in sizes):
        return None
    return sum(s for s in sizes if s is not None)


# ------------------------------------------------------- title name derivation
# (Moved here from api/library.py so the resolve preview can suggest the
# same identity add-title will use; library imports it back from here.)

_QUALITY_TOKENS = {
    "480p",
    "540p",
    "576p",
    "720p",
    "1080p",
    "1440p",
    "2160p",
    "4k",
    "uhd",
    "bluray",
    "blu-ray",
    "webdl",
    "web-dl",
    "webrip",
    "web",
    "hdrip",
    "dvdrip",
    "brrip",
    "bdrip",
    "x264",
    "x265",
    "h264",
    "h265",
    "hevc",
    "xvid",
    "aac",
    "ac3",
    "dts",
    "hdr",
    "remux",
    "proper",
    "repack",
    "internal",
    "limited",
}
_EPISODE_TAG_RE = re.compile(
    r"(?<![a-z0-9])s\d{1,2}[.\-_ ]*e\d{1,3}(?!\d)"
    r"|(?<![0-9a-z])\d{1,2}x\d{1,3}(?![0-9a-z])",
    re.IGNORECASE,
)
_PAREN_YEAR_RE = re.compile(r"\(\s*((?:19|20)\d{2})\b[^)]*\)")


def _humanize_filename(filename: str) -> tuple[str, int | None]:
    """Best-effort (title, year) from a media filename.

    Cuts at the episode tag / parenthesised year / quality tokens, drops a
    bare year token, and title-cases an all-lowercase result.
    """
    stem = PurePosixPath(filename.rstrip("/")).stem
    year: int | None = None
    paren = _PAREN_YEAR_RE.search(stem)
    if paren:
        year = int(paren.group(1))
        stem = stem[: paren.start()]
    tag = _EPISODE_TAG_RE.search(stem)
    if tag:
        stem = stem[: tag.start()]
    tokens_out: list[str] = []
    for token in (t for t in re.split(r"[._\-]+", stem) if t):
        low = token.lower().strip("()[]")
        if re.fullmatch(r"(?:19|20)\d{2}", low):
            year = year or int(low)
            break
        if low in _QUALITY_TOKENS or low == "season" or re.fullmatch(r"s\d{1,2}", low):
            break
        tokens_out.append(token.strip("()[]"))
    name = " ".join(tokens_out).strip()
    if name and name == name.lower():
        name = name.title()
    return name, year


def derive_identity(folders: list[SourceFolder], preview) -> tuple[str, int | None]:
    """Suggested (name, year) for a resolved source (preview + add-title)."""
    # Common ancestor segment with a parenthesised year, e.g. the series
    # root "Example Title (TV Series 2015-2019)" above the S01-S04 leaf folders.
    segment_lists = [
        [s for s in unquote(urlsplit(f.base_url).path).split("/") if s] for f in folders
    ]
    if segment_lists:
        common: list[str] = []
        for group in zip(*segment_lists):
            if len(set(group)) == 1:
                common.append(group[0])
            else:
                break
        if common:
            name, year = parse_show_folder(common[-1])
            if year is not None:
                return name, year
    # First video filename.
    for folder_preview in preview.folders:
        for episode in folder_preview.episodes:
            name, year = _humanize_filename(episode.filename)
            if name:
                return name, year
    # Last resort: a folder's last path segment.
    for folder in folders:
        last = unquote(urlsplit(folder.base_url).path).rstrip("/").rsplit("/", 1)[-1]
        name, year = _humanize_filename(last)
        if name:
            return name, year
    return "Unknown title", None


def _normalize_title_name(name: str | None) -> str:
    text = re.sub(r"[^a-z0-9]+", " ", (name or "").lower()).strip()
    text = re.sub(r"\s+", " ", text)
    if text.startswith("the "):
        text = text[4:]
    return text


def find_possible_duplicate(
    session: Session, folders: list[SourceFolder], preview: ResolveOut
) -> PossibleDuplicateOut | None:
    """Existing title matching the preview's suggested identity, if any.

    Matches on normalized name (lowercased, punctuation-collapsed) plus
    year (equal, or either side unknown — the metadata-matcher's rule).
    """
    suggested_name, suggested_year = derive_identity(folders, preview)
    normalized = _normalize_title_name(suggested_name)
    if not normalized:
        return None
    for title in session.query(Title).order_by(Title.id).all():
        if _normalize_title_name(title.name) != normalized:
            continue
        if (
            suggested_year is None
            or title.year is None
            or int(title.year) == int(suggested_year)
        ):
            return PossibleDuplicateOut(title_id=int(title.id), name=title.name)
    return None


def _quality_sort_key(quality: str | None) -> tuple[int, int]:
    if quality is None:
        return (1, 0)
    try:
        return (0, -int(str(quality).rstrip("pP")))
    except ValueError:
        return (0, 0)


def build_preview(folders: list[SourceFolder], url: str) -> ResolveOut:
    """Build the resolve-preview payload shared by preview and add-by-URL."""
    kind = aggregate_kind(folders)
    preview_folders: list[PreviewFolderOut] = []
    sizes_by_quality: dict[str | None, list[int | None]] = {}
    all_sizes: list[int | None] = []
    all_unmatched: list[str] = []
    episode_count = 0

    for folder in folders:
        folder_season = folder_season_number(folder)
        episodes: list[PreviewEpisodeOut] = []
        for entry in _video_entries(folder):
            tag = parse_episode_tag(entry.name)
            if tag is not None:
                season_number, number = tag
                matched = True
            elif kind == "tv":
                # TV file without an episode tag: unmatched, but the
                # season folder name (when present) still identifies the
                # season; the episode number stays unknown (None).
                season_number, number = folder_season, None
                matched = False
            else:
                season_number, number = None, None
                matched = True
            quality = parse_quality(entry.name)
            episodes.append(
                PreviewEpisodeOut(
                    filename=entry.name,
                    file_url=entry.url,
                    size_bytes=entry.size_bytes,
                    quality=quality,
                    season_number=season_number,
                    number=number,
                    matched=matched,
                )
            )
            sizes_by_quality.setdefault(quality, []).append(entry.size_bytes)
        episode_count += len(episodes)
        all_sizes.extend(e.size_bytes for e in episodes)
        unmatched = [e.filename for e in episodes if not e.matched]
        all_unmatched.extend(unmatched)
        preview_folders.append(
            PreviewFolderOut(
                base_url=folder.base_url,
                host=folder.host,
                kind_guess=folder.kind_guess,
                season_number=folder_season,
                episodes=episodes,
                subfolders=[e.name for e in folder.entries if e.is_dir],
                unmatched_filenames=unmatched,
                total_bytes=total_or_none([e.size_bytes for e in episodes]),
            )
        )

    qualities = [
        QualityTotalOut(
            quality=quality,
            episode_count=len(sizes),
            total_bytes=total_or_none(sizes),
        )
        for quality, sizes in sorted(
            sizes_by_quality.items(), key=lambda kv: _quality_sort_key(kv[0])
        )
    ]
    return ResolveOut(
        url=url,
        kind_guess=kind,
        episode_count=episode_count,
        total_bytes=total_or_none(all_sizes),
        folders=preview_folders,
        qualities=qualities,
        unmatched_filenames=all_unmatched,
    )


@router.post("/resolve", response_model=ResolveOut)
async def resolve_source(
    payload: ResolveRequest, session: Session = Depends(get_session)
) -> ResolveOut:
    """Scrape-only preview of a CircleFTP URL (no DB writes)."""
    try:
        folders = await resolve_source_url(payload.url)
    except UnresolvableSourceError as exc:
        raise HTTPException(status_code=422, detail=str(exc)) from exc
    preview = build_preview(folders, payload.url)
    preview.possible_duplicate = find_possible_duplicate(session, folders, preview)
    return preview


@router.get("/search", response_model=PostSearchOut)
async def search_circleftp_posts(q: str = "") -> PostSearchOut:
    """Fuzzy CircleFTP posts search (bridge discovery; cached upstream 5m)."""
    cleaned = (q or "").strip()
    if len(cleaned) < 2:
        raise HTTPException(status_code=400, detail="Type at least 2 characters")
    try:
        results = await search_posts(cleaned)
    except Exception as exc:  # noqa: BLE001 - upstream failure surfaces as 502
        raise HTTPException(
            status_code=502, detail=f"CircleFTP search failed: {exc}"
        ) from exc
    return PostSearchOut(
        results=[
            PostSummaryOut(
                post_id=result.post_id,
                name=result.name,
                year=result.year,
                quality=result.quality,
                type=result.type,
                image_url=result.image_url,
                image_filename=result.image_filename,
                categories=list(result.categories),
            )
            for result in results
        ]
    )


@search_router.get("/api/search", response_model=UnifiedSearchOut)
async def unified_search(
    q: str = "", session: Session = Depends(get_session)
) -> UnifiedSearchOut:
    """Unified search: library titles + remote CircleFTP posts, grouped.

    Library: case-insensitive name contains, starts-with matches first
    then name asc, limit 8. Remote: the cached posts search, top 8; any
    upstream failure degrades to ``remote=[]`` with ``remote_error`` set
    so library results still return. ``q`` stripped shorter than 2
    characters -> 400 (same rule/detail as ``/api/sources/search``).
    """
    cleaned = (q or "").strip()
    if len(cleaned) < 2:
        raise HTTPException(status_code=400, detail="Type at least 2 characters")

    matches = session.query(Title).filter(Title.name.ilike(f"%{cleaned}%")).all()
    lowered = cleaned.lower()
    matches.sort(
        key=lambda t: (
            0 if t.name.lower().startswith(lowered) else 1,
            t.name.lower(),
            t.id or 0,
        )
    )
    library = [TitleOut.model_validate(t) for t in matches[:8]]

    remote: list[PostSummaryOut] = []
    remote_error: str | None = None
    try:
        results = await search_posts(cleaned)
        remote = [
            PostSummaryOut(
                post_id=result.post_id,
                name=result.name,
                year=result.year,
                quality=result.quality,
                type=result.type,
                image_url=result.image_url,
                image_filename=result.image_filename,
                categories=list(result.categories),
            )
            for result in results[:8]
        ]
    except Exception as exc:  # noqa: BLE001 - remote down never fails search
        remote = []
        remote_error = str(exc) or exc.__class__.__name__
    return UnifiedSearchOut(library=library, remote=remote, remote_error=remote_error)


# Disk cache for the thumb proxy, under the env-resolved state dir at
# import time (same root logic as the posters dir). Monkeypatchable in tests.
THUMB_CACHE_DIR = resolve_state_dir() / "thumb-cache"


def _thumb_cache_file(image: str) -> Path:
    """Cache path for a validated bare image filename."""
    return THUMB_CACHE_DIR / image


def _thumb_media_type(filename: str) -> str:
    lower = filename.lower()
    if lower.endswith(".png"):
        return "image/png"
    if lower.endswith(".webp"):
        return "image/webp"
    if lower.endswith((".jpeg", ".jpg")):
        return "image/jpeg"
    return "image/jpeg"


@router.get("/thumb")
async def get_post_thumb(file: str = "") -> Response:
    """Same-origin poster thumb proxy (guarded fetch, ≤5MB, image only).

    Search-result thumbnails go through here instead of hotlinking
    circleftp directly, so the politeness controls (UA, guarded
    redirects, retry, size/type limits) apply and browsers that block
    localhost→public image requests still render them.

    Successful fetches are cached on disk under ``data/thumb-cache/``
    (validated basename only, checked BEFORE any cache lookup) so repeat
    search views don't re-fetch the same thumbs upstream. Writes are
    atomic (temp file in the cache dir + ``os.replace``); a failed cache
    write never fails the request.
    """
    image = valid_image_filename(file)
    if image is None:
        raise HTTPException(status_code=400, detail="Invalid image filename")
    cache_file = _thumb_cache_file(image)
    data: bytes | None = None
    if cache_file.is_file():
        try:
            data = cache_file.read_bytes()
        except OSError:
            data = None
    if data is None:
        fetched = await fetch_poster_bytes(image)
        if fetched is None:
            raise HTTPException(status_code=404, detail="Thumbnail not found")
        data = fetched
        try:
            cache_file.parent.mkdir(parents=True, exist_ok=True)
            fd, tmp_name = tempfile.mkstemp(
                dir=str(cache_file.parent), prefix=".thumb-", suffix=".tmp"
            )
            try:
                with os.fdopen(fd, "wb") as handle:
                    handle.write(data)
                os.replace(tmp_name, cache_file)
            except BaseException:
                try:
                    os.unlink(tmp_name)
                except OSError:
                    pass
                raise
        except OSError:
            pass
    return Response(
        content=data,
        media_type=_thumb_media_type(image),
        headers={"Cache-Control": "public, max-age=86400"},
    )


# --------------------------------------------------------------------- browse

# Politeness/latency bound for per-folder child counts in one listing:
# counting a subdir costs one extra upstream fetch, so listings with
# more dir entries than this skip counting entirely (child_count=None)
# rather than multiplying upstream requests (a 1,140-subdir listing
# must cost zero extra fetches).
MAX_COUNTED_DIRS = 25


class FolderFetchError(Exception):
    """A guarded folder fetch failed (non-200 upstream response)."""


class FolderRedirectBlocked(Exception):
    """A redirect hop targeted a disallowed host (mapped to 400)."""


async def fetch_folder_listing(
    url: str, client: "httpx.AsyncClient | None" = None
) -> list[DirEntry]:
    """Fetch one folder URL and parse its listing.

    ``client`` is injectable for offline tests (``httpx.MockTransport``,
    the same pattern as the resolver); production callers omit it and get
    a 30s-timeout client from the resolver's helper. Redirects are
    followed manually (bounded) with the circleftp allowlist re-validated
    on every hop, so a redirect off circleftp.net is never fetched.
    """
    async with _client_or_new(client) as http:
        try:
            response = await get_with_guarded_redirects(http, url)
        except UnsafeRedirectError as exc:
            raise FolderRedirectBlocked(str(exc)) from exc
        except TooManyRedirectsError as exc:
            raise FolderFetchError(str(exc)) from exc
        if response.status_code != 200:
            raise FolderFetchError(
                f"Could not fetch folder {url} (HTTP {response.status_code})"
            )
        return parse_listing(response.text, url)


def _browse_host_ok(url: str) -> tuple[bool, str]:
    """SSRF guard for browse: http(s) on circleftp.net or a subdomain.

    Delegates to the resolver's shared validator so the initial-URL check
    and every redirect hop enforce exactly the same allowlist.
    """
    error = circleftp_url_error(url)
    if error is not None:
        # Keep the browse wording for the initial-URL user error.
        return False, error.replace("can be fetched", "can be browsed")
    return True, ""


@router.get("/roots", response_model=SourceRootsOut)
async def get_source_roots() -> SourceRootsOut:
    """Grouped index roots for the Browse page (live tree, embedded fallback)."""
    groups = await fetch_index_tree()
    return SourceRootsOut(
        roots=[
            IndexRootOut(group=group.name, name=root.name, url=root.url)
            for group in groups
            for root in group.roots
        ]
    )


@router.get("/list", response_model=FolderListOut)
async def list_folder(url: str) -> FolderListOut:
    """List one CircleFTP folder (guarded to circleftp.net over http/https)."""
    ok, detail = _browse_host_ok(url)
    if not ok:
        raise HTTPException(status_code=400, detail=detail)
    folder_url = url if url.endswith("/") else url + "/"
    try:
        entries = await fetch_folder_listing(folder_url)
    except FolderRedirectBlocked as exc:
        raise HTTPException(status_code=400, detail=str(exc)) from exc
    except FolderFetchError as exc:
        raise HTTPException(status_code=502, detail=str(exc)) from exc
    except Exception as exc:  # noqa: BLE001 - httpx errors surface as 502
        raise HTTPException(
            status_code=502, detail=f"Could not fetch folder {folder_url}: {exc}"
        ) from exc
    # Per-folder immediate-child counts (dirs only, small listings only):
    # reuse the same listing fetcher sequentially in entry order — no
    # parallel fetches, same timeouts/guards as the listing itself. The
    # parser emits no synthetic parent/".." row, so the count is simply
    # the subdir listing length. A subdir that fails to list keeps
    # child_count=None; the listing itself still succeeds.
    child_counts: dict[str, int] = {}
    dir_entries = [e for e in entries if e.is_dir]
    if len(dir_entries) <= MAX_COUNTED_DIRS:
        for entry in dir_entries:
            try:
                sub_entries = await fetch_folder_listing(entry.url)
            except Exception:  # noqa: BLE001 - one bad subdir must not fail the listing
                logger.warning(
                    "child-count listing failed for %s; count omitted",
                    entry.url,
                )
                continue
            child_counts[entry.url] = len(sub_entries)
    return FolderListOut(
        url=folder_url,
        entries=[
            FolderEntryOut(
                name=e.name,
                url=e.url,
                size_bytes=e.size_bytes,
                is_dir=e.is_dir,
                child_count=child_counts.get(e.url) if e.is_dir else None,
            )
            for e in entries
        ],
    )
