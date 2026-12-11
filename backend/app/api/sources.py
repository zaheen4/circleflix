"""Scrape-only source preview: ``POST /api/sources/resolve``.

The preview turns the resolver's leaf ``SourceFolder`` list into the shape
the Add flow renders (folders, per-file season/episode tags, size totals
per quality). Size honesty is load-bearing: posts-API imports carry
``size_bytes=None``, so any total covering an unknown size is ``null`` —
never a fabricated ``0``. Files in a TV folder that fail episode-tag
parsing are listed explicitly as unmatched (with the folder-derived
season number when the folder name carries one).
"""

from typing import TYPE_CHECKING
from urllib.parse import unquote, urlsplit

from fastapi import APIRouter, HTTPException

from app.scraper.listing import DirEntry, parse_listing
from app.scraper.naming import (
    is_video_file,
    parse_episode_tag,
    parse_quality,
    parse_season_number,
)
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
    PreviewEpisodeOut,
    PreviewFolderOut,
    QualityTotalOut,
    ResolveOut,
    ResolveRequest,
    SourceRootsOut,
)

if TYPE_CHECKING:
    import httpx

router = APIRouter(prefix="/api/sources", tags=["sources"])

__all__ = [
    "aggregate_kind",
    "build_preview",
    "folder_season_number",
    "router",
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
        for quality, sizes in sorted(sizes_by_quality.items(), key=lambda kv: _quality_sort_key(kv[0]))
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
async def resolve_source(payload: ResolveRequest) -> ResolveOut:
    """Scrape-only preview of a CircleFTP URL (no DB writes)."""
    try:
        folders = await resolve_source_url(payload.url)
    except UnresolvableSourceError as exc:
        raise HTTPException(status_code=422, detail=str(exc)) from exc
    return build_preview(folders, payload.url)


# --------------------------------------------------------------------- browse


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
    return FolderListOut(
        url=folder_url,
        entries=[
            FolderEntryOut(
                name=e.name, url=e.url, size_bytes=e.size_bytes, is_dir=e.is_dir
            )
            for e in entries
        ],
    )
