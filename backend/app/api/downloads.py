"""Downloads API: enqueue, list, pause/resume/cancel/retry, limits, SSE.

* ``POST /api/downloads`` — dedupes episode ids, skips episodes that are
  already downloaded/downloading (or have a queued/active/paused job),
  enforces the storage guardrail on the sum of KNOWN sizes (409 with both
  numbers when that sum alone exceeds free space), and requires aria2c
  (503 when the binary is missing; no rows created). Unknown episode sizes
  are skipped by the guardrail (only their bytes) and make
  ``estimated_bytes`` null in the response.
* ``GET /api/downloads?active_only=`` — list of DownloadJobOut.
* ``POST /api/downloads/clear-finished`` — deletes DownloadJob ROWS in
  ``complete``/``error`` status only (files on disk untouched; queued/
  active/paused rows are never deleted even when listed in ``statuses``).
* ``POST /api/downloads/{id}/pause|resume|cancel|retry`` — job controls;
  invalid state transitions are 409, unknown jobs 404. Cancel lands the
  job in ``error`` with ``cancelled by user`` (there is no cancelled
  status); retry resets the same row to ``queued``.
* ``GET/PUT /api/downloads/limits`` — runtime download limits, persisted
  by the worker and applied live to aria2 when running.
* ``GET /api/downloads/stream`` — SSE: an initial snapshot, then a fresh
  snapshot (list of DownloadJobOut dicts) on every status/bytes change.
  No heartbeat messages are sent.
"""

import asyncio
import json

from fastapi import APIRouter, Body, Depends, HTTPException, Request
from fastapi.responses import StreamingResponse
from sqlalchemy.orm import Session, joinedload

from app.db import get_session
from app.downloads.aria2_client import Aria2Unavailable
from app.downloads.worker import (
    DownloadWorker,
    InsufficientSpaceError,
    InvalidJobState,
    JobNotFound,
    compute_queue_positions,
    create_download_job,
    estimate_size,
    known_size_total,
)
from app.models import (
    DownloadJob,
    DownloadJobStatus,
    Episode,
    EpisodeStatus,
)
from app.schemas import (
    ClearFinishedOut,
    ClearFinishedRequest,
    DownloadCreateOut,
    DownloadJobOut,
    DownloadLimitsOut,
    DownloadLimitsUpdate,
    DownloadRequest,
    PauseAllOut,
    PriorityRequest,
    ResumeAllOut,
    download_job_to_out,
)

router = APIRouter(prefix="/api/downloads", tags=["downloads"])

_ACTIVE_JOB_STATUSES = {"queued", "active", "paused"}
_SKIP_EPISODE_STATUSES = {"downloaded", "queued", "downloading"}


def _status_value(obj) -> str:
    return str(getattr(obj, "value", obj))


def _worker(request: Request) -> DownloadWorker:
    return request.app.state.download_worker


def _limits_out(limits) -> DownloadLimitsOut:
    return DownloadLimitsOut(**limits.to_dict())


@router.get("/limits", response_model=DownloadLimitsOut)
async def get_limits(request: Request) -> DownloadLimitsOut:
    return _limits_out(_worker(request).get_limits())


@router.put("/limits", response_model=DownloadLimitsOut)
async def put_limits(
    payload: DownloadLimitsUpdate, request: Request
) -> DownloadLimitsOut:
    try:
        limits = await _worker(request).update_limits(
            max_overall_download_limit_kbps=payload.max_overall_download_limit_kbps,
            max_concurrent_downloads=payload.max_concurrent_downloads,
            connections_per_file=payload.connections_per_file,
        )
    except ValueError as exc:
        raise HTTPException(status_code=422, detail=str(exc)) from exc
    return _limits_out(limits)


@router.post("", response_model=DownloadCreateOut, status_code=201)
async def create_downloads(
    payload: DownloadRequest,
    request: Request,
    session: Session = Depends(get_session),
) -> DownloadCreateOut:
    worker = _worker(request)
    settings = request.app.state.settings

    episode_ids = list(dict.fromkeys(payload.episode_ids))  # dedupe, keep order
    episodes: list[Episode] = []
    for episode_id in episode_ids:
        episode = session.get(Episode, episode_id)
        if episode is None:
            raise HTTPException(
                status_code=404, detail=f"Episode {episode_id} not found"
            )
        episodes.append(episode)

    eligible: list[Episode] = []
    for episode in episodes:
        if _status_value(episode.status) in _SKIP_EPISODE_STATUSES:
            continue
        if not episode.file_url and not episode.filename:
            continue  # nothing downloadable known for this row
        existing = session.query(DownloadJob).filter_by(episode_id=episode.id).all()
        if any(_status_value(j.status) in _ACTIVE_JOB_STATUSES for j in existing):
            continue
        eligible.append(episode)

    estimated = estimate_size(eligible)
    # Guard on KNOWN bytes only: unknown sizes skip their own bytes, but
    # must not mask known bytes that alone exceed free space.
    needed = known_size_total(eligible)
    try:
        free = worker.check_fits(needed)
    except InsufficientSpaceError as exc:
        raise HTTPException(status_code=409, detail=str(exc)) from exc

    if not eligible:
        return DownloadCreateOut(jobs=[], estimated_bytes=estimated, free_bytes=free)

    try:
        await worker.ensure_client_started()
    except Aria2Unavailable as exc:
        raise HTTPException(status_code=503, detail=str(exc)) from exc

    jobs: list[DownloadJob] = []
    for episode in eligible:
        # Shared creation path (also used by keep-next-ready automation).
        jobs.append(create_download_job(session, episode, settings.library_path))
    session.commit()
    for job in jobs:
        session.refresh(job)
    positions = compute_queue_positions(session)
    out_jobs = [
        download_job_to_out(j, queue_position=positions.get(j.id)) for j in jobs
    ]

    await worker.enqueue([j.id for j in jobs])
    return DownloadCreateOut(jobs=out_jobs, estimated_bytes=estimated, free_bytes=free)


@router.get("", response_model=list[DownloadJobOut])
def list_downloads(
    active_only: bool = False,
    session: Session = Depends(get_session),
) -> list[DownloadJobOut]:
    query = session.query(DownloadJob).options(
        joinedload(DownloadJob.title),
        joinedload(DownloadJob.episode),
    )
    if active_only:
        query = query.filter(
            DownloadJob.status.in_(
                [
                    DownloadJobStatus.QUEUED,
                    DownloadJobStatus.ACTIVE,
                    DownloadJobStatus.PAUSED,
                ]
            )
        )
    jobs = query.order_by(DownloadJob.id).all()
    positions = compute_queue_positions(session)
    return [download_job_to_out(j, queue_position=positions.get(j.id)) for j in jobs]


@router.get("/stream")
async def stream_downloads(request: Request):
    worker = _worker(request)
    queue = worker.subscribe()

    async def generate():
        dropped = worker.subscriber_dropped_event(queue)
        get_task = None
        drop_task = None
        try:
            yield f"data: {json.dumps(worker.snapshot())}\n\n"
            while True:
                # A dropped (too-slow) subscriber's generator ends;
                # EventSource then reconnects and gets a fresh snapshot.
                get_task = asyncio.ensure_future(queue.get())
                drop_task = asyncio.ensure_future(dropped.wait())
                done, pending = await asyncio.wait(
                    {get_task, drop_task},
                    return_when=asyncio.FIRST_COMPLETED,
                )
                # Cancel every loser before dropping refs: otherwise a
                # winning queue.get() leaks the pending dropped.wait()
                # task (and its Event waiter) once per snapshot for the
                # life of the connection. Awaiting the cancellations
                # makes the cleanup complete before the next yield.
                for task in pending:
                    task.cancel()
                if pending:
                    await asyncio.gather(*pending, return_exceptions=True)
                if drop_task in done and dropped.is_set():
                    break
                snapshot = get_task.result()
                get_task = None
                drop_task = None
                yield f"data: {json.dumps(snapshot)}\n\n"
        finally:
            for task in (get_task, drop_task):
                if task is not None:
                    task.cancel()
            worker.unsubscribe(queue)

    return StreamingResponse(
        generate(),
        media_type="text/event-stream",
        headers={"Cache-Control": "no-cache", "X-Accel-Buffering": "no"},
    )


@router.post("/clear-finished", response_model=ClearFinishedOut)
def clear_finished(
    request: Request,
    payload: ClearFinishedRequest | None = Body(default=None),
    session: Session = Depends(get_session),
) -> ClearFinishedOut:
    """Delete finished (complete/error) job rows only; never touches files
    on disk, and never deletes queued/active/paused rows even when those
    statuses are listed in the request. Omitted ``statuses`` defaults to
    both complete and error; an explicit empty list deletes nothing."""
    requested = (
        payload.statuses
        if payload is not None and payload.statuses is not None
        else ["complete", "error"]
    )
    deletable = [
        DownloadJobStatus(status)
        for status in requested
        if status in ("complete", "error")
    ]
    if not deletable:
        return ClearFinishedOut(deleted=0)
    deleted = (
        session.query(DownloadJob)
        .filter(DownloadJob.status.in_(deletable))
        .delete(synchronize_session=False)
    )
    session.commit()
    _worker(request).broadcast()  # subscribers learn rows are gone
    return ClearFinishedOut(deleted=int(deleted))


async def _control(request: Request, job_id: int, action: str) -> DownloadJobOut:
    worker = _worker(request)
    try:
        if action == "pause":
            return await worker.pause_job(job_id)
        if action == "resume":
            return await worker.resume_job(job_id)
        if action == "cancel":
            return await worker.cancel_job(job_id)
        return await worker.retry_job(job_id)
    except JobNotFound as exc:
        raise HTTPException(status_code=404, detail=str(exc)) from exc
    except InvalidJobState as exc:
        raise HTTPException(status_code=409, detail=str(exc)) from exc


@router.post("/{job_id}/pause", response_model=DownloadJobOut)
async def pause_download(job_id: int, request: Request) -> DownloadJobOut:
    return await _control(request, job_id, "pause")


@router.post("/{job_id}/resume", response_model=DownloadJobOut)
async def resume_download(job_id: int, request: Request) -> DownloadJobOut:
    return await _control(request, job_id, "resume")


@router.post("/{job_id}/cancel", response_model=DownloadJobOut)
async def cancel_download(job_id: int, request: Request) -> DownloadJobOut:
    return await _control(request, job_id, "cancel")


@router.post("/{job_id}/retry", response_model=DownloadJobOut)
async def retry_download(job_id: int, request: Request) -> DownloadJobOut:
    return await _control(request, job_id, "retry")


@router.post("/pause-all", response_model=PauseAllOut)
async def pause_all_downloads(request: Request) -> PauseAllOut:
    """Master pause (idempotent): persists queue_paused=true in
    download-limits.json, pauses every active job (aria2 pauseAll when
    running, else per-job), and blocks all scheduler starts."""
    result = await _worker(request).pause_all()
    return PauseAllOut(**result)


@router.post("/resume-all", response_model=ResumeAllOut)
async def resume_all_downloads(request: Request) -> ResumeAllOut:
    """Master resume (idempotent): clears queue_paused and makes every
    paused job eligible through the scheduler (concurrency/battery
    gates still apply to actual starts)."""
    result = await _worker(request).resume_all()
    return ResumeAllOut(**result)


@router.post("/{job_id}/priority", response_model=DownloadJobOut)
async def move_download_priority(
    job_id: int, payload: PriorityRequest, request: Request
) -> DownloadJobOut:
    """Move a queued/paused job one step up/down in scheduler order
    (priorities rewritten to (n-i)*10 after the swap). Active/complete/
    error jobs -> 409; at either end this is a no-op."""
    try:
        return await _worker(request).move_priority(job_id, payload.direction)
    except JobNotFound as exc:
        raise HTTPException(status_code=404, detail=str(exc)) from exc
    except InvalidJobState as exc:
        raise HTTPException(status_code=409, detail=str(exc)) from exc
