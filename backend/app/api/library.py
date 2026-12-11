"""Library, metadata-match, and watch-state API.

Endpoints (see ``schemas.py`` for payloads):

* ``POST /api/titles`` — add-by-URL: resolves the URL itself, filters by
  the preferred quality, and creates Title/Season/Episode/Source rows.
  Duplicate guard: same ``source_url`` or same external id (when a
  ``metadata_candidate`` is supplied) returns the existing title with
  HTTP 200 and creates nothing. Without a candidate the title is stored
  unmatched — metadata is never auto-applied, even for a single hit.
* ``GET /api/titles?kind&q``, ``GET /api/titles/{id}`` (detail nests
  seasons/episodes/sources).
* ``GET /api/titles/{id}/candidates`` — ``find_candidates`` with the
  title's kind passed explicitly; ``MetadataUnavailable`` maps to 503.
* ``POST /api/titles/{id}/match`` — applies the chosen candidate.
* ``POST /api/episodes/{id}/watched``, ``POST .../progress``,
  ``PATCH /api/episodes/{id}`` (manual season/episode remap).
* ``GET /api/home`` — per-title first unwatched episode for started
  titles, plus recently added titles.

Endpoints that call async collaborators (resolve / find_candidates /
apply_metadata / tvmaze_episodes) are ``async def`` and ``await`` them.
"""

import ipaddress
import logging
import re
import shutil
import subprocess
from datetime import datetime, timezone
from pathlib import Path
from pathlib import PurePosixPath
from urllib.parse import unquote, urlsplit

from fastapi import APIRouter, Depends, HTTPException, Query, Request
from fastapi.responses import JSONResponse
from sqlalchemy import exists, func
from sqlalchemy.orm import Session

from app.api.sources import build_preview, derive_identity as _derive_identity
from app.db import get_session
from app.metadata.matcher import (
    MetadataCandidate,
    MetadataUnavailable,
    apply_metadata,
    download_episode_thumb,
    find_candidates,
)
from app.metadata.tvmaze import tvmaze_episodes
from app.downloads.worker import dest_path_for
from app.models import (
    DownloadJob,
    DownloadJobStatus,
    Episode,
    EpisodeStatus,
    Season,
    Source,
    Title,
    TitleKind,
)
from app.scraper.posts import ensure_circleftp_poster
from app.scraper.resolver import (
    SourceFolder,
    UnresolvableSourceError,
    resolve_source_url,
)
from app.config import PROJECT_ROOT, Settings
from app.schemas import (
    AddTitleRequest,
    ContinueWatchingOut,
    DeleteTitleOut,
    EpisodeOut,
    EpisodePatchRequest,
    HomeOut,
    LibraryStatsOut,
    MatchRequest,
    MetadataCandidateOut,
    ProgressRequest,
    SeasonOut,
    SeasonWatchedOut,
    SourceOut,
    TitleDetailOut,
    TitleOut,
    WatchedRequest,
)

POSTERS_DIR = PROJECT_ROOT / "data" / "posters"

router = APIRouter(tags=["library"])

logger = logging.getLogger(__name__)


# --------------------------------------------------------------------- helpers


def _status_value(episode: Episode) -> str:
    return str(getattr(episode.status, "value", episode.status))


def _episode_sort_key(episode: Episode):
    return (
        episode.season_number is None,
        episode.season_number or 0,
        episode.number is None,
        episode.number or 0,
        episode.id or 0,
    )


def _get_title(session: Session, title_id: int) -> Title:
    title = session.get(Title, title_id)
    if title is None:
        raise HTTPException(status_code=404, detail="Title not found")
    return title


def _get_episode(session: Session, episode_id: int) -> Episode:
    episode = session.get(Episode, episode_id)
    if episode is None:
        raise HTTPException(status_code=404, detail="Episode not found")
    return episode


def _title_detail(session: Session, title: Title) -> TitleDetailOut:
    seasons = (
        session.query(Season)
        .filter_by(title_id=title.id)
        .order_by(Season.number)
        .all()
    )
    episodes = sorted(
        session.query(Episode).filter_by(title_id=title.id).all(),
        key=_episode_sort_key,
    )
    sources = (
        session.query(Source)
        .filter_by(title_id=title.id)
        .order_by(Source.id)
        .all()
    )
    base = TitleOut.model_validate(title)
    return TitleDetailOut(
        **base.model_dump(),
        seasons=[SeasonOut.model_validate(s) for s in seasons],
        episodes=[EpisodeOut.model_validate(e) for e in episodes],
        sources=[SourceOut.model_validate(s) for s in sources],
    )


def _candidate_to_dataclass(payload: MetadataCandidateOut) -> MetadataCandidate:
    return MetadataCandidate(
        external_source=payload.external_source,
        external_id=payload.external_id,
        name=payload.name,
        year=payload.year,
        poster_url=payload.poster_url,
        overview=payload.overview,
        backdrop_url=payload.backdrop_url,
        genres=list(getattr(payload, "genres", None) or []),
        rating=getattr(payload, "rating", None),
    )


def _candidate_to_out(candidate: MetadataCandidate) -> MetadataCandidateOut:
    return MetadataCandidateOut(
        external_source=candidate.external_source,  # type: ignore[arg-type]
        external_id=int(candidate.external_id),
        name=candidate.name,
        year=candidate.year,
        poster_url=candidate.poster_url,
        overview=candidate.overview,
        backdrop_url=candidate.backdrop_url,
        genres=list(getattr(candidate, "genres", None) or []),
        rating=getattr(candidate, "rating", None),
    )


async def _enrich_episodes_with_tvmaze(
    session: Session,
    title: Title,
    client=None,
    posters_dir: Path | None = None,
    project_root: Path | None = None,
) -> None:
    """Fill Episode name/airdate/runtime/still from TVmaze.

    Any failure is non-fatal: a failed episode fetch returns early, and a
    failed still download (see ``download_episode_thumb``: image
    content-type, <=5MB, logged) leaves ``thumb_relpath`` unset while the
    runtime/name/airdate enrichment still applies. ``client`` /
    ``posters_dir`` / ``project_root`` are injectable for offline tests;
    production calls pass none of them. Stills land at
    ``data/posters/ep-<tvmaze-episode-id>.jpg`` and are not re-downloaded
    when the episode already points at that file.
    """
    if not title.tvmaze_id:
        return
    try:
        if client is not None:
            metas = await tvmaze_episodes(title.tvmaze_id, client=client)
        else:
            metas = await tvmaze_episodes(title.tvmaze_id)
    except Exception as exc:  # noqa: BLE001 - enrichment must never fail the request
        logger.warning("TVmaze episode enrichment failed for title %s: %s", title.id, exc)
        return
    lookup = {
        (meta.season, meta.number): meta
        for meta in metas
        if meta.season is not None and meta.number is not None
    }
    if not lookup:
        return
    changed = False
    for episode in session.query(Episode).filter_by(title_id=title.id).all():
        meta = lookup.get((episode.season_number, episode.number))
        if meta is None:
            continue
        if meta.name:
            episode.name = meta.name
            changed = True
        if meta.airdate:
            episode.airdate = meta.airdate
            changed = True
        runtime_seconds = getattr(meta, "runtime_seconds", None)
        if runtime_seconds is not None:
            episode.runtime_seconds = runtime_seconds
            changed = True
        image_url = getattr(meta, "image_url", None)
        external_id = getattr(meta, "external_id", None)
        if image_url and external_id is not None:
            expected_name = f"ep-{external_id}.jpg"
            existing = getattr(episode, "thumb_relpath", None) or ""
            if PurePosixPath(existing).name != expected_name:
                thumb_relpath = await download_episode_thumb(
                    image_url,
                    external_id,
                    client=client,
                    posters_dir=posters_dir,
                    project_root=project_root,
                )
                if thumb_relpath is not None:
                    episode.thumb_relpath = thumb_relpath
                    changed = True
    if changed:
        session.commit()


# Title-name derivation lives in app.api.sources (derive_identity),
# shared with the resolve preview's possible-duplicate check.


def _normalize_source_url(url: str | None) -> str:
    """Comparison form: stripped, scheme+host lowercased, no trailing ``/``."""
    cleaned = (url or "").strip()
    if not cleaned:
        return ""
    split = urlsplit(cleaned)
    if split.scheme and split.netloc:
        path = split.path.rstrip("/")
        normalized = f"{split.scheme.lower()}://{split.netloc.lower()}{path}"
        if split.query:
            normalized += f"?{split.query}"
        return normalized
    return cleaned.rstrip("/")


def _find_existing(
    session: Session,
    source_url: str,
    candidate: MetadataCandidate | None,
) -> Title | None:
    """Duplicate guard: external id (when matched) or source_url.

    Source URL comparison is exact first, then normalized (trailing
    ``/`` stripped, scheme+host lowercased) so a trailing-slash variant
    of an existing URL returns the existing title.
    """
    if candidate is not None:
        if candidate.external_source == "tvmaze":
            found = (
                session.query(Title)
                .filter_by(tvmaze_id=int(candidate.external_id))
                .first()
            )
        elif candidate.external_source == "tmdb":
            found = (
                session.query(Title)
                .filter_by(tmdb_id=int(candidate.external_id))
                .first()
            )
        else:  # pragma: no cover - Literal schema prevents this
            found = None
        if found is not None:
            return found
    exact = session.query(Title).filter_by(source_url=source_url).first()
    if exact is not None:
        return exact
    normalized = _normalize_source_url(source_url)
    if not normalized:
        return None
    for title in session.query(Title).all():
        if _normalize_source_url(title.source_url) == normalized:
            return title
    return None


def _size_sort_value(size_bytes: int | None) -> int:
    """Dedupe ordering: unknown size (None) counts as smallest."""
    return -1 if size_bytes is None else size_bytes


def _dedupe_tv_episodes(selected: list[tuple], kind: str) -> list[tuple]:
    """Keep one Episode per (season, number) for TV imports.

    Runs after the quality filter (which applies first when a quality was
    requested). Among duplicates the largest ``size_bytes`` wins — ``None``
    counts as smallest, ties keep the first encountered. Unmatched files
    (no episode number) are never deduped against each other.
    """
    if kind != "tv":
        return selected
    flat = [
        (folder_idx, folder_preview, ep)
        for folder_idx, (folder_preview, eps) in enumerate(selected)
        for ep in eps
    ]
    winners: dict[tuple[int, int], tuple] = {}
    passthrough_ids: set[int] = set()
    for folder_idx, folder_preview, ep in flat:
        if ep.matched and ep.season_number is not None and ep.number is not None:
            key = (ep.season_number, ep.number)
            current = winners.get(key)
            if current is None or _size_sort_value(ep.size_bytes) > _size_sort_value(
                current[2].size_bytes
            ):
                winners[key] = (folder_idx, folder_preview, ep)
        else:
            passthrough_ids.add(id(ep))
    winner_ids = {id(item[2]) for item in winners.values()}
    grouped: dict[int, list] = {}
    for folder_idx, _folder_preview, ep in flat:
        if id(ep) in winner_ids or id(ep) in passthrough_ids:
            grouped.setdefault(folder_idx, []).append(ep)
    return [
        (selected[idx][0], grouped[idx]) for idx in sorted(grouped)
    ]


# ----------------------------------------------------------------------- add


@router.post("/api/titles", response_model=TitleDetailOut, status_code=201)
async def add_title(
    payload: AddTitleRequest, session: Session = Depends(get_session)
):
    source_url = payload.source_url.strip()
    quality = payload.quality.strip().lower() if payload.quality else None
    if quality == "":
        quality = None
    candidate = (
        _candidate_to_dataclass(payload.metadata_candidate)
        if payload.metadata_candidate is not None
        else None
    )

    existing = _find_existing(session, source_url, candidate)
    if existing is not None:
        return JSONResponse(
            content=_title_detail(session, existing).model_dump(mode="json"),
            status_code=200,
        )

    try:
        folders = await resolve_source_url(payload.source_url)
    except UnresolvableSourceError as exc:
        raise HTTPException(status_code=422, detail=str(exc)) from exc

    preview = build_preview(folders, source_url)
    kind = preview.kind_guess

    # Files grouped per folder, filtered by the preferred quality.
    selected: list[tuple] = []  # (folder_preview, [episode_preview, ...])
    for folder_preview in preview.folders:
        eps = [
            ep
            for ep in folder_preview.episodes
            if quality is None or (ep.quality or "").lower() == quality
        ]
        if eps:
            selected.append((folder_preview, eps))
    if not selected:
        if quality:
            detail = (
                f"No video files found for quality '{quality}' in the resolved "
                "folders. Please pick another quality or paste a direct "
                "CircleFTP folder URL."
            )
        else:
            detail = (
                "No video files found in the resolved folders. "
                "Please paste a direct CircleFTP folder URL instead."
            )
        raise HTTPException(status_code=422, detail=detail)
    selected = _dedupe_tv_episodes(selected, kind)

    if candidate is not None:
        name, year = candidate.name, candidate.year
    else:
        name, year = _derive_identity(folders, preview)

    title = Title(
        kind=TitleKind.TV if kind == "tv" else TitleKind.MOVIE,
        name=name,
        year=year,
        source_url=source_url,
    )
    session.add(title)
    session.flush()

    # Season rows: distinct seasons referenced by the imported episodes
    # (movies get the single Season 1 row).
    if kind == "tv":
        season_numbers = sorted(
            {
                ep.season_number
                for _fp, eps in selected
                for ep in eps
                if ep.season_number is not None
            }
        )
    else:
        season_numbers = [1]
    for number in season_numbers:
        season = (
            session.query(Season)
            .filter_by(title_id=title.id, number=number)
            .first()
        )
        if season is None:
            session.add(Season(title_id=title.id, number=number))

    # One Source row per contributing folder; the first is preferred.
    first_source = True
    for folder_preview, eps in selected:
        folder_quality = (
            quality
            or next((ep.quality for ep in eps if ep.quality), None)
        )
        session.add(
            Source(
                title_id=title.id,
                base_url=folder_preview.base_url,
                host=folder_preview.host,
                quality=folder_quality,
                is_preferred=first_source,
            )
        )
        first_source = False

    movie_counter = 0
    for folder_preview, eps in selected:
        for ep in eps:
            if kind == "tv":
                season_number = ep.season_number
                number = ep.number
                ep_status = (
                    EpisodeStatus.AVAILABLE if ep.matched else EpisodeStatus.UNMATCHED
                )
            else:
                movie_counter += 1
                season_number = 1
                number = movie_counter
                ep_status = EpisodeStatus.AVAILABLE
            session.add(
                Episode(
                    title_id=title.id,
                    season_number=season_number,
                    number=number,
                    # Filename-derived name until metadata enrichment maps
                    # canonical episode titles onto (season, number).
                    name=PurePosixPath(ep.filename).stem,
                    filename=ep.filename,
                    file_url=ep.file_url,
                    size_bytes=ep.size_bytes,
                    quality=ep.quality,
                    host=folder_preview.host,
                    status=ep_status,
                )
            )
    session.commit()

    if candidate is not None:
        await apply_metadata(session, title, candidate)
        session.refresh(title)
        if candidate.external_source == "tvmaze":
            await _enrich_episodes_with_tvmaze(session, title)

    # CircleFTP poster fallback: no-op unless poster still missing and the
    # source is a new.circleftp.net/content/<id> post (never fails add).
    await ensure_circleftp_poster(session, title)
    session.refresh(title)

    return _title_detail(session, title)


# --------------------------------------------------------------------- reads


_TITLE_FILTERS = ("all", "unwatched", "downloaded")
_TITLE_SORTS = ("recent", "az", "year_desc", "year_asc")


@router.get("/api/titles", response_model=list[TitleOut])
def list_titles(
    kind: TitleKind | None = None,
    q: str | None = None,
    filter_: str | None = Query(default=None, alias="filter"),
    sort_: str | None = Query(default=None, alias="sort"),
    session: Session = Depends(get_session),
) -> list[Title]:
    """List titles. ``filter``: all|unwatched|downloaded (default all;
    unwatched = zero episodes with watched_at set, downloaded = >=1
    episode with status downloaded). ``sort``: recent|az|year_desc|
    year_asc (default recent = created_at desc, the pre-existing
    ordering when the param is absent). Invalid values -> 400."""
    title_filter = filter_ if filter_ is not None else "all"
    if title_filter not in _TITLE_FILTERS:
        raise HTTPException(
            status_code=400,
            detail=f"Invalid filter '{title_filter}'; expected one of {_TITLE_FILTERS}",
        )
    title_sort = sort_ if sort_ is not None else "recent"
    if title_sort not in _TITLE_SORTS:
        raise HTTPException(
            status_code=400,
            detail=f"Invalid sort '{title_sort}'; expected one of {_TITLE_SORTS}",
        )
    query = session.query(Title)
    if kind is not None:
        query = query.filter_by(kind=kind)
    if q:
        query = query.filter(Title.name.ilike(f"%{q}%"))
    if title_filter == "unwatched":
        watched_exists = exists().where(
            Episode.title_id == Title.id, Episode.watched_at.isnot(None)
        )
        query = query.filter(~watched_exists)
    elif title_filter == "downloaded":
        downloaded_exists = exists().where(
            Episode.title_id == Title.id,
            Episode.status == EpisodeStatus.DOWNLOADED,
        )
        query = query.filter(downloaded_exists)
    if title_sort == "az":
        ordering = (func.lower(Title.name).asc(), Title.id.asc())
    elif title_sort == "year_desc":
        ordering = (
            Title.year.is_(None).asc(),
            Title.year.desc(),
            Title.id.desc(),
        )
    elif title_sort == "year_asc":
        ordering = (
            Title.year.is_(None).asc(),
            Title.year.asc(),
            Title.id.desc(),
        )
    else:  # recent — preserved default behaviour
        ordering = (Title.created_at.desc(), Title.id.desc())
    return query.order_by(*ordering).all()


@router.get("/api/titles/{title_id}", response_model=TitleDetailOut)
def get_title(title_id: int, session: Session = Depends(get_session)) -> TitleDetailOut:
    return _title_detail(session, _get_title(session, title_id))


def _settings_for(request: Request):
    settings = getattr(request.app.state, "settings", None)
    return settings if settings is not None else Settings()


def _library_root(request: Request) -> Path:
    return Path(_settings_for(request).library_path).resolve()


def _existing_ancestor(path: Path) -> Path:
    candidate = Path(path)
    while not candidate.exists() and candidate.parent != candidate:
        candidate = candidate.parent
    return candidate


def _unlink_artwork(relpath: str | None) -> None:
    """Unlink a poster/backdrop file from data/posters (basename-scoped)."""
    if not relpath:
        return
    posters_root = Path(POSTERS_DIR).resolve()
    candidates = [
        (posters_root / Path(relpath).name).resolve(),
        (PROJECT_ROOT / relpath).resolve(),
    ]
    for candidate in candidates:
        try:
            if candidate.is_relative_to(posters_root) and candidate.is_file():
                candidate.unlink()
                return
        except OSError:
            continue


@router.get("/api/library/stats", response_model=LibraryStatsOut)
def get_library_stats(
    request: Request, session: Session = Depends(get_session)
) -> LibraryStatsOut:
    library_path = Path(_settings_for(request).library_path)
    usage = shutil.disk_usage(_existing_ancestor(library_path))
    library_root = library_path.resolve()
    library_bytes = 0
    complete_jobs = (
        session.query(DownloadJob)
        .filter_by(status=DownloadJobStatus.COMPLETE)
        .all()
    )
    for job in complete_jobs:
        if not job.dest_path:
            continue
        try:
            dest = Path(job.dest_path).resolve()
        except OSError:
            continue
        if not dest.is_relative_to(library_root):
            continue
        try:
            if dest.is_file():
                library_bytes += dest.stat().st_size
        except OSError:
            continue
    return LibraryStatsOut(
        library_bytes=library_bytes,
        free_bytes=int(usage.free),
        total_bytes=int(usage.total),
        title_count=session.query(Title).count(),
        downloaded_episodes=session.query(Episode)
        .filter_by(status=EpisodeStatus.DOWNLOADED)
        .count(),
        watched_episodes=session.query(Episode)
        .filter(Episode.watched_at.isnot(None))
        .count(),
    )


@router.delete("/api/titles/{title_id}", response_model=DeleteTitleOut)
async def delete_title(
    title_id: int,
    request: Request,
    delete_files: bool = False,
    session: Session = Depends(get_session),
) -> DeleteTitleOut:
    """Delete a title and its rows; optionally delete its library files.

    Rows are deleted and committed FIRST; files are unlinked only after
    the commit succeeds, so a failed unlink can never resurrect (or
    strand) DB state. ``files_deleted`` counts only post-commit library
    unlink successes via ``delete_files=true`` (complete jobs whose
    resolved dest is inside the library). Artwork under ``data/posters``
    is unlinked post-commit when present and is not counted. Unlink
    failures are logged; the response stays ``deleted: true``. Active
    jobs are cancelled best-effort via the worker when one is attached.
    """
    title = _get_title(session, title_id)
    jobs = session.query(DownloadJob).filter_by(title_id=title.id).all()
    job_ids = [job.id for job in jobs]
    active_ids = [
        job.id
        for job in jobs
        if str(getattr(job.status, "value", job.status)) == "active"
    ]
    complete_dest_paths = [
        job.dest_path
        for job in jobs
        if str(getattr(job.status, "value", job.status)) == "complete"
        and job.dest_path
    ]
    poster_relpath = title.poster_relpath
    backdrop_relpath = title.backdrop_relpath
    title_pk = title.id

    worker = getattr(request.app.state, "download_worker", None)
    if worker is not None:
        for job_id in active_ids:
            try:
                await worker.cancel_job(job_id)
            except Exception:  # noqa: BLE001 - best-effort, never block delete
                logger.warning(
                    "failed to cancel active job %s before title delete",
                    job_id,
                    exc_info=True,
                )

    # Manual ordered deletes (DownloadJob rows may reference episodes),
    # committed BEFORE any filesystem unlink.
    session.query(DownloadJob).filter_by(title_id=title_pk).delete(
        synchronize_session=False
    )
    session.query(Episode).filter_by(title_id=title_pk).delete(
        synchronize_session=False
    )
    session.query(Source).filter_by(title_id=title_pk).delete(
        synchronize_session=False
    )
    session.query(Season).filter_by(title_id=title_pk).delete(
        synchronize_session=False
    )
    session.delete(title)
    session.commit()

    files_deleted = 0
    if delete_files:
        library_root = _library_root(request)
        for dest_path in complete_dest_paths:
            try:
                dest = Path(dest_path).resolve()
            except OSError:
                continue
            if not dest.is_relative_to(library_root):
                continue
            try:
                if dest.is_file():
                    dest.unlink()
                    files_deleted += 1
            except OSError:
                logger.warning(
                    "failed to delete library file %s", dest, exc_info=True
                )

    _unlink_artwork(poster_relpath)
    _unlink_artwork(backdrop_relpath)

    logger.info(
        "deleted title %s (jobs=%s files_deleted=%s)",
        title_id,
        len(job_ids),
        files_deleted,
    )
    return DeleteTitleOut(deleted=True, files_deleted=files_deleted)


@router.get("/api/home", response_model=HomeOut)
def get_home(session: Session = Depends(get_session)) -> HomeOut:
    titles = (
        session.query(Title)
        .order_by(Title.created_at.desc(), Title.id.desc())
        .all()
    )
    continue_watching: list[ContinueWatchingOut] = []
    for title in titles:
        episodes = sorted(
            session.query(Episode).filter_by(title_id=title.id).all(),
            key=_episode_sort_key,
        )
        playable = [e for e in episodes if _status_value(e) != "unmatched"]
        if not playable:
            continue
        # Watched-ness is watched_at only (independent of download status):
        # a downloaded+watched episode is both downloaded and watched.
        if all(e.watched_at is not None for e in playable):
            continue  # finished
        # Started = any watched/downloaded episode or any playback progress.
        started = any(
            e.watched_at is not None
            or _status_value(e) == "downloaded"
            or e.progress_seconds > 0
            for e in playable
        )
        if not started:
            continue
        next_episode = next(
            (e for e in playable if e.watched_at is None), None
        )
        if next_episode is None:
            continue
        runtime_seconds = getattr(next_episode, "runtime_seconds", None)
        if runtime_seconds:
            fraction = (next_episode.progress_seconds or 0) / runtime_seconds
            progress_fraction = max(0.0, min(1.0, float(fraction)))
        else:
            progress_fraction = None
        continue_watching.append(
            ContinueWatchingOut(
                title=TitleOut.model_validate(title),
                episode=EpisodeOut.model_validate(next_episode),
                runtime_seconds=runtime_seconds,
                progress_fraction=progress_fraction,
            )
        )
    return HomeOut(
        continue_watching=continue_watching,
        recently_added=[TitleOut.model_validate(t) for t in titles[:10]],
    )


# ----------------------------------------------------------------- metadata


@router.get("/api/titles/{title_id}/candidates", response_model=list[MetadataCandidateOut])
async def get_candidates(
    title_id: int,
    request: Request,
    session: Session = Depends(get_session),
) -> list[MetadataCandidateOut]:
    title = _get_title(session, title_id)
    kind = str(getattr(title.kind, "value", title.kind))
    settings = getattr(request.app.state, "settings", None)
    try:
        candidates = await find_candidates(
            title.name, title.year, kind=kind, settings=settings
        )
    except MetadataUnavailable as exc:
        raise HTTPException(
            status_code=503, detail=str(exc) or "Metadata service unavailable"
        ) from exc
    return [_candidate_to_out(c) for c in candidates]


@router.post("/api/titles/{title_id}/match", response_model=TitleDetailOut)
async def match_title(
    title_id: int,
    payload: MatchRequest,
    session: Session = Depends(get_session),
) -> TitleDetailOut:
    title = _get_title(session, title_id)
    candidate = _candidate_to_dataclass(payload.candidate)
    await apply_metadata(session, title, candidate)
    # Canonical name/year from the chosen candidate (apply_metadata owns
    # the external ids, synopsis, and artwork).
    title.name = candidate.name
    if candidate.year is not None:
        title.year = candidate.year
    session.commit()
    session.refresh(title)
    if candidate.external_source == "tvmaze":
        await _enrich_episodes_with_tvmaze(session, title)
    await ensure_circleftp_poster(session, title)
    session.refresh(title)
    return _title_detail(session, title)


# --------------------------------------------------------------- episode state


@router.post("/api/episodes/{episode_id}/watched", response_model=EpisodeOut)
def set_watched(
    episode_id: int,
    payload: WatchedRequest,
    session: Session = Depends(get_session),
) -> Episode:
    episode = _get_episode(session, episode_id)
    # Watched state is independent of download status: only watched_at is
    # touched here. Status (downloaded/available/…) and progress_seconds
    # are preserved across watch/unwatch.
    if payload.watched:
        episode.watched_at = datetime.now(timezone.utc)
    else:
        episode.watched_at = None
    session.commit()
    session.refresh(episode)
    return episode


@router.post(
    "/api/titles/{title_id}/seasons/{season}/watched",
    response_model=SeasonWatchedOut,
)
def set_season_watched(
    title_id: int,
    season: int,
    payload: WatchedRequest,
    session: Session = Depends(get_session),
) -> SeasonWatchedOut:
    """Bulk watched toggle for one season (status untouched).

    Episodes with a NULL season_number are treated as season 1, matching
    the Title page season tabs.
    """
    _get_title(session, title_id)
    episodes = session.query(Episode).filter_by(title_id=title_id).all()
    selected = [
        e
        for e in episodes
        if (e.season_number if e.season_number is not None else 1) == season
    ]
    now = datetime.now(timezone.utc) if payload.watched else None
    for episode in selected:
        episode.watched_at = now
    session.commit()
    return SeasonWatchedOut(updated=len(selected), watched=payload.watched)


@router.post("/api/episodes/{episode_id}/progress", response_model=EpisodeOut)
def set_progress(
    episode_id: int,
    payload: ProgressRequest,
    session: Session = Depends(get_session),
) -> Episode:
    episode = _get_episode(session, episode_id)
    episode.progress_seconds = payload.progress_seconds
    session.commit()
    session.refresh(episode)
    return episode


@router.patch("/api/episodes/{episode_id}", response_model=EpisodeOut)
def patch_episode(
    episode_id: int,
    payload: EpisodePatchRequest,
    session: Session = Depends(get_session),
) -> Episode:
    episode = _get_episode(session, episode_id)
    provided = payload.model_fields_set
    if "season_number" in provided:
        episode.season_number = payload.season_number
    if "number" in provided:
        episode.number = payload.number
    # A fully-remapped unmatched file becomes a normal available episode.
    if (
        _status_value(episode) == "unmatched"
        and episode.season_number is not None
        and episode.number is not None
    ):
        episode.status = EpisodeStatus.AVAILABLE
    # Ensure the target season tab exists for TV titles.
    if episode.season_number is not None:
        title = session.get(Title, episode.title_id)
        if title is not None and str(getattr(title.kind, "value", title.kind)) == "tv":
            season = (
                session.query(Season)
                .filter_by(title_id=title.id, number=episode.season_number)
                .first()
            )
            if season is None:
                session.add(Season(title_id=title.id, number=episode.season_number))
    session.commit()
    session.refresh(episode)
    return episode


def _is_loopback_host(host: str | None) -> bool:
    if host is None or host == "":
        return False
    if host == "testclient":  # Starlette TestClient sentinel
        return True
    try:
        return ipaddress.ip_address(host).is_loopback
    except ValueError:
        return host in {"localhost"}


@router.post("/api/episodes/{episode_id}/open")
def open_episode(
    episode_id: int,
    request: Request,
    session: Session = Depends(get_session),
) -> dict:
    """Localhost-only playback handoff via ``xdg-open`` (host machine).

    Disabled in LAN mode, and only loopback/testclient callers are
    accepted. The path is resolved server-side (latest complete job, else
    the worker's ``dest_path_for`` layout) — never from user input — and
    launched with an argv list (no shell).
    """
    settings = getattr(request.app.state, "settings", None)
    if settings is not None and getattr(settings, "lan", False):
        raise HTTPException(
            status_code=403,
            detail="Open is disabled in LAN mode — open the file from the host machine",
        )
    client_host = request.client.host if request.client is not None else None
    if not _is_loopback_host(client_host):
        raise HTTPException(
            status_code=403,
            detail="Open is only available from the host machine (localhost)",
        )

    episode = _get_episode(session, episode_id)

    job = (
        session.query(DownloadJob)
        .filter_by(episode_id=episode.id, status=DownloadJobStatus.COMPLETE)
        .order_by(DownloadJob.id.desc())
        .first()
    )
    if job is not None and job.dest_path:
        path = Path(job.dest_path)
    else:
        title = session.get(Title, episode.title_id)
        if title is None:
            raise HTTPException(status_code=404, detail="Title not found")
        library_path = (
            getattr(settings, "library_path", None) if settings is not None else None
        )
        if library_path is None:
            raise HTTPException(status_code=404, detail="Downloaded file not found")
        path = dest_path_for(library_path, title, episode)

    if not path.is_file():
        raise HTTPException(status_code=404, detail="Downloaded file not found on disk")

    try:
        subprocess.Popen(["xdg-open", str(path)])
    except OSError as exc:
        raise HTTPException(
            status_code=500, detail=f"Could not open file: {exc}"
        ) from exc
    return {"opened": True, "path": str(path)}
