"""Download worker: single scheduler task over an asyncio.Queue.

Design (Task 5 + runtime-limits scope addition):

* One scheduler task blocks on an internal wake event (never sleep-polls
  when idle). ``enqueue(job_ids)`` puts job ids on the queue and wakes it.
  The scheduler starts jobs while ``active < max_concurrent_downloads``;
  each started job gets its own poll task that polls aria2 ``tellStatus``
  every ``poll_interval`` seconds while active (polling stops when the job
  leaves the active state). Unstarted jobs stay queued.
* aria2 is lazily started on the first job and stopped when the queue
  drains (stop-when-idle). ``is_idle`` is true when the queue is empty and
  no job is active; battery-deferred jobs alone count as idle (aria2 is
  stopped while parked — I-4).
* Restart reconciliation (I-1): ``start()`` demotes DB-active jobs to
  queued (dead gid cleared, byte counters kept) and enqueues queued +
  demoted jobs through the scheduler, so a server restart never wedges
  jobs in queued/active with no poller.
* Guardrail: before each start, the worker re-checks that the episode's
  known size fits the library filesystem; if not, the job is paused with
  both numbers in its error text. Unknown sizes (``None``) skip the check.
* Battery: when ``pause_on_low_battery`` is set and the battery is <30%
  and discharging, jobs are not started; they are parked in a deferred
  set (DB status stays ``queued``) and only re-checked when the next job
  event arrives (enqueue/resume) — never by polling. When parked jobs are
  all that remain, aria2 is stopped (I-4); the AC-resume start fresh-
  addUri's them (dead-gid handling in ``_try_start``).
* On complete: episode -> ``downloaded``. On error: episode ->
  ``available`` (retryable); the partial file and aria2 control file stay
  in the destination directory so a retry resumes. ``retry`` resets the
  SAME DownloadJob row to ``queued`` (documented choice) with the old gid
  removed and cleared.
* Progress: snapshots (list of DownloadJobOut dicts) broadcast to SSE
  subscribers only when the snapshot changed (I-2: per-poll before/after
  projection of bytes/speed/status/error fields; subscriber queues are
  bounded and slow subscribers are dropped). aria2 field names never
  leave this module — snapshots use DB/API names only.

Download limits (speed / concurrency / connections per file) are held by
the worker, persisted atomically to ``data/download-limits.json``, loaded
at worker start (corrupt/missing -> Settings defaults), and applied live
to a running aria2 via ``aria2.changeGlobalOption``.
"""

import asyncio
import json
import logging
import shutil
from dataclasses import dataclass, replace
from pathlib import Path
from urllib.parse import unquote, urlsplit

from sqlalchemy.orm import Session, joinedload

from app.config import PROJECT_ROOT, Settings
from app.db import open_session
from app.downloads.aria2_client import Aria2Client, Aria2Unavailable
from app.models import (
    DownloadJob,
    DownloadJobStatus,
    Episode,
    EpisodeStatus,
    Title,
)
from app.schemas import DownloadJobOut, download_job_to_out

logger = logging.getLogger(__name__)

BATTERY_LOW_PERCENT = 30
SUBSCRIBER_QUEUE_MAXSIZE = 64
_POLL_FAILURE_LIMIT = 5
_SNAPSHOT_FIELDS = (
    "id",
    "status",
    "bytes_downloaded",
    "total_bytes",
    "download_speed_bps",
    "error",
)
_ILLEGAL_CHARS = set('/\\:*?"<>|')


class InsufficientSpaceError(Exception):
    def __init__(self, needed: int, free: int):
        self.needed = needed
        self.free = free
        super().__init__(
            f"insufficient space: needs {needed} bytes, free {free} bytes"
        )


class JobNotFound(LookupError):
    pass


class InvalidJobState(ValueError):
    pass


# ------------------------------------------------------------------- helpers


def free_bytes_for(path, disk_usage_fn=shutil.disk_usage) -> int:
    """Free bytes for ``path``'s filesystem (walks up to an existing parent)."""
    candidate = Path(path)
    while not candidate.exists() and candidate.parent != candidate:
        candidate = candidate.parent
    return int(disk_usage_fn(candidate).free)


def estimate_size(episodes) -> int | None:
    """Sum of episode sizes, or ``None`` if empty or any size is unknown."""
    sizes = [ep.size_bytes for ep in episodes]
    if not sizes or any(s is None for s in sizes):
        return None
    return int(sum(sizes))


def known_size_total(episodes) -> int:
    """Sum of KNOWN episode sizes only (unknown sizes contribute 0).

    This is the guardrail input: a queue's known bytes must fit even when
    other episodes' sizes are unknown. ``estimate_size`` stays the
    response-facing number (null when anything is unknown).
    """
    return int(sum(ep.size_bytes for ep in episodes if ep.size_bytes is not None))


def sanitize_component(name: str) -> str:
    """Replace filesystem-illegal chars; strip trailing dots/spaces."""
    cleaned = "".join(
        "_" if (ch in _ILLEGAL_CHARS or ord(ch) < 32) else ch for ch in str(name)
    )
    cleaned = cleaned.strip().rstrip(". ")
    return cleaned or "Untitled"


def _episode_filename(episode: Episode) -> str:
    if episode.filename:
        return episode.filename
    if episode.name:
        return episode.name
    if episode.file_url:
        base = unquote(urlsplit(episode.file_url).path).rstrip("/").rsplit("/", 1)[-1]
        if base:
            return base
    return f"download-{episode.id or 0}"


def dest_path_for(library_path, title: Title, episode: Episode) -> Path:
    kind = str(getattr(title.kind, "value", title.kind))
    title_dir = sanitize_component(title.name)
    if title.year is not None:
        title_dir = f"{title_dir} ({title.year})"
    filename = sanitize_component(_episode_filename(episode))
    base = Path(library_path)
    if kind == "tv":
        season = episode.season_number or 1
        dest_dir = base / "TV" / title_dir / f"Season {season:02d}"
    else:
        dest_dir = base / "Movies" / title_dir
    return dest_dir / filename


def read_battery(root: str | Path = "/sys/class/power_supply") -> tuple[int | None, bool]:
    """(capacity_percent|None, discharging) from the first BAT* supply."""
    try:
        batteries = sorted(Path(root).glob("BAT*"))
    except OSError:
        return None, False
    for battery in batteries:
        try:
            capacity_file = battery / "capacity"
            if not capacity_file.is_file():
                continue
            capacity = int(capacity_file.read_text(encoding="utf-8").strip())
            discharging = False
            status_file = battery / "status"
            if status_file.is_file():
                discharging = status_file.read_text(encoding="utf-8").strip().lower() == "discharging"
            return capacity, discharging
        except (OSError, ValueError):
            continue
    return None, False


def battery_is_low(capacity: int | None, discharging: bool, threshold: int = BATTERY_LOW_PERCENT) -> bool:
    return capacity is not None and discharging and capacity < threshold


def _status_value(obj) -> str:
    return str(getattr(obj, "value", obj))


# --------------------------------------------------------------------- limits


@dataclass
class DownloadLimits:
    max_overall_download_limit_kbps: int = 0  # 0 = unlimited
    max_concurrent_downloads: int = 1
    connections_per_file: int = 8

    def validate(self) -> None:
        if self.max_overall_download_limit_kbps < 0:
            raise ValueError("max_overall_download_limit_kbps must be >= 0")
        if not 1 <= self.max_concurrent_downloads <= 4:
            raise ValueError("max_concurrent_downloads must be between 1 and 4")
        if not 1 <= self.connections_per_file <= 16:
            raise ValueError("connections_per_file must be between 1 and 16")

    def to_dict(self) -> dict:
        return {
            "max_overall_download_limit_kbps": self.max_overall_download_limit_kbps,
            "max_concurrent_downloads": self.max_concurrent_downloads,
            "connections_per_file": self.connections_per_file,
        }

    @classmethod
    def defaults_from_settings(cls, settings: Settings) -> "DownloadLimits":
        return cls(
            max_overall_download_limit_kbps=settings.max_download_kbps,
            max_concurrent_downloads=settings.max_concurrent_downloads,
            connections_per_file=settings.max_connections_per_file,
        )

    @classmethod
    def from_dict(cls, data, defaults: "DownloadLimits") -> "DownloadLimits":
        try:
            candidate = cls(
                max_overall_download_limit_kbps=int(
                    data.get("max_overall_download_limit_kbps", defaults.max_overall_download_limit_kbps)
                ),
                max_concurrent_downloads=int(
                    data.get("max_concurrent_downloads", defaults.max_concurrent_downloads)
                ),
                connections_per_file=int(
                    data.get("connections_per_file", defaults.connections_per_file)
                ),
            )
            candidate.validate()
            return candidate
        except Exception:  # noqa: BLE001 - corrupt file -> defaults
            return replace(defaults)


# --------------------------------------------------------------------- worker


class DownloadWorker:
    def __init__(
        self,
        settings: Settings,
        client=None,
        *,
        session_factory=None,
        battery_reader=None,
        disk_usage_fn=shutil.disk_usage,
        poll_interval: float = 1.0,
        limits_path: str | Path | None = None,
    ):
        self.settings = settings
        self.client = client if client is not None else Aria2Client(settings.aria2c_path)
        self._session_factory = session_factory or (lambda: open_session(settings))
        self._battery_reader = battery_reader or read_battery
        self._disk_usage_fn = disk_usage_fn
        self.poll_interval = poll_interval
        self.limits_path = Path(limits_path) if limits_path else PROJECT_ROOT / "data" / "download-limits.json"
        self._limits = self._load_limits()

        self._queue: asyncio.Queue[int] | None = None
        self._wake: asyncio.Event | None = None
        self._task: asyncio.Task | None = None
        self._poll_tasks: dict[int, asyncio.Task] = {}
        self._active: set[int] = set()
        self._deferred: set[int] = set()
        self._subscribers: set[asyncio.Queue] = set()
        self._subscriber_dropped: dict[asyncio.Queue, asyncio.Event] = {}
        self._last_broadcast_projection: str | None = None
        self._stopping = False

    # ------------------------------------------------------------- guardrail

    @staticmethod
    def assert_fits(size: int | None, library_path, *, disk_usage_fn=shutil.disk_usage) -> int:
        """Return free bytes; raise InsufficientSpaceError when size > free."""
        free = free_bytes_for(library_path, disk_usage_fn)
        if size is not None and size > free:
            raise InsufficientSpaceError(size, free)
        return free

    def free_bytes(self, path=None) -> int:
        return free_bytes_for(path or self.settings.library_path, self._disk_usage_fn)

    def check_fits(self, size: int | None, path=None) -> int:
        """Instance guardrail check honoring the injected disk_usage_fn.

        ``None`` (a single episode of unknown size, worker re-check)
        skips the check for that job; queue-level POST checks pass the
        known-size sum instead (see ``known_size_total``).
        """
        return self.assert_fits(
            size,
            path or self.settings.library_path,
            disk_usage_fn=self._disk_usage_fn,
        )

    # ---------------------------------------------------------------- limits

    def _load_limits(self) -> DownloadLimits:
        defaults = DownloadLimits.defaults_from_settings(self.settings)
        try:
            raw = self.limits_path.read_text(encoding="utf-8")
            data = json.loads(raw)
        except Exception:  # noqa: BLE001 - missing/corrupt -> defaults
            return defaults
        if not isinstance(data, dict):
            return defaults
        return DownloadLimits.from_dict(data, defaults)

    def _save_limits(self) -> None:
        self.limits_path.parent.mkdir(parents=True, exist_ok=True)
        tmp_path = self.limits_path.with_name(self.limits_path.name + ".tmp")
        tmp_path.write_text(
            json.dumps(self._limits.to_dict(), indent=2) + "\n", encoding="utf-8"
        )
        tmp_path.replace(self.limits_path)  # atomic on same filesystem

    def get_limits(self) -> DownloadLimits:
        return replace(self._limits)

    async def update_limits(
        self,
        *,
        max_overall_download_limit_kbps: int | None = None,
        max_concurrent_downloads: int | None = None,
        connections_per_file: int | None = None,
    ) -> DownloadLimits:
        updated = replace(self._limits)
        if max_overall_download_limit_kbps is not None:
            updated.max_overall_download_limit_kbps = int(max_overall_download_limit_kbps)
        if max_concurrent_downloads is not None:
            updated.max_concurrent_downloads = int(max_concurrent_downloads)
        if connections_per_file is not None:
            updated.connections_per_file = int(connections_per_file)
        updated.validate()
        self._limits = updated
        self._save_limits()
        await self._apply_limits_live()
        self._wake_up()  # a raised concurrency limit may admit queued jobs
        return replace(updated)

    async def _apply_limits_live(self) -> None:
        if not getattr(self.client, "running", False):
            return
        kbps = self._limits.max_overall_download_limit_kbps
        options = {
            "max-overall-download-limit": f"{kbps}K" if kbps > 0 else "0",
            "max-concurrent-downloads": str(self._limits.max_concurrent_downloads),
        }
        try:
            await self.client.change_global_option(options)
        except Exception:  # noqa: BLE001 - persisted; applies at next start
            logger.warning("failed to apply download limits live", exc_info=True)

    # -------------------------------------------------------------- lifecycle

    def _ensure_primitives(self) -> None:
        if self._queue is None:
            self._queue = asyncio.Queue()
        if self._wake is None:
            self._wake = asyncio.Event()

    def _wake_up(self) -> None:
        if self._wake is not None:
            self._wake.set()

    @property
    def is_idle(self) -> bool:
        # I-4: battery-deferred jobs alone are idle (nothing active or
        # running; aria2 is stopped while parked).
        queue_empty = self._queue is None or self._queue.empty()
        return queue_empty and not self._active

    def _reconcile_on_start(self) -> list[int]:
        """I-1(a): demote DB-active jobs to queued (clear the dead gid,
        keep byte counters) and return queued+demoted ids in DB order.
        Jobs already tracked (in the internal queue, battery-deferred, or
        with a live poller) are skipped, so calling start() on a running
        worker only sweeps up orphans. A DB failure here must never
        prevent the worker from starting."""
        skip_queued = set(self._deferred)
        if self._queue is not None:
            try:
                skip_queued.update(self._queue._queue)  # asyncio.Queue deque
            except Exception:  # noqa: BLE001 - duplicate entries are harmless
                pass
        skip_active = {
            job_id
            for job_id, task in self._poll_tasks.items()
            if not task.done()
        }
        session = None
        try:
            session = self._open()
            jobs = (
                session.query(DownloadJob)
                .filter(
                    DownloadJob.status.in_(
                        [DownloadJobStatus.QUEUED, DownloadJobStatus.ACTIVE]
                    )
                )
                .order_by(DownloadJob.id)
                .all()
            )
            job_ids: list[int] = []
            for job in jobs:
                status = _status_value(job.status)
                if status == "active" and job.id not in skip_active:
                    job.status = DownloadJobStatus.QUEUED
                    job.aria2_gid = None
                    job.download_speed_bps = 0
                    job_ids.append(job.id)
                elif status == "queued" and job.id not in skip_queued:
                    job_ids.append(job.id)
            if job_ids:
                session.commit()
            return job_ids
        except Exception:  # noqa: BLE001 - boot must not die on reconcile
            logger.warning("failed to reconcile jobs on worker start", exc_info=True)
            try:
                if session is not None:
                    session.rollback()
            except Exception:  # noqa: BLE001
                pass
            return []
        finally:
            if session is not None:
                session.close()

    async def start(self) -> None:
        self._limits = self._load_limits()
        self._ensure_primitives()
        assert self._queue is not None
        if self._task is not None and not self._task.done():
            # Already running: sweep only untracked orphans (see
            # _reconcile_on_start) so a restart-style start() call can
            # never leave queued/active rows wedged.
            swept = self._reconcile_on_start()
            for job_id in swept:
                self._queue.put_nowait(job_id)
            if swept:
                self._wake_up()
            return
        self._stopping = False
        # Reconcile BEFORE the scheduler task exists: demoted/queued ids
        # are queued first, then the scheduler admits them through the
        # normal battery + concurrency gates in _try_start.
        for job_id in self._reconcile_on_start():
            self._queue.put_nowait(job_id)
        self._task = asyncio.create_task(self._scheduler())

    async def stop(self) -> None:
        self._stopping = True
        self._wake_up()
        tasks = list(self._poll_tasks.values())
        for task in tasks:
            task.cancel()
        if self._task is not None:
            self._task.cancel()
            tasks.append(self._task)
        if tasks:
            await asyncio.gather(*tasks, return_exceptions=True)
        self._poll_tasks.clear()
        self._active.clear()
        if getattr(self.client, "running", False):
            await self.client.stop()

    async def ensure_client_started(self) -> None:
        """Start aria2 if needed and (re)apply persisted limits. Raises
        Aria2Unavailable when the binary is missing."""
        if getattr(self.client, "running", False):
            return
        await self.client.start()
        await self._apply_limits_live()

    # -------------------------------------------------------------- snapshots

    def _open(self) -> Session:
        return self._session_factory()

    def snapshot(self) -> list[dict]:
        session = self._open()
        try:
            jobs = (
                session.query(DownloadJob)
                .options(
                    joinedload(DownloadJob.title),
                    joinedload(DownloadJob.episode),
                )
                .order_by(DownloadJob.id)
                .all()
            )
            return [download_job_to_out(j).model_dump(mode="json") for j in jobs]
        finally:
            session.close()

    def subscribe(self) -> asyncio.Queue:
        queue: asyncio.Queue = asyncio.Queue(maxsize=SUBSCRIBER_QUEUE_MAXSIZE)
        self._subscribers.add(queue)
        self._subscriber_dropped.setdefault(queue, asyncio.Event())
        return queue

    def unsubscribe(self, queue: asyncio.Queue) -> None:
        self._subscribers.discard(queue)
        self._subscriber_dropped.pop(queue, None)

    def subscriber_dropped_event(self, queue: asyncio.Queue) -> asyncio.Event:
        """Event set when ``queue`` is dropped for falling behind (I-2);
        the SSE generator races its queue read against this event."""
        event = self._subscriber_dropped.get(queue)
        if event is None:
            event = asyncio.Event()
            self._subscriber_dropped[queue] = event
        return event

    def _drop_subscriber(self, queue: asyncio.Queue) -> None:
        self._subscribers.discard(queue)
        event = self._subscriber_dropped.get(queue)
        if event is not None:
            event.set()
        logger.warning(
            "dropping slow downloads subscriber (queue full at %s)",
            SUBSCRIBER_QUEUE_MAXSIZE,
        )

    @staticmethod
    def _projection(snap) -> str:
        return json.dumps(
            [
                {field: job.get(field) for field in _SNAPSHOT_FIELDS}
                for job in snap
            ],
            sort_keys=True,
            default=str,
        )

    def _snapshot_projection(self, snap=None) -> str:
        if snap is None:
            snap = self.snapshot()
        return self._projection(snap)

    def broadcast(self) -> None:
        """Deliver the current snapshot to every subscriber.

        This is the low-frequency, event-driven path (enqueue/pause/
        resume/cancel/retry/fail/start). The high-frequency poll path
        gates on the before/after projection comparison in _poll_job
        (I-2) and only calls this when a job actually changed.
        A subscriber whose bounded queue is full is dropped.
        """
        if not self._subscribers:
            return
        try:
            snap = self.snapshot()
        except Exception:  # noqa: BLE001 - a dead DB must not kill the worker
            logger.warning("failed to build snapshot for broadcast", exc_info=True)
            return
        self._last_broadcast_projection = self._projection(snap)
        for queue in list(self._subscribers):
            try:
                queue.put_nowait(snap)
            except asyncio.QueueFull:
                self._drop_subscriber(queue)

    def _job_out(self, job_id: int) -> DownloadJobOut:
        session = self._open()
        try:
            job = session.get(DownloadJob, job_id)
            if job is None:
                raise JobNotFound(f"Download job {job_id} not found")
            return download_job_to_out(job)
        finally:
            session.close()

    # ---------------------------------------------------------------- enqueue

    def _requeue_deferred(self) -> None:
        if not self._deferred or self._queue is None:
            return
        for job_id in sorted(self._deferred):
            self._queue.put_nowait(job_id)
        self._deferred.clear()

    async def enqueue(self, job_ids) -> None:
        await self.start()
        self._ensure_primitives()
        assert self._queue is not None
        self._requeue_deferred()  # next job event: re-check battery-parked jobs
        for job_id in job_ids:
            self._queue.put_nowait(int(job_id))
        self._wake_up()
        self.broadcast()

    # ----------------------------------------------------------- job controls

    async def pause_job(self, job_id: int) -> DownloadJobOut:
        session = self._open()
        try:
            job = session.get(DownloadJob, job_id)
            if job is None:
                raise JobNotFound(f"Download job {job_id} not found")
            if _status_value(job.status) in ("complete", "error"):
                raise InvalidJobState(f"cannot pause a job in status {_status_value(job.status)}")
            gid = job.aria2_gid
        finally:
            session.close()
        if gid and getattr(self.client, "running", False):
            try:
                await self.client.pause(gid)
            except Exception:  # noqa: BLE001 - DB state below is authoritative
                logger.debug("aria2 pause failed for job %s", job_id, exc_info=True)
        session = self._open()
        try:
            job = session.get(DownloadJob, job_id)
            assert job is not None
            if _status_value(job.status) in ("queued", "active"):
                job.status = DownloadJobStatus.PAUSED
                job.download_speed_bps = 0
                session.commit()
                session.refresh(job)
            out = download_job_to_out(job)
        finally:
            session.close()
        self._deferred.discard(job_id)
        self.broadcast()
        return out

    async def resume_job(self, job_id: int) -> DownloadJobOut:
        session = self._open()
        try:
            job = session.get(DownloadJob, job_id)
            if job is None:
                raise JobNotFound(f"Download job {job_id} not found")
            status = _status_value(job.status)
            if status in ("complete", "error"):
                raise InvalidJobState(f"cannot resume a job in status {status}")
            gid = job.aria2_gid
            episode_id = job.episode_id
            out = download_job_to_out(job)
        finally:
            session.close()
        if status == "active":
            poll_task = self._poll_tasks.get(job_id)
            if poll_task is not None and not poll_task.done():
                return out  # live poller: resume is idempotent
            # I-1(b): orphaned active row (restart / dead poller) — demote
            # to queued (dead gid cleared, byte counters kept) and requeue
            # through the scheduler's battery/concurrency gates.
            session = self._open()
            try:
                job = session.get(DownloadJob, job_id)
                assert job is not None
                if _status_value(job.status) == "active":
                    job.status = DownloadJobStatus.QUEUED
                    job.aria2_gid = None
                    job.download_speed_bps = 0
                    session.commit()
            finally:
                session.close()
            self._active.discard(job_id)
            await self.enqueue([job_id])
            return self._job_out(job_id)

        if status == "queued":
            # Ensure the job is actually on its way (restart leftovers,
            # battery-deferred re-check) instead of assuming the queue has
            # it; a duplicate queue entry is a harmless no-op in _try_start.
            await self.enqueue([job_id])
            return self._job_out(job_id)

        # Fast path: the gid is still live in a running aria2 — unpause THAT
        # download and reactivate it in place. No second addUri, no orphan
        # gid, and no second poller for the job. Only when there is no live
        # gid/client (or the battery guard applies) fall through to the
        # queued path, where _try_start starts a fresh/resumed download.
        if gid and getattr(self.client, "running", False) and not self._battery_low_now():
            try:
                await self.client.unpause(gid)
            except Exception:  # noqa: BLE001 - fall through to queued/addUri
                logger.warning(
                    "unpause of gid %s failed for job %s; falling back to fresh start",
                    gid, job_id, exc_info=True,
                )
            else:
                await self.start()  # ensure scheduler primitives/task exist
                session = self._open()
                try:
                    job = session.get(DownloadJob, job_id)
                    assert job is not None
                    if _status_value(job.status) == "paused":
                        job.status = DownloadJobStatus.ACTIVE
                        job.error = None
                        if episode_id:
                            episode = session.get(Episode, episode_id)
                            if episode is not None and _status_value(episode.status) != "downloaded":
                                episode.status = EpisodeStatus.DOWNLOADING
                        session.commit()
                        session.refresh(job)
                    out = download_job_to_out(job)
                finally:
                    session.close()
                if _status_value(out.status) == "active":
                    self._active.add(job_id)
                    if job_id not in self._poll_tasks:
                        self._poll_tasks[job_id] = asyncio.create_task(self._poll_job(job_id))
                    self.broadcast()
                    return out
                # Cancelled/paused again while unpausing: leave DB state as-is.
                return out

        session = self._open()
        try:
            job = session.get(DownloadJob, job_id)
            assert job is not None
            if _status_value(job.status) == "paused":
                job.status = DownloadJobStatus.QUEUED
                job.error = None
                session.commit()
        finally:
            session.close()
        await self.enqueue([job_id])
        return self._job_out(job_id)

    async def cancel_job(self, job_id: int) -> DownloadJobOut:
        session = self._open()
        try:
            job = session.get(DownloadJob, job_id)
            if job is None:
                raise JobNotFound(f"Download job {job_id} not found")
            status = _status_value(job.status)
            if status == "complete":
                raise InvalidJobState("cannot cancel a completed job")
            gid = job.aria2_gid
            episode_id = job.episode_id
        finally:
            session.close()
        if gid and getattr(self.client, "running", False):
            try:
                await self.client.remove(gid)
            except Exception:  # noqa: BLE001
                logger.debug("aria2 remove failed for job %s", job_id, exc_info=True)
        session = self._open()
        try:
            job = session.get(DownloadJob, job_id)
            assert job is not None
            if _status_value(job.status) != "error":
                # No "cancelled" job status exists; cancelled jobs land in
                # error with an explicit message and are retryable.
                job.status = DownloadJobStatus.ERROR
                job.error = "cancelled by user"
                job.download_speed_bps = 0
                if episode_id:
                    episode = session.get(Episode, episode_id)
                    if episode is not None and _status_value(episode.status) in ("queued", "downloading"):
                        episode.status = EpisodeStatus.AVAILABLE
                session.commit()
                session.refresh(job)
            out = download_job_to_out(job)
        finally:
            session.close()
        self._deferred.discard(job_id)
        self._active.discard(job_id)
        self.broadcast()
        return out

    async def retry_job(self, job_id: int) -> DownloadJobOut:
        session = self._open()
        try:
            job = session.get(DownloadJob, job_id)
            if job is None:
                raise JobNotFound(f"Download job {job_id} not found")
            status = _status_value(job.status)
            if status not in ("error", "paused"):
                raise InvalidJobState(f"cannot retry a job in status {status}; use retry after error/cancel")
            gid = job.aria2_gid
            episode_id = job.episode_id
        finally:
            session.close()
        if gid and getattr(self.client, "running", False):
            try:
                await self.client.remove(gid)
            except Exception:  # noqa: BLE001 - gid is cleared regardless
                logger.debug("aria2 remove of old gid failed for job %s", job_id, exc_info=True)
        session = self._open()
        try:
            job = session.get(DownloadJob, job_id)
            assert job is not None
            # Reset the SAME row (documented): dest_path is kept so the
            # partial file + aria2 control file resume where they left off.
            job.status = DownloadJobStatus.QUEUED
            job.error = None
            job.bytes_downloaded = 0
            job.download_speed_bps = 0
            job.aria2_gid = None
            if episode_id:
                episode = session.get(Episode, episode_id)
                if episode is not None:
                    if episode.size_bytes is not None:
                        job.total_bytes = episode.size_bytes
                    if _status_value(episode.status) != "downloaded":
                        episode.status = EpisodeStatus.QUEUED
            session.commit()
        finally:
            session.close()
        await self.enqueue([job_id])
        return self._job_out(job_id)

    # --------------------------------------------------------------- scheduler

    async def _scheduler(self) -> None:
        self._ensure_primitives()
        assert self._queue is not None and self._wake is not None
        while not self._stopping:
            self._wake.clear()
            while (
                not self._stopping
                and len(self._active) < self._limits.max_concurrent_downloads
                and not self._queue.empty()
            ):
                job_id = self._queue.get_nowait()
                try:
                    started = await self._try_start(job_id)
                except Exception:  # noqa: BLE001 - one bad job must not kill the scheduler
                    if asyncio.current_task() is not None and asyncio.current_task().cancelling():
                        raise
                    logger.warning("failed to start job %s", job_id, exc_info=True)
                    try:
                        self._fail_job(job_id, "failed to start download")
                    except Exception:  # noqa: BLE001
                        logger.warning("failed to mark job %s error", job_id, exc_info=True)
                    started = False
                finally:
                    self._queue.task_done()
                if started:
                    self._poll_tasks[job_id] = asyncio.create_task(self._poll_job(job_id))
            if self._stopping:
                break
            await self._maybe_stop_when_idle()  # e.g. guardrail-only drains
            await self._wake.wait()

    async def _maybe_stop_when_idle(self) -> None:
        if self._stopping or not self.is_idle:
            return
        if getattr(self.client, "running", False):
            try:
                await self.client.stop()
            except Exception:  # noqa: BLE001
                logger.warning("failed to stop aria2 when idle", exc_info=True)

    def _fail_job(self, job_id: int, message: str) -> None:
        session = self._open()
        try:
            job = session.get(DownloadJob, job_id)
            if job is None:
                return
            job.status = DownloadJobStatus.ERROR
            job.error = message
            job.download_speed_bps = 0
            if job.episode_id:
                episode = session.get(Episode, job.episode_id)
                if episode is not None and _status_value(episode.status) != "downloaded":
                    episode.status = EpisodeStatus.AVAILABLE
            session.commit()
        finally:
            session.close()
        self.broadcast()

    def _battery_low_now(self) -> bool:
        """True when starting/unpausing now would violate the battery guard."""
        if not self.settings.pause_on_low_battery:
            return False
        try:
            capacity, discharging = self._battery_reader()
        except Exception:  # noqa: BLE001 - unreadable battery never blocks
            return False
        return battery_is_low(capacity, discharging)

    async def _try_start(self, job_id: int) -> bool:
        session = self._open()
        try:
            job = session.get(DownloadJob, job_id)
            if job is None:
                return False
            if _status_value(job.status) != "queued":
                return False  # paused/cancelled while queued
            episode = session.get(Episode, job.episode_id) if job.episode_id else None
            url = job.url
            dest_path = job.dest_path
            needed = episode.size_bytes if episode is not None else job.total_bytes
            episode_id = job.episode_id
            existing_gid = job.aria2_gid
        finally:
            session.close()

        # Battery guard: park (DB stays queued), re-check at next job event.
        if self._battery_low_now():
            self._deferred.add(job_id)
            return False

        # Storage guardrail re-check before every start.
        try:
            self.check_fits(needed)
        except InsufficientSpaceError as exc:
            session = self._open()
            try:
                job = session.get(DownloadJob, job_id)
                if job is not None and _status_value(job.status) == "queued":
                    job.status = DownloadJobStatus.PAUSED
                    job.error = str(exc)
                    session.commit()
            finally:
                session.close()
            self.broadcast()
            return False

        client_was_running = bool(getattr(self.client, "running", False))
        try:
            await self.ensure_client_started()
        except Aria2Unavailable as exc:
            self._fail_job(job_id, str(exc))
            await self._maybe_stop_when_idle()
            return False
        except Exception as exc:  # noqa: BLE001
            self._fail_job(job_id, f"failed to start download engine: {exc}")
            await self._maybe_stop_when_idle()
            return False

        dest = Path(dest_path)
        try:
            dest.parent.mkdir(parents=True, exist_ok=True)
            gid = None
            if existing_gid and client_was_running:
                # Safety net for queued resumes: the gid is still live in
                # the running aria2 — unpause it instead of addUri-ing a
                # second download of the same file (no orphan gid).
                try:
                    await self.client.unpause(existing_gid)
                    gid = existing_gid
                except Exception:  # noqa: BLE001 - fall through to addUri
                    logger.warning(
                        "unpause of gid %s failed for job %s; starting fresh download",
                        existing_gid, job_id, exc_info=True,
                    )
            if gid is None:
                gid = await self.client.add_uri(
                    url,
                    dest.parent,
                    dest.name,
                    extra_options={
                        "max-connection-per-server": str(self._limits.connections_per_file)
                    },
                )
        except Exception as exc:  # noqa: BLE001
            self._fail_job(job_id, f"failed to start download: {exc}")
            await self._maybe_stop_when_idle()
            return False

        session = self._open()
        try:
            job = session.get(DownloadJob, job_id)
            if job is None:
                return False
            if _status_value(job.status) != "queued":
                # Cancelled/paused while addUri was in flight: undo the start.
                try:
                    await self.client.remove(gid)
                except Exception:  # noqa: BLE001
                    pass
                return False
            job.aria2_gid = gid
            job.status = DownloadJobStatus.ACTIVE
            job.error = None
            if episode_id:
                episode = session.get(Episode, episode_id)
                if episode is not None:
                    episode.status = EpisodeStatus.DOWNLOADING
            session.commit()
        finally:
            session.close()
        self._active.add(job_id)
        self.broadcast()
        return True

    async def _poll_job(self, job_id: int) -> None:
        failures = 0
        try:
            while not self._stopping:
                await asyncio.sleep(self.poll_interval)
                should_break = False
                terminal = False
                try:
                    # I-2: compare the projected snapshot before/after this
                    # poll and broadcast only on change.
                    before = self._snapshot_projection()
                    session = self._open()
                    try:
                        job = session.get(DownloadJob, job_id)
                        if job is None or _status_value(job.status) != "active":
                            should_break = True  # paused/cancelled meanwhile
                            gid = None
                        else:
                            gid = job.aria2_gid
                    finally:
                        session.close()
                    if should_break or not gid:
                        break
                    st = await self.client.status(gid)
                    terminal = self._apply_status(job_id, st)
                    after = self._snapshot_projection()
                except asyncio.CancelledError:
                    raise
                except Exception as exc:  # noqa: BLE001
                    # I-1(c): a per-poll failure (transient DB/RPC/apply
                    # error) must not wedge the job in active with no
                    # poller. Retry next tick; only after repeated
                    # consecutive failures fail the JOB to a retryable
                    # error state.
                    failures += 1
                    logger.warning(
                        "poll failed for job %s (attempt %s/%s): %s",
                        job_id, failures, _POLL_FAILURE_LIMIT, exc,
                        exc_info=True,
                    )
                    if failures >= _POLL_FAILURE_LIMIT:
                        try:
                            self._fail_job(
                                job_id, f"download polling failed: {exc}"
                            )
                        except Exception:  # noqa: BLE001 - DB may be the
                            # very thing failing; keep polling so a
                            # recovered DB can still fail/complete it.
                            logger.warning(
                                "failed to mark job %s error after poll failures",
                                job_id, exc_info=True,
                            )
                            failures = 0
                            continue
                        break
                    continue
                failures = 0
                if after != before:
                    self.broadcast()
                if terminal:
                    break
        finally:
            self._active.discard(job_id)
            self._poll_tasks.pop(job_id, None)
            self._wake_up()
            if not self._stopping:
                await self._maybe_stop_when_idle()

    def _apply_status(self, job_id: int, st: dict) -> bool:
        """Apply one tellStatus result. Returns True when the job is terminal
        for polling (complete/error/removed/paused)."""
        aria_status = st.get("status", "")
        session = self._open()
        try:
            job = session.get(DownloadJob, job_id)
            if job is None or _status_value(job.status) != "active":
                return True  # user paused/cancelled while we fetched status
            terminal = False
            if aria_status in ("active", "waiting", "error", ""):
                job.bytes_downloaded = int(st.get("completed") or 0)
                if st.get("total") is not None:
                    job.total_bytes = int(st["total"])
                job.download_speed_bps = int(st.get("downloadSpeed") or 0)
                if aria_status == "error":
                    job.status = DownloadJobStatus.ERROR
                    job.error = st.get("error") or "download failed"
                    job.download_speed_bps = 0
                    self._episode_available(session, job)
                    terminal = True
            elif aria_status == "paused":
                job.status = DownloadJobStatus.PAUSED
                job.download_speed_bps = 0
                terminal = True
            elif aria_status == "complete":
                job.bytes_downloaded = int(st.get("completed") or 0)
                if st.get("total") is not None:
                    job.total_bytes = int(st["total"])
                if job.total_bytes is not None and job.bytes_downloaded == 0:
                    job.bytes_downloaded = job.total_bytes
                job.download_speed_bps = 0
                job.status = DownloadJobStatus.COMPLETE
                job.error = None
                if job.episode_id:
                    episode = session.get(Episode, job.episode_id)
                    if episode is not None:
                        episode.status = EpisodeStatus.DOWNLOADED
                terminal = True
            elif aria_status == "removed":
                job.status = DownloadJobStatus.ERROR
                job.error = "download removed"
                job.download_speed_bps = 0
                self._episode_available(session, job)
                terminal = True
            else:  # unknown aria2 state: keep polling with fresh numbers
                job.bytes_downloaded = int(st.get("completed") or 0)
                if st.get("total") is not None:
                    job.total_bytes = int(st["total"])
                job.download_speed_bps = int(st.get("downloadSpeed") or 0)
            session.commit()
            return terminal
        finally:
            session.close()

    @staticmethod
    def _episode_available(session: Session, job: DownloadJob) -> None:
        if job.episode_id:
            episode = session.get(Episode, job.episode_id)
            if episode is not None and _status_value(episode.status) != "downloaded":
                episode.status = EpisodeStatus.AVAILABLE
