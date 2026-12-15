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

import asyncio
import ipaddress
import logging
import os
import re
import shutil
import subprocess
from datetime import datetime, timezone
from pathlib import Path
from pathlib import PurePosixPath
from typing import Any
from urllib.parse import unquote, urlsplit

from fastapi import APIRouter, Depends, HTTPException, Query, Request
from fastapi.responses import JSONResponse
from sqlalchemy import case, exists, func
from sqlalchemy.orm import Session

from app.api.sources import build_preview, derive_identity as _derive_identity
from app.db import get_session, get_session_factory
from app.metadata.matcher import (
    MetadataCandidate,
    MetadataUnavailable,
    apply_metadata,
    download_episode_thumb,
    ensure_tmdb_backdrop,
    find_candidates,
)
from app.metadata.tvmaze import tvmaze_episodes, tvmaze_show
from app.downloads.auto_next import maybe_enqueue_next_episode_async
from app.downloads.worker import battery_is_low, dest_path_for, read_battery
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
from app.scraper.posts import (
    ensure_circleftp_poster,
    ensure_poster_from_posts_search,
)
from app.scraper.resolver import (
    SourceFolder,
    UnresolvableSourceError,
    resolve_source_url,
)
from app.config import Settings
from app.schemas import (
    AddTitleRequest,
    ContinueWatchingOut,
    DeleteTitleOut,
    DeleteFilesOut,
    DeleteFilesRequest,
    EnrichOut,
    EpisodeOut,
    EpisodePatchRequest,
    HomeOut,
    LibraryStatsOut,
    MatchRequest,
    MetadataCandidateOut,
    PosterFallbackOut,
    ProgressRequest,
    SeasonOut,
    SeasonWatchedOut,
    SourceOut,
    TitleDetailOut,
    TitleOut,
    TitlePatchRequest,
    WatchedRequest,
    _coerce_genres,
    metadata_complete_value,
    watch_progress_fraction,
)

# Episode-still downloads during enrichment run bounded-parallel (one
# shared client, at most this many in flight) inside the add/match
# request — never fire-and-forget deferred, so the response still
# returns with thumbs attempted.
_THUMB_DOWNLOAD_CONCURRENCY = 4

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


_TITLE_OUT_FIELD_NAMES = (
    "id",
    "kind",
    "name",
    "year",
    "synopsis",
    "genres",
    "rating",
    "poster_relpath",
    "backdrop_relpath",
    "tvmaze_id",
    "tmdb_id",
    "source_url",
    "auto_download_next",
    "created_at",
)


def _kind_text(title) -> str:
    kind = getattr(title, "kind", None)
    return str(getattr(kind, "value", kind) or "").strip().lower()


def _has_runtime_episode(session: Session, title_id: int) -> bool:
    return (
        session.query(Episode.id)
        .filter(
            Episode.title_id == title_id,
            Episode.runtime_seconds.isnot(None),
        )
        .first()
        is not None
    )


def _metadata_complete_for(title, has_runtime: bool) -> bool:
    """Thin delegate to the single-source schemas rule."""
    return metadata_complete_value(
        getattr(title, "genres", None),
        getattr(title, "kind", None),
        has_runtime,
    )


def _is_metadata_complete(session: Session, title: Title) -> bool:
    genres = getattr(title, "genres", None)
    if not _coerce_genres(genres):
        return False
    if _kind_text(title) == "movie":
        return True
    return _metadata_complete_for(title, _has_runtime_episode(session, title.id))


def _aggregates_from_episodes(episodes) -> dict:
    """TitleOut aggregates from an already-loaded episode list."""
    watched_ats = [ep.watched_at for ep in episodes if ep.watched_at is not None]
    return {
        "watched_episodes": len(watched_ats),
        "total_episodes": len(episodes),
        "downloaded_episodes": sum(
            1 for ep in episodes if _status_value(ep) == "downloaded"
        ),
        "last_watched_at": max(watched_ats) if watched_ats else None,
        "has_runtime": any(ep.runtime_seconds is not None for ep in episodes),
        "watch_progress_fraction": watch_progress_fraction(episodes),
    }


def _title_aggregates(session: Session, title_ids) -> dict[int, dict]:
    """TitleOut aggregates for many titles in ONE grouped query (no
    N+1): counts of total/watched/downloaded episodes, latest
    watched_at, and whether any episode carries a runtime."""
    ids = [tid for tid in title_ids if tid is not None]
    if not ids:
        return {}
    watched_case = case((Episode.watched_at.isnot(None), 1), else_=0)
    downloaded_case = case((Episode.status == EpisodeStatus.DOWNLOADED, 1), else_=0)
    runtime_case = case((Episode.runtime_seconds.isnot(None), 1), else_=0)
    # Mirrors schemas.watch_progress_fraction exactly: watched = 1.0,
    # else clamp(progress/runtime, 0, 1) when runtime known, else 0.
    # SQLite two-arg min()/max() are scalar functions. progress is
    # cast to float (``* 1.0``) before dividing.
    progress_case = case(
        (Episode.watched_at.isnot(None), 1.0),
        (
            Episode.runtime_seconds > 0,
            func.min(
                func.max(Episode.progress_seconds * 1.0 / Episode.runtime_seconds, 0.0),
                1.0,
            ),
        ),
        else_=0.0,
    )
    rows = (
        session.query(
            Episode.title_id,
            func.count(Episode.id),
            func.coalesce(func.sum(watched_case), 0),
            func.coalesce(func.sum(downloaded_case), 0),
            func.max(Episode.watched_at),
            func.coalesce(func.max(runtime_case), 0),
            func.coalesce(func.sum(progress_case), 0),
        )
        .filter(Episode.title_id.in_(ids))
        .group_by(Episode.title_id)
        .all()
    )
    aggregates: dict[int, dict] = {}
    for (
        title_id,
        total,
        watched,
        downloaded,
        last_watched,
        has_runtime,
        progress_sum,
    ) in rows:
        total_count = int(total or 0)
        aggregates[title_id] = {
            "watched_episodes": int(watched or 0),
            "total_episodes": total_count,
            "downloaded_episodes": int(downloaded or 0),
            "last_watched_at": last_watched,
            "has_runtime": bool(has_runtime),
            "watch_progress_fraction": (
                max(0.0, min(1.0, float(progress_sum or 0) / total_count))
                if total_count
                else 0.0
            ),
        }
    return aggregates


_EMPTY_AGGREGATES = {
    "watched_episodes": 0,
    "total_episodes": 0,
    "downloaded_episodes": 0,
    "last_watched_at": None,
    "has_runtime": False,
    "watch_progress_fraction": 0.0,
}


def _title_out(
    title: Title, *, complete: bool, aggregates: dict | None = None
) -> TitleOut:
    """TitleOut with an explicitly computed ``metadata_complete`` and
    episode aggregates (no per-title episode query / lazy load)."""
    data = {field: getattr(title, field, None) for field in _TITLE_OUT_FIELD_NAMES}
    data["metadata_complete"] = bool(complete)
    data["auto_download_next"] = bool(data.get("auto_download_next"))
    agg = aggregates or _EMPTY_AGGREGATES
    data["watched_episodes"] = int(agg.get("watched_episodes") or 0)
    data["total_episodes"] = int(agg.get("total_episodes") or 0)
    data["downloaded_episodes"] = int(agg.get("downloaded_episodes") or 0)
    data["last_watched_at"] = agg.get("last_watched_at")
    data["watch_progress_fraction"] = float(agg.get("watch_progress_fraction") or 0.0)
    return TitleOut.model_validate(data)


def _title_detail(session: Session, title: Title) -> TitleDetailOut:
    seasons = (
        session.query(Season).filter_by(title_id=title.id).order_by(Season.number).all()
    )
    episodes = sorted(
        session.query(Episode).filter_by(title_id=title.id).all(),
        key=_episode_sort_key,
    )
    sources = (
        session.query(Source).filter_by(title_id=title.id).order_by(Source.id).all()
    )
    aggregates = _aggregates_from_episodes(episodes)
    has_runtime = aggregates["has_runtime"]
    base = _title_out(
        title,
        complete=_metadata_complete_for(title, has_runtime),
        aggregates=aggregates,
    )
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
    thumb_guard=None,
) -> None:
    """Fill Episode name/airdate/runtime/still from TVmaze.

    Any failure is non-fatal: a failed episode fetch returns early, and a
    failed still download (see ``download_episode_thumb``: image
    content-type, <=5MB, logged) leaves ``thumb_relpath`` unset while the
    runtime/name/airdate enrichment still applies. ``client`` /
    ``posters_dir`` / ``project_root`` are injectable for offline tests;
    production calls pass none of them. Stills land at
    ``data/posters/ep-<tvmaze-episode-id>.jpg`` and are not re-downloaded
    when the episode already points at that file. ``thumb_guard`` (lazy
    enrichment only) is consulted before the still batch: when it returns
    True the stills are skipped but runtime/name changes still commit.
    Pending stills are
    collected first, then downloaded bounded-parallel
    (``asyncio.gather`` + ``Semaphore(4)``) over ONE shared client —
    created here only when none was injected — still inside this request
    (no background deferral), with a single commit at the end.
    """
    if not title.tvmaze_id:
        return
    try:
        if client is not None:
            metas = await tvmaze_episodes(title.tvmaze_id, client=client)
        else:
            metas = await tvmaze_episodes(title.tvmaze_id)
    except Exception as exc:  # noqa: BLE001 - enrichment must never fail the request
        logger.warning(
            "TVmaze episode enrichment failed for title %s: %s", title.id, exc
        )
        return
    lookup = {
        (meta.season, meta.number): meta
        for meta in metas
        if meta.season is not None and meta.number is not None
    }
    if not lookup:
        return
    changed = False
    pending_thumbs: list[tuple[Episode, str, object]] = []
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
                pending_thumbs.append((episode, str(image_url), external_id))

    if pending_thumbs and thumb_guard is not None:
        try:
            if thumb_guard():
                logger.info(
                    "skipping episode still downloads for title %s (guard tripped)",
                    title.id,
                )
                pending_thumbs = []
        except Exception as exc:  # noqa: BLE001 - a broken guard never blocks
            logger.warning("episode still guard failed for title %s: %s", title.id, exc)

    if pending_thumbs:
        semaphore = asyncio.Semaphore(_THUMB_DOWNLOAD_CONCURRENCY)

        async def _download_one(batch_client, image_url, external_id):
            async with semaphore:
                try:
                    return await download_episode_thumb(
                        image_url,
                        external_id,
                        client=batch_client,
                        posters_dir=posters_dir,
                        project_root=project_root,
                    )
                except Exception as exc:  # noqa: BLE001 - per-item swallow
                    logger.warning(
                        "Episode still download failed for title %s (episode %s): %s",
                        title.id,
                        external_id,
                        exc,
                    )
                    return None

        async def _run_batch(batch_client):
            return await asyncio.gather(
                *(
                    _download_one(batch_client, image_url, external_id)
                    for _episode, image_url, external_id in pending_thumbs
                )
            )

        try:
            if client is not None:
                # Injected client (async or sync httpx client, per
                # _download_image's dispatch) is shared as-is.
                thumb_relpaths = await _run_batch(client)
            else:
                import httpx  # lazy, same convention as the metadata clients

                async with httpx.AsyncClient(
                    timeout=10.0, follow_redirects=True
                ) as http:
                    thumb_relpaths = await _run_batch(http)
        except Exception as exc:  # noqa: BLE001 - stills never fail enrichment
            logger.warning(
                "Episode still downloads failed for title %s: %s", title.id, exc
            )
            thumb_relpaths = [None] * len(pending_thumbs)
        for (episode, _image_url, _external_id), thumb_relpath in zip(
            pending_thumbs, thumb_relpaths
        ):
            if thumb_relpath is not None:
                episode.thumb_relpath = thumb_relpath
                changed = True
    if changed:
        session.commit()


# ------------------------------------------------------- lazy enrichment
# POST /api/titles/{id}/enrich schedules at most one background run per
# title (registry below, deduped while the task is pending/running) and
# at most one run globally (``_enrich_lock``; a different title's task
# waits on the lock). Guards are checked at POST time (synchronous
# ``skipped_*`` answers) and again when the runner actually starts (and
# before its still batch, via ``thumb_guard``): busy downloads (worker
# not idle — battery-deferred-only still counts idle, matching
# ``DownloadWorker.is_idle``) or a low discharging battery abort the
# run silently; the next title open simply re-triggers.

_enrich_tasks: dict[int, "asyncio.Task"] = {}
_enrich_lock: asyncio.Lock | None = None
_enrich_lock_loop: asyncio.AbstractEventLoop | None = None


def _get_enrich_lock() -> asyncio.Lock:
    global _enrich_lock, _enrich_lock_loop
    loop = asyncio.get_running_loop()
    if _enrich_lock is None or _enrich_lock_loop is not loop:
        _enrich_lock = asyncio.Lock()
        _enrich_lock_loop = loop
    return _enrich_lock


def _downloads_busy(worker) -> bool:
    if worker is None:
        return False
    try:
        return not bool(worker.is_idle)
    except Exception:  # noqa: BLE001 - unreadable worker state never blocks
        return False


def _battery_low_now(settings=None) -> bool:
    """True when discharging below the downloads 30% threshold.

    Reuses the downloads battery reader/threshold; respects the
    ``pause_on_low_battery`` setting just like the download worker.
    """
    if settings is not None and not getattr(settings, "pause_on_low_battery", True):
        return False
    try:
        capacity, discharging = read_battery()
    except Exception:  # noqa: BLE001 - unreadable battery never blocks
        return False
    return battery_is_low(capacity, discharging)


async def _run_lazy_enrichment(
    title_id: int,
    *,
    worker=None,
    settings=None,
) -> str:
    """Run one lazy enrichment under the global lock; returns the outcome
    string (internal only — the endpoint already answered). Never raises."""
    lock = _get_enrich_lock()
    async with lock:
        session = None
        try:
            session = (
                get_session_factory(settings)()
                if settings is not None
                else get_session_factory()()
            )
            title = session.get(Title, title_id)
            if title is None:
                logger.info("lazy enrichment: title %s gone, skipping", title_id)
                return "gone"
            if not title.tvmaze_id:
                logger.info("lazy enrichment: title %s has no TVmaze id", title_id)
                return "no_tvmaze"
            if _is_metadata_complete(session, title):
                logger.info("lazy enrichment: title %s already complete", title_id)
                return "already_complete"
            if _downloads_busy(worker):
                logger.info(
                    "lazy enrichment: downloads busy, skipping title %s", title_id
                )
                return "skipped_busy"
            if _battery_low_now(settings):
                logger.info("lazy enrichment: battery low, skipping title %s", title_id)
                return "skipped_battery"

            lazy_imdb_id = None
            if (
                not _coerce_genres(getattr(title, "genres", None))
                or title.rating is None
            ):
                try:
                    show = await tvmaze_show(title.tvmaze_id)
                except Exception as exc:  # noqa: BLE001 - logged, left incomplete
                    logger.warning(
                        "lazy enrichment: TVmaze show fetch failed for title %s: %s",
                        title_id,
                        exc,
                    )
                    show = None
                if show is not None:
                    lazy_imdb_id = getattr(show, "imdb_id", None)
                    changed = False
                    show_genres = _coerce_genres(getattr(show, "genres", None))
                    if show_genres and not _coerce_genres(
                        getattr(title, "genres", None)
                    ):
                        title.genres = show_genres
                        changed = True
                    show_rating = getattr(show, "rating", None)
                    if title.rating is None and show_rating is not None:
                        title.rating = float(show_rating)
                        changed = True
                    if changed:
                        session.add(title)
                        session.commit()

            await _enrich_episodes_with_tvmaze(
                session,
                title,
                thumb_guard=lambda: (
                    _downloads_busy(worker) or _battery_low_now(settings)
                ),
            )
            # TMDB backdrop backfill (TV, key-gated inside the helper;
            # no-op offline / without a key). ensure never commits.
            backdrop_relpath = await ensure_tmdb_backdrop(
                title, settings=settings, imdb_id=lazy_imdb_id
            )
            if backdrop_relpath is not None:
                session.add(title)
                session.commit()
            return "done"
        except Exception as exc:  # noqa: BLE001 - background run never raises
            logger.warning(
                "lazy enrichment failed for title %s: %s", title_id, exc, exc_info=True
            )
            if session is not None:
                try:
                    session.rollback()
                except Exception:  # noqa: BLE001
                    pass
            return "failed"
        finally:
            if session is not None:
                session.close()


async def _lazy_enrichment_task(title_id: int, *, worker=None, settings=None) -> None:
    try:
        await _run_lazy_enrichment(title_id, worker=worker, settings=settings)
    finally:
        current = asyncio.current_task()
        if _enrich_tasks.get(title_id) is current:
            _enrich_tasks.pop(title_id, None)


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
    return [(selected[idx][0], grouped[idx]) for idx in sorted(grouped)]


# ----------------------------------------------------------------------- add


@router.post("/api/titles", response_model=TitleDetailOut, status_code=201)
async def add_title(
    payload: AddTitleRequest,
    request: Request,
    session: Session = Depends(get_session),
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
        folders = await resolve_source_url(source_url)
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
            session.query(Season).filter_by(title_id=title.id, number=number).first()
        )
        if season is None:
            session.add(Season(title_id=title.id, number=number))

    # One Source row per contributing folder; the first is preferred.
    first_source = True
    for folder_preview, eps in selected:
        folder_quality = quality or next((ep.quality for ep in eps if ep.quality), None)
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
        # TMDB backdrop backfill for TV (app settings carry the key;
        # no-op without one). ensure never commits.
        backdrop_relpath = await ensure_tmdb_backdrop(
            title,
            settings=_settings_for(request),
            imdb_id=getattr(candidate, "imdb_id", None),
        )
        if backdrop_relpath is not None:
            session.add(title)
            session.commit()
            session.refresh(title)

    # CircleFTP poster fallback: no-op unless poster still missing and the
    # source is a new.circleftp.net/content/<id> post (never fails add).
    await ensure_circleftp_poster(
        session, title, posters_dir=_settings_for(request).posters_dir
    )
    session.refresh(title)

    # Name-search poster fallback at add time is MOVIES ONLY (best-effort,
    # swallowed inside the helper): a posterless movie gets one exact-match
    # posts search via the cached path. TV titles are deliberately not
    # auto-searched here — they use the explicit poster-fallback endpoint.
    if not title.poster_relpath and _kind_text(title) == "movie":
        await ensure_poster_from_posts_search(
            session, title, posters_dir=_settings_for(request).posters_dir
        )
        session.refresh(title)

    return _title_detail(session, title)


# --------------------------------------------------------------------- reads


_TITLE_FILTERS = ("all", "unwatched", "downloaded")
_TITLE_SORTS = ("recent", "az", "year_desc", "year_asc", "rating_desc")


@router.get("/api/titles", response_model=list[TitleOut])
def list_titles(
    kind: TitleKind | None = None,
    q: str | None = None,
    filter_: str | None = Query(default=None, alias="filter"),
    sort_: str | None = Query(default=None, alias="sort"),
    session: Session = Depends(get_session),
) -> list[TitleOut]:
    """List titles. ``filter``: all|unwatched|downloaded (default all;
    unwatched = zero episodes with watched_at set, downloaded = >=1
    episode with status downloaded). ``sort``: recent|az|year_desc|
    year_asc|rating_desc (default recent = created_at desc, the
    pre-existing ordering when the param is absent). Invalid values
    -> 400."""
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
    elif title_sort == "rating_desc":
        ordering = (
            Title.rating.is_(None).asc(),
            Title.rating.desc(),
            func.lower(Title.name).asc(),
        )
    else:  # recent — preserved default behaviour
        ordering = (Title.created_at.desc(), Title.id.desc())
    titles = query.order_by(*ordering).all()
    # Aggregates + metadata_complete without N+1: ONE grouped episode
    # query for the whole page (movies with genres are complete by
    # definition; has_runtime rides along in the same pass).
    aggregates_by_title = _title_aggregates(session, [t.id for t in titles])
    return [
        _title_out(
            title,
            complete=_metadata_complete_for(
                title,
                bool(
                    aggregates_by_title.get(title.id, _EMPTY_AGGREGATES).get(
                        "has_runtime"
                    )
                ),
            ),
            aggregates=aggregates_by_title.get(title.id),
        )
        for title in titles
    ]


@router.get("/api/titles/{title_id}", response_model=TitleDetailOut)
def get_title(title_id: int, session: Session = Depends(get_session)) -> TitleDetailOut:
    return _title_detail(session, _get_title(session, title_id))


async def _maybe_enqueue_next_for_title(
    request: Request, session: Session, title_id: int
) -> None:
    """Keep-next-ready trigger (best-effort): enqueue the next episode
    for ``title_id`` when its toggle is on. NEVER raises — a failed
    auto-next attempt is logged and the originating request succeeds."""
    try:
        title = session.get(Title, title_id)
        if title is None:
            return
        worker = getattr(request.app.state, "download_worker", None)
        settings = getattr(request.app.state, "settings", None)
        await maybe_enqueue_next_episode_async(
            session, title, worker=worker, settings=settings
        )
    except Exception:  # noqa: BLE001 - trigger failures never fail requests
        logger.warning("auto-next enqueue failed for title %s", title_id, exc_info=True)


@router.patch("/api/titles/{title_id}", response_model=TitleOut)
async def patch_title(
    title_id: int,
    payload: TitlePatchRequest,
    request: Request,
    session: Session = Depends(get_session),
) -> TitleOut:
    """Minimal title patch: currently only ``auto_download_next``.
    Enabling the toggle immediately attempts one keep-next-ready
    enqueue (best-effort; the response is still just the title)."""
    title = _get_title(session, title_id)
    title.auto_download_next = bool(payload.auto_download_next)
    session.commit()
    session.refresh(title)
    if payload.auto_download_next:
        await _maybe_enqueue_next_for_title(request, session, title.id)
        session.refresh(title)
    aggregates = _title_aggregates(session, [title.id]).get(title.id)
    return _title_out(
        title,
        complete=_is_metadata_complete(session, title),
        aggregates=aggregates,
    )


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


def _unlink_artwork(relpath: str | None, posters_dir=None) -> None:
    """Unlink a poster/backdrop file from the posters dir (basename-scoped)."""
    if not relpath:
        return
    posters_root = Path(
        posters_dir if posters_dir is not None else Settings().posters_dir
    ).resolve()
    # Second candidate resolves the stored relpath against the state dir
    # (parent of posters_root): new relpaths ("posters/<file>") land inside
    # posters_root; legacy "data/posters/<file>" relpaths simply miss here
    # and are still found by the basename candidate above.
    candidates = [
        (posters_root / Path(relpath).name).resolve(),
        (posters_root.parent / relpath).resolve(),
    ]
    for candidate in candidates:
        try:
            if candidate.is_relative_to(posters_root) and candidate.is_file():
                candidate.unlink()
                return
        except OSError:
            continue


def _library_bytes_on_disk(library_root: Path) -> int:
    """Total ``st_size`` of regular files under ``library_root``.

    Measured from the filesystem, not from DownloadJob rows: rows are
    deleted by clear-finished while files stay on disk, so a job-derived
    sum would report 0 for a populated library. A single walk per stats
    request is acceptable at personal scale; no caching needed.
    Symlinked directories are not descended (``followlinks=False``) and
    a file counts only when its resolved path stays inside the library,
    so a symlink pointing outside contributes nothing. Missing or
    unreadable entries are skipped.
    """
    total = 0
    for dirpath, _dirnames, filenames in os.walk(library_root, followlinks=False):
        for name in filenames:
            candidate = Path(dirpath) / name
            try:
                resolved = candidate.resolve()
                if not resolved.is_relative_to(library_root):
                    continue
                if not resolved.is_file():
                    continue
                total += resolved.stat().st_size
            except (OSError, RuntimeError):
                continue
    return total


def _stream_cache_usage(request: Request) -> tuple[int, int]:
    """(bytes, cap) for the built-in player remux cache right now.

    Reads the live cache manager on ``app.state`` (created at app
    startup); a missing manager or cache dir reports 0 bytes. Counts
    finished ``.mp4`` files and in-flight ``.mp4.partial`` files.
    """
    manager = getattr(request.app.state, "stream_cache", None)
    if manager is None:
        return 0, 0
    max_bytes = int(getattr(manager, "max_bytes", 0) or 0)
    cache_dir = getattr(manager, "cache_dir", None)
    if cache_dir is None:
        return 0, max_bytes
    cache_path = Path(cache_dir)
    if not cache_path.is_dir():
        return 0, max_bytes
    total = 0
    for candidate in cache_path.iterdir():
        if not candidate.is_file():
            continue
        if candidate.name.endswith(".mp4") or candidate.name.endswith(".mp4.partial"):
            try:
                total += candidate.stat().st_size
            except OSError:
                continue
    return total, max_bytes


def _downloaded_candidates(
    session: Session,
    *,
    scope: str = "watched",
    title_id: int | None = None,
    season: int | None = None,
) -> list[Episode]:
    """Delete-files candidates for one scope: status downloaded AND
    (watched_at set for ``watched`` | watched_at NULL for ``unwatched``),
    optionally scoped by title and/or season. A NULL ``season_number``
    counts as season 1 (same convention as the season-watched endpoint
    and the Title page season tabs)."""
    watched_filter = (
        Episode.watched_at.isnot(None)
        if scope == "watched"
        else Episode.watched_at.is_(None)
    )
    query = session.query(Episode).filter(
        watched_filter,
        Episode.status == EpisodeStatus.DOWNLOADED,
    )
    if title_id is not None:
        query = query.filter_by(title_id=title_id)
    candidates = query.order_by(Episode.id).all()
    if season is not None:
        candidates = [
            ep
            for ep in candidates
            if (ep.season_number if ep.season_number is not None else 1) == season
        ]
    return candidates


def _complete_jobs_by_episode(session: Session, episode_ids) -> dict[int, list]:
    """Complete DownloadJob rows grouped by episode_id (candidates only)."""
    ids = list(episode_ids)
    if not ids:
        return {}
    grouped: dict[int, list] = {}
    rows = (
        session.query(DownloadJob)
        .filter(
            DownloadJob.episode_id.in_(ids),
            DownloadJob.status == DownloadJobStatus.COMPLETE,
        )
        .all()
    )
    for job in rows:
        grouped.setdefault(job.episode_id, []).append(job)
    return grouped


def _derived_library_dest(
    session: Session, episode: Episode, library_root: Path
) -> Path | None:
    """Canonical library-layout dest for ``episode`` via the worker's
    ``dest_path_for(library_path, title, episode)`` — the fallback when no
    complete job resolves to an existing library file (e.g. the job rows
    were cleared after download). Returned only when the resolved path
    stays inside ``library_root`` and exists as a file."""
    title = episode.title
    if title is None:
        title = session.get(Title, episode.title_id)
    if title is None:
        return None
    try:
        resolved = dest_path_for(library_root, title, episode).resolve()
    except (OSError, RuntimeError):
        return None
    if resolved.is_relative_to(library_root) and resolved.is_file():
        return resolved
    # Manually imported files often carry a different release name than
    # the canonical library filename (e.g. a Telly WEB-DL rip vs the
    # BluRay filename recorded at add time). Fall back to a unique
    # episode-tag match within the canonical season folder.
    if episode.season_number is None or episode.number is None:
        return None
    season_dir = resolved.parent
    if not season_dir.is_dir():
        return None
    tag_re = re.compile(
        rf"(?<![a-z0-9])s0*{episode.season_number}e0*{episode.number}(?![0-9])"
        rf"|(?<![a-z0-9]){episode.season_number}x0*{episode.number}(?![0-9])",
        re.IGNORECASE,
    )
    matches: list[Path] = []
    try:
        entries = list(season_dir.iterdir())
    except OSError:
        return None
    for entry in entries:
        if not entry.is_file() or not tag_re.search(entry.name):
            continue
        try:
            candidate = entry.resolve()
        except OSError:
            continue
        if candidate.is_relative_to(library_root):
            matches.append(candidate)
    if len(matches) == 1:
        return matches[0]
    return None


def _downloaded_scope_totals(
    session: Session, library_root: Path, scope: str
) -> tuple[int, int]:
    """(count, bytes) for one delete-files scope's reclaimable pool.

    Count = candidate episodes (scope partition + downloaded), including
    ones whose file is missing, outside the library, or has no complete
    job. Bytes = sum of st_size over EXISTING dest files, deduped by
    resolved path, restricted to dests resolving inside the library
    (missing / outside dests contribute 0). Dest resolution per episode:
    complete-job dests first; only when none resolves to an existing
    inside-library file, fall back to the derived canonical dest
    (``dest_path_for``) if it is inside the library and exists — this
    rescues episodes whose complete job rows were cleared while their
    files remain on disk."""
    candidates = _downloaded_candidates(session, scope=scope)
    jobs_by_episode = _complete_jobs_by_episode(session, [ep.id for ep in candidates])
    sizes: dict[str, int] = {}
    for episode in candidates:
        has_usable_job_dest = False
        for job in jobs_by_episode.get(episode.id, []):
            if not job.dest_path:
                continue
            try:
                resolved = Path(job.dest_path).resolve()
                if not resolved.is_relative_to(library_root):
                    continue
                if not resolved.is_file():
                    continue
                has_usable_job_dest = True
                if str(resolved) in sizes:
                    continue
                sizes[str(resolved)] = resolved.stat().st_size
            except (OSError, RuntimeError):
                continue
        if not has_usable_job_dest:
            derived = _derived_library_dest(session, episode, library_root)
            if derived is not None and str(derived) not in sizes:
                try:
                    sizes[str(derived)] = derived.stat().st_size
                except OSError:
                    continue
    return len(candidates), sum(sizes.values())


def delete_episode_files(
    session: Session,
    scope: str,
    *,
    title_id: int | None = None,
    season: int | None = None,
    library_path=None,
    stream_manager: Any | None = None,
) -> dict:
    """Delete files of downloaded episodes in one watched scope.

    ``scope`` partitions candidates by watched_at (``watched`` keeps
    watched_at set, ``unwatched`` keeps it NULL); watched_at itself is
    never modified in either scope.

    Dest resolution per candidate: complete-job dests first; only when
    none resolves to an existing inside-library file, fall back to the
    derived canonical dest (``dest_path_for``) if it is inside the
    library and exists. This rescues libraries whose complete job rows
    were cleared (Clear-finished) while files remain at the layout path;
    a usable job dest always wins over the derived file.

    Ordering mirrors title-delete (commit FIRST, unlink after): dests
    and their sizes are captured, every candidate flips to ``available``
    (``watched_at`` untouched) and its complete DownloadJob rows are
    deleted, then the DB is committed; only then are files unlinked.
    Only successful unlinks count in ``deleted_files`` / ``freed_bytes``;
    failures are logged and counted in ``skipped`` (as are candidates
    with no usable complete job and no existing derived file, dests
    resolving outside the library, missing files, and dests also
    referenced by a non-candidate episode's complete job — those files
    are never touched). Error/queued/active job rows for candidate
    episodes are left alone. Shared dests (two candidates pointing at
    one file) are unlinked and counted once; both episodes still flip.

    Flip rule (re-examined): EVERY candidate flips to ``available`` and
    loses its complete rows (``episode_ids`` = all candidates). With the
    derived fallback, an episode whose file exists at the layout path is
    deleted rather than skipped, so flipping it is honest. A candidate
    with no usable job dest and no file at the derived path also flips:
    nothing exists at either location to lose, and ``available`` lets it
    be re-downloaded (prior decision retained). Outside-library /
    protected / unlink-failed dests likewise flip per the prior
    decision — the candidate no longer claims a file we refused or
    failed to delete, mirroring the commit-first ordering (unlink
    success is only known after the commit).
    """
    library_root = Path(
        library_path if library_path is not None else Settings().library_path
    ).resolve()
    candidates = _downloaded_candidates(
        session, scope=scope, title_id=title_id, season=season
    )
    candidate_ids = [ep.id for ep in candidates]
    if not candidate_ids:
        return {
            "deleted_files": 0,
            "freed_bytes": 0,
            "skipped": 0,
            "episode_ids": [],
        }
    candidate_id_set = set(candidate_ids)
    jobs_by_episode = _complete_jobs_by_episode(session, candidate_ids)

    skipped = 0
    # resolved-path key -> {"path": Path|None, "bytes": int}
    dests: dict[str, dict] = {}
    for episode in candidates:
        jobs = [job for job in jobs_by_episode.get(episode.id, []) if job.dest_path]
        has_usable_job_dest = False
        for job in jobs:
            try:
                resolved = Path(job.dest_path).resolve()
                key = str(resolved)
                path: Path | None = resolved
            except (OSError, RuntimeError):
                key = f"unresolvable:{job.dest_path}"
                path = None
            if (
                path is not None
                and path.is_relative_to(library_root)
                and path.is_file()
            ):
                has_usable_job_dest = True
            dests.setdefault(key, {"path": path, "bytes": 0, "episode_ids": set()})[
                "episode_ids"
            ].add(episode.id)
        if not has_usable_job_dest:
            derived = _derived_library_dest(session, episode, library_root)
            if derived is not None:
                dests.setdefault(
                    str(derived), {"path": derived, "bytes": 0, "episode_ids": set()}
                )["episode_ids"].add(episode.id)
            elif not jobs:
                skipped += 1  # no complete job/dest and no derived file
            # else: unusable job dests are counted skipped in the
            # deletable pass below (once per dest entry, as before).

    # Protect dests referenced by complete jobs of non-candidate episodes
    # (incl. orphan rows): unlinking would strand that episode's file.
    protected: set[str] = set()
    if dests:
        all_complete = (
            session.query(DownloadJob)
            .filter(DownloadJob.status == DownloadJobStatus.COMPLETE)
            .all()
        )
        for job in all_complete:
            if job.episode_id in candidate_id_set or not job.dest_path:
                continue
            try:
                key = str(Path(job.dest_path).resolve())
            except (OSError, RuntimeError):
                continue
            if key in dests:
                protected.add(key)

    deletable: list[dict] = []
    for key, entry in dests.items():
        path = entry["path"]
        if path is None or key in protected or not path.is_relative_to(library_root):
            skipped += 1
            continue
        try:
            if not path.is_file():
                skipped += 1
                continue
            entry["bytes"] = path.stat().st_size
        except OSError:
            skipped += 1
            continue
        deletable.append(entry)

    # Mutate + commit DB FIRST (title-delete ordering): candidates flip
    # to available keeping watched_at; only their COMPLETE job rows go.
    for episode in candidates:
        episode.status = EpisodeStatus.AVAILABLE
    session.query(DownloadJob).filter(
        DownloadJob.episode_id.in_(candidate_ids),
        DownloadJob.status == DownloadJobStatus.COMPLETE,
    ).delete(synchronize_session=False)
    session.commit()

    deleted_files = 0
    freed_bytes = 0
    cache_purge_ids: set[int] = set()
    for entry in deletable:
        try:
            entry["path"].unlink()
        except OSError:
            logger.warning(
                "failed to delete library file %s", entry["path"], exc_info=True
            )
            skipped += 1
            continue
        deleted_files += 1
        freed_bytes += int(entry["bytes"])
        cache_purge_ids.update(entry.get("episode_ids") or set())

    # Derived remux cache for episodes whose source file was actually
    # deleted goes with it (best-effort; never fails the file delete).
    if stream_manager is not None and cache_purge_ids:
        try:
            stream_manager.purge_all(sorted(cache_purge_ids))
        except Exception:  # noqa: BLE001 - cache purge is best-effort
            logger.warning("stream cache purge failed", exc_info=True)

    return {
        "deleted_files": deleted_files,
        "freed_bytes": freed_bytes,
        "skipped": skipped,
        "episode_ids": candidate_ids,
    }


@router.post("/api/library/delete-files", response_model=DeleteFilesOut)
def delete_files(
    payload: DeleteFilesRequest,
    request: Request,
    session: Session = Depends(get_session),
) -> DeleteFilesOut:
    """Delete library files of downloaded episodes in one watched scope
    (title/season scoping optional; global when both are omitted).
    Unknown title_id -> 404; season without title_id -> 422."""
    if payload.season is not None and payload.title_id is None:
        raise HTTPException(
            status_code=422,
            detail="season scopes within a title; supply title_id",
        )
    if payload.title_id is not None:
        _get_title(session, payload.title_id)
    result = delete_episode_files(
        session,
        payload.scope,
        title_id=payload.title_id,
        season=payload.season,
        library_path=_library_root(request),
        stream_manager=getattr(request.app.state, "stream_cache", None),
    )
    worker = getattr(request.app.state, "download_worker", None)
    if worker is not None:
        try:
            worker.broadcast()
        except Exception:  # noqa: BLE001 - best-effort SSE refresh
            logger.warning("delete-files broadcast failed", exc_info=True)
    return DeleteFilesOut(**result)


@router.get("/api/library/stats", response_model=LibraryStatsOut)
def get_library_stats(
    request: Request, session: Session = Depends(get_session)
) -> LibraryStatsOut:
    library_path = Path(_settings_for(request).library_path)
    usage = shutil.disk_usage(_existing_ancestor(library_path))
    library_root = library_path.resolve()
    library_bytes = _library_bytes_on_disk(library_root)
    watched_downloaded_count, watched_downloaded_bytes = _downloaded_scope_totals(
        session, library_root, "watched"
    )
    unwatched_downloaded_count, unwatched_downloaded_bytes = _downloaded_scope_totals(
        session, library_root, "unwatched"
    )
    # Opportunistic expiry sweep on this read (no background loop):
    # keeps the reported cache size honest on long-running instances.
    _cache_manager = getattr(request.app.state, "stream_cache", None)
    if _cache_manager is not None:
        _cache_manager.sweep_expired()
    stream_cache_bytes, stream_cache_max_bytes = _stream_cache_usage(request)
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
        watched_downloaded_bytes=watched_downloaded_bytes,
        watched_downloaded_count=watched_downloaded_count,
        unwatched_downloaded_bytes=unwatched_downloaded_bytes,
        unwatched_downloaded_count=unwatched_downloaded_count,
        stream_cache_bytes=stream_cache_bytes,
        stream_cache_max_bytes=stream_cache_max_bytes,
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
        if str(getattr(job.status, "value", job.status)) == "complete" and job.dest_path
    ]
    poster_relpath = title.poster_relpath
    backdrop_relpath = title.backdrop_relpath
    title_pk = title.id
    # Collected before row deletion: derived stream-cache files are
    # keyed by episode id and purged below regardless of delete_files.
    episode_ids = [
        row[0] for row in session.query(Episode.id).filter_by(title_id=title_pk).all()
    ]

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
    session.query(Source).filter_by(title_id=title_pk).delete(synchronize_session=False)
    session.query(Season).filter_by(title_id=title_pk).delete(synchronize_session=False)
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
                logger.warning("failed to delete library file %s", dest, exc_info=True)

    # Stream cache is a derived derivative of now-dead episode rows:
    # purge it even when library files were kept (delete_files=false).
    stream_manager = getattr(request.app.state, "stream_cache", None)
    if stream_manager is not None and episode_ids:
        try:
            stream_manager.purge_all(episode_ids)
        except Exception:  # noqa: BLE001 - cache purge is best-effort
            logger.warning("stream cache purge failed", exc_info=True)

    _settings_posters = _settings_for(request).posters_dir
    _unlink_artwork(poster_relpath, posters_dir=_settings_posters)
    _unlink_artwork(backdrop_relpath, posters_dir=_settings_posters)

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
        session.query(Title).order_by(Title.created_at.desc(), Title.id.desc()).all()
    )
    continue_watching: list[ContinueWatchingOut] = []
    aggregates_by_title = _title_aggregates(session, [t.id for t in titles])
    runtime_title_ids = {
        tid for tid, agg in aggregates_by_title.items() if agg.get("has_runtime")
    }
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
        next_episode = next((e for e in playable if e.watched_at is None), None)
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
                title=_title_out(
                    title,
                    complete=_metadata_complete_for(
                        title, title.id in runtime_title_ids
                    ),
                    aggregates=aggregates_by_title.get(title.id),
                ),
                episode=EpisodeOut.model_validate(next_episode),
                runtime_seconds=runtime_seconds,
                progress_fraction=progress_fraction,
            )
        )
    return HomeOut(
        continue_watching=continue_watching,
        recently_added=[
            _title_out(
                t,
                complete=_metadata_complete_for(t, t.id in runtime_title_ids),
                aggregates=aggregates_by_title.get(t.id),
            )
            for t in titles[:10]
        ],
    )


# ----------------------------------------------------------------- metadata


@router.get(
    "/api/titles/{title_id}/candidates", response_model=list[MetadataCandidateOut]
)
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
    request: Request,
    session: Session = Depends(get_session),
) -> TitleDetailOut:
    title = _get_title(session, title_id)
    candidate = _candidate_to_dataclass(payload.candidate)
    # Collision guard: the external id may belong to only one title.
    # Re-matching THIS title to the id it already holds is fine.
    _ext_column = (
        Title.tvmaze_id
        if candidate.external_source == "tvmaze"
        else Title.tmdb_id
        if candidate.external_source == "tmdb"
        else None
    )
    if _ext_column is not None:
        _holder = (
            session.query(Title)
            .filter(
                _ext_column == int(candidate.external_id),
                Title.id != title.id,
            )
            .first()
        )
        if _holder is not None:
            raise HTTPException(
                status_code=409,
                detail=(
                    f"This {candidate.external_source} title is already "
                    f"in your library as {_holder.name}"
                ),
            )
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
    # TMDB backdrop backfill for TV (app settings carry the key;
    # no-op without one). ensure never commits.
    backdrop_relpath = await ensure_tmdb_backdrop(
        title,
        settings=_settings_for(request),
        imdb_id=getattr(candidate, "imdb_id", None),
    )
    if backdrop_relpath is not None:
        session.add(title)
        session.commit()
        session.refresh(title)
    await ensure_circleftp_poster(
        session, title, posters_dir=_settings_for(request).posters_dir
    )
    session.refresh(title)
    # Name-search poster fallback on match is user-triggered, so it runs
    # for BOTH kinds when the poster is still missing (add-time is
    # movie-only; see add_title). Best-effort/swallowed in the helper.
    if not title.poster_relpath:
        await ensure_poster_from_posts_search(
            session, title, posters_dir=_settings_for(request).posters_dir
        )
        session.refresh(title)
    return _title_detail(session, title)


@router.post("/api/titles/{title_id}/poster-fallback", response_model=PosterFallbackOut)
async def poster_fallback(
    title_id: int,
    request: Request,
    session: Session = Depends(get_session),
) -> PosterFallbackOut:
    """Exact-match poster lookup via CircleFTP posts name-search.

    Already-set poster -> returned unchanged with ``source_post_id`` null
    and zero upstream calls. No match / any failure -> nulls with HTTP 200.
    """
    title = _get_title(session, title_id)
    if title.poster_relpath:
        return PosterFallbackOut(
            poster_relpath=title.poster_relpath, source_post_id=None
        )
    poster_relpath, source_post_id = await ensure_poster_from_posts_search(
        session, title, posters_dir=_settings_for(request).posters_dir
    )
    return PosterFallbackOut(
        poster_relpath=poster_relpath, source_post_id=source_post_id
    )


@router.post("/api/titles/{title_id}/enrich", response_model=EnrichOut, status_code=202)
async def enrich_title(
    title_id: int,
    request: Request,
    session: Session = Depends(get_session),
) -> EnrichOut:
    """Schedule lazy TVmaze enrichment for an incomplete matched title.

    Unknown title -> 404; no TVmaze match -> 409. Already complete ->
    ``already_complete`` (zero upstream calls); a run for this title is
    already pending/running -> ``already_running``; downloads busy or
    low battery at POST time -> ``skipped_busy`` / ``skipped_battery``
    (the runner re-checks both guards when it starts). Otherwise a
    background task is scheduled -> ``scheduled``.
    """
    title = _get_title(session, title_id)
    if not title.tvmaze_id:
        raise HTTPException(status_code=409, detail="title has no TVmaze match yet")
    if _is_metadata_complete(session, title):
        return EnrichOut(status="already_complete")
    existing = _enrich_tasks.get(title_id)
    if existing is not None and not existing.done():
        return EnrichOut(status="already_running")
    worker = getattr(request.app.state, "download_worker", None)
    settings = _settings_for(request)
    if _downloads_busy(worker):
        return EnrichOut(status="skipped_busy")
    if _battery_low_now(settings):
        return EnrichOut(status="skipped_battery")
    task = asyncio.create_task(
        _lazy_enrichment_task(title_id, worker=worker, settings=settings)
    )
    _enrich_tasks[title_id] = task
    return EnrichOut(status="scheduled")


# --------------------------------------------------------------- episode state


@router.post("/api/episodes/{episode_id}/watched", response_model=EpisodeOut)
async def set_watched(
    episode_id: int,
    payload: WatchedRequest,
    request: Request,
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
    title_id = episode.title_id
    session.commit()
    session.refresh(episode)
    if payload.watched:
        # Keep-next-ready (best-effort; never fails this request).
        await _maybe_enqueue_next_for_title(request, session, title_id)
        session.refresh(episode)
    return episode


async def _apply_bulk_watched(
    request: Request, session: Session, title_id: int, episodes, watched: bool
) -> SeasonWatchedOut:
    """Set watched_at on every given episode (status untouched), commit
    once, and fire the keep-next hook exactly once when marking watched."""
    now = datetime.now(timezone.utc) if watched else None
    for episode in episodes:
        episode.watched_at = now
    session.commit()
    if watched:
        # Keep-next-ready runs once after the bulk toggle (best-effort).
        await _maybe_enqueue_next_for_title(request, session, title_id)
    return SeasonWatchedOut(updated=len(episodes), watched=watched)


@router.post(
    "/api/titles/{title_id}/seasons/{season}/watched",
    response_model=SeasonWatchedOut,
)
async def set_season_watched(
    title_id: int,
    season: int,
    payload: WatchedRequest,
    request: Request,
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
    return await _apply_bulk_watched(
        request, session, title_id, selected, payload.watched
    )


@router.post(
    "/api/titles/{title_id}/watched",
    response_model=SeasonWatchedOut,
)
async def set_title_watched(
    title_id: int,
    payload: WatchedRequest,
    request: Request,
    session: Session = Depends(get_session),
) -> SeasonWatchedOut:
    """Bulk watched toggle for every episode of the title (status
    untouched, including unmatched episodes)."""
    _get_title(session, title_id)
    episodes = session.query(Episode).filter_by(title_id=title_id).all()
    return await _apply_bulk_watched(
        request, session, title_id, episodes, payload.watched
    )


@router.get("/api/episodes/{episode_id}", response_model=EpisodeOut)
def get_episode(
    episode_id: int,
    session: Session = Depends(get_session),
) -> Episode:
    """Single-episode read (the built-in player resolves resume state
    from this so direct /play/:id links work without ?title=)."""
    return _get_episode(session, episode_id)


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


def enforce_open_guards(request: Request) -> None:
    """Shared localhost-only guards for ``/open`` and ``/play``.

    Disabled in LAN mode; only loopback/testclient callers are accepted.
    Raises the exact 403s the legacy ``/open`` endpoint has always used.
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


def resolve_episode_file(session: Session, episode: Episode, settings=None) -> Path:
    """Server-side file path for an episode (latest complete job, else the
    worker's ``dest_path_for`` layout) — never from user input. Raises the
    same 404s as ``/open``. Shared with ``/play``."""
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
    return path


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
    enforce_open_guards(request)
    settings = getattr(request.app.state, "settings", None)
    episode = _get_episode(session, episode_id)
    path = resolve_episode_file(session, episode, settings)

    try:
        subprocess.Popen(["xdg-open", str(path)])
    except OSError as exc:
        raise HTTPException(
            status_code=500, detail=f"Could not open file: {exc}"
        ) from exc
    return {"opened": True, "path": str(path)}
