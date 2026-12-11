"""Playback-session API.

``POST /api/episodes/{id}/play`` mirrors the legacy ``/open`` guards and
server-side file resolution exactly (shared helpers in ``library.py``),
then hands off to ``PlaybackService`` on ``app.state.playback``: a tracked
VLC/mpv host-player session with progress persistence, or the ``xdg-open``
fallback. ``POST /api/playlists/play`` starts the same tracked session
for every downloaded episode of a title from a chosen episode onward.
``GET /api/playback/active`` reports the last polled snapshot.
"""

import logging

from fastapi import APIRouter, Depends, HTTPException, Request
from sqlalchemy.orm import Session

from app.api.library import (
    _get_episode,
    _get_title,
    _settings_for,
    enforce_open_guards,
    resolve_episode_file,
)
from app.db import get_session
from app.models import DownloadJob, DownloadJobStatus, Episode
from app.playback import PlaybackService
from app.schemas import PlaylistPlayRequest

router = APIRouter(tags=["playback"])

logger = logging.getLogger(__name__)


def _service(request: Request) -> PlaybackService:
    service = getattr(request.app.state, "playback", None)
    if service is None:
        service = PlaybackService(_settings_for(request))
        request.app.state.playback = service
    return service


@router.post("/api/episodes/{episode_id}/play")
async def play_episode(
    episode_id: int,
    request: Request,
    session: Session = Depends(get_session),
) -> dict:
    enforce_open_guards(request)
    settings = _settings_for(request)
    episode = _get_episode(session, episode_id)
    path = resolve_episode_file(session, episode, settings)
    service = _service(request)
    try:
        result = await service.play(episode.id, path)
    except OSError as exc:
        raise HTTPException(
            status_code=500, detail=f"Could not open file: {exc}"
        ) from exc
    return {
        "mode": result.mode,
        "episode_id": result.episode_id,
        "resumed_from": result.resumed_from,
    }


def _episode_order_key(episode: Episode):
    """(season, number) order with season NULL treated as 1 and number
    NULL sorting after numbered episodes of the same season."""
    return (
        episode.season_number if episode.season_number is not None else 1,
        episode.number is None,
        episode.number or 0,
        episode.id or 0,
    )


@router.post("/api/playlists/play")
async def play_playlist(
    payload: PlaylistPlayRequest,
    request: Request,
    session: Session = Depends(get_session),
) -> dict:
    """Play every downloaded episode of ``title_id`` from
    ``from_episode_id`` (inclusive) onward, in season/episode order, as
    ONE tracked player playlist. Same guards as ``/play``; the starting
    episode must belong to the title and be downloaded (409 otherwise).
    """
    enforce_open_guards(request)
    settings = _settings_for(request)
    title = _get_title(session, payload.title_id)
    from_episode = _get_episode(session, payload.from_episode_id)
    if from_episode.title_id != title.id:
        raise HTTPException(
            status_code=409, detail="Episode does not belong to this title"
        )

    # Downloaded = episode.status downloaded OR a complete job exists
    # (one query for the whole title; files are resolved below).
    complete_episode_ids = {
        row[0]
        for row in session.query(DownloadJob.episode_id)
        .filter_by(title_id=title.id, status=DownloadJobStatus.COMPLETE)
        .all()
        if row[0] is not None
    }

    def _is_downloaded(episode: Episode) -> bool:
        status = str(getattr(episode.status, "value", episode.status))
        return status == "downloaded" or episode.id in complete_episode_ids

    if not _is_downloaded(from_episode):
        raise HTTPException(
            status_code=409, detail="Episode is not downloaded"
        )

    episodes = sorted(
        session.query(Episode).filter_by(title_id=title.id).all(),
        key=_episode_order_key,
    )
    from_key = _episode_order_key(from_episode)
    playlist_episodes = [
        ep
        for ep in episodes
        if _episode_order_key(ep) >= from_key and _is_downloaded(ep)
    ]
    if not playlist_episodes:
        raise HTTPException(
            status_code=409, detail="No downloaded episodes to play"
        )
    items = [
        (ep.id, resolve_episode_file(session, ep, settings))
        for ep in playlist_episodes
    ]

    service = _service(request)
    try:
        result = await service.play_playlist(items)
    except OSError as exc:
        raise HTTPException(
            status_code=500, detail=f"Could not open file: {exc}"
        ) from exc
    return {
        "mode": result.mode,
        "episode_ids": result.episode_ids,
        "player_episodes_started": result.player_episodes_started,
        "episode_id": result.episode_id,
        "resumed_from": result.resumed_from,
    }


@router.get("/api/playback/active")
def get_active_playback(request: Request) -> dict:
    service = getattr(request.app.state, "playback", None)
    session = service.active() if service is not None else None
    return {"session": session}
