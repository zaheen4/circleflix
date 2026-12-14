"""Keep-next-episode-ready automation (buffer fixed at 1 in v1).

When a title's ``auto_download_next`` toggle is on, the candidate is
the FIRST unwatched episode overall (in (season, number) order with
season NULL treated as 1). The buffer is satisfied by that candidate,
not by later episodes:

- candidate already downloaded (episode status ``downloaded`` or a
  complete job exists) -> noop: the next unwatched episode is ready,
  do NOT look further (looking further cascaded: a completed buffer
  download made the completion hook enqueue the following episode,
  and so on through the whole season);
- candidate has a queued/active/paused job (or a queued/downloading
  episode status) -> noop: already in flight, do NOT look further;
- otherwise the candidate is enqueued automatically.

Movies use the same uniform first-unwatched logic (the movie itself
is the candidate; downloaded -> noop). Enqueue always goes through
``worker.create_download_job`` — the SAME creation path as
POST /api/downloads — so dest layout, status transitions and SSE
snapshots stay identical. Battery parking and queue_paused still
apply at start time (the job is enqueued regardless); the known-size
storage guardrail is checked up front and silently skips (manual paths
still surface their 409s).

Triggers (all best-effort, failures logged and swallowed by callers):
watched toggle to true (single + bulk season), download completion in
the worker, and enabling the toggle via PATCH /api/titles/{id}.
"""

import logging

from sqlalchemy.orm import Session

from app.config import Settings
from app.downloads.worker import (
    DownloadWorker,
    InsufficientSpaceError,
    create_download_job,
)
from app.models import DownloadJob, DownloadJobStatus, Episode

logger = logging.getLogger(__name__)

_BLOCKING_JOB_STATUSES = (
    DownloadJobStatus.QUEUED,
    DownloadJobStatus.ACTIVE,
    DownloadJobStatus.PAUSED,
    DownloadJobStatus.COMPLETE,
)
# Episode statuses that mirror an in-flight job even if no job row is
# visible: the candidate is already on its way, so this is a noop too.
_IN_FLIGHT_EPISODE_STATUSES = {"queued", "downloading"}


def _status_value(obj) -> str:
    return str(getattr(obj, "value", obj))


def _next_episode_sort_key(episode: Episode):
    # Season NULL counts as season 1; number NULL sorts after numbered
    # episodes within the season.
    return (
        episode.season_number if episode.season_number is not None else 1,
        episode.number is None,
        episode.number or 0,
        episode.id or 0,
    )


def find_next_episode(session: Session, title) -> Episode | None:
    """Candidate episode: the first unwatched episode overall, in
    (season, number) order with season NULL treated as 1. The
    candidate is returned regardless of downloaded status or jobs —
    ``maybe_enqueue_next_episode`` treats a downloaded or in-flight
    candidate as buffer-satisfied and never looks past it. Episodes
    with nothing downloadable known (no file_url and no filename) are
    still skipped, mirroring POST /api/downloads eligibility (an empty
    job could never be created for them)."""
    episodes = (
        session.query(Episode)
        .filter_by(title_id=title.id)
        .filter(Episode.watched_at.is_(None))
        .all()
    )
    for episode in sorted(episodes, key=_next_episode_sort_key):
        if not episode.file_url and not episode.filename:
            continue
        return episode
    return None


def maybe_enqueue_next_episode(
    session: Session, title, worker=None, settings=None
) -> int | None:
    """Synchronous core: when ``title.auto_download_next`` is on and a
    next episode needs downloading, create its job through the shared
    creation path, commit ``session``, and return the new job id.
    Returns None for toggle-off / nothing-needed / guardrail-blocked.
    The caller is responsible for scheduling (async wrapper below, or
    ``worker.schedule_job_ids_sync`` from loop-thread hooks) so the job
    appears in SSE snapshots via the worker broadcast."""
    if title is None or not getattr(title, "auto_download_next", False):
        return None
    episode = find_next_episode(session, title)
    if episode is None:
        return None
    # Buffer=1 barrier: the candidate is the first unwatched episode.
    # If it is already downloaded, the buffer is satisfied — never
    # look further (that cascade downloaded the whole season). If it
    # is already queued/active/paused, it is in flight — also noop.
    if _status_value(episode.status) == "downloaded":
        return None
    if _status_value(episode.status) in _IN_FLIGHT_EPISODE_STATUSES:
        return None
    blocking = (
        session.query(DownloadJob.id)
        .filter(
            DownloadJob.episode_id == episode.id,
            DownloadJob.status.in_(_BLOCKING_JOB_STATUSES),
        )
        .first()
    )
    if blocking is not None:
        # A complete job (buffer satisfied) or a queued/active/paused
        # job (in flight) for the candidate: noop, do not look further.
        return None
    if episode.size_bytes is not None:
        try:
            if worker is not None:
                worker.check_fits(episode.size_bytes)
            elif settings is not None:
                DownloadWorker.assert_fits(episode.size_bytes, settings.library_path)
        except InsufficientSpaceError:
            logger.info(
                "auto-next skipped for title %s episode %s: insufficient space",
                title.id,
                episode.id,
            )
            return None
    if settings is not None and getattr(settings, "library_path", None):
        library_path = settings.library_path
    elif worker is not None:
        library_path = worker.settings.library_path
    else:
        library_path = Settings().library_path
    job = create_download_job(session, episode, library_path)
    session.commit()
    session.refresh(job)
    logger.info(
        "auto-next enqueued job %s for episode %s (title %s)",
        job.id,
        episode.id,
        title.id,
    )
    return job.id


async def maybe_enqueue_next_episode_async(
    session: Session, title, worker=None, settings=None
) -> int | None:
    """Async wrapper for request handlers: create the auto-next job and
    hand it to the worker scheduler (which broadcasts the SSE snapshot)."""
    job_id = maybe_enqueue_next_episode(
        session, title, worker=worker, settings=settings
    )
    if job_id is not None and worker is not None:
        await worker.enqueue([job_id])
    return job_id
