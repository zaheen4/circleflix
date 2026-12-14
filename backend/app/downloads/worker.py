"""Download worker: single scheduler task over an asyncio.Queue.

Design:

* One scheduler task blocks on an internal wake event (never sleep-polls
  when idle). ``enqueue(job_ids)`` puts job ids on the queue and wakes it.
  The scheduler starts jobs while ``active < max_concurrent_downloads``;
  each started job gets its own poll task that polls aria2 ``tellStatus``
  every ``poll_interval`` seconds while active (polling stops when the job
  leaves the active state). Unstarted jobs stay queued.
* aria2 is lazily started on the first job and stopped when the queue
  drains (stop-when-idle). ``is_idle`` is true when the queue is empty and
  no job is active; battery-deferred jobs alone count as idle (aria2 is
  stopped while parked).
* Restart reconciliation: ``start()`` demotes DB-active jobs to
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
  all that remain, aria2 is stopped; the AC-resume start fresh-
  addUri's them (dead-gid handling in ``_try_start``).
* On complete: episode -> ``downloaded``. On error: episode ->
  ``available`` (retryable); the partial file and aria2 control file stay
  in the destination directory so a retry resumes. ``retry`` resets the
  SAME DownloadJob row to ``queued`` (documented choice) with the old gid
  removed and cleared.
* Progress: snapshots (list of DownloadJobOut dicts) broadcast to SSE
  subscribers only when the snapshot changed (per-poll before/after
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
import re
import shutil
from dataclasses import dataclass, replace
from datetime import datetime, timedelta, timezone
from pathlib import Path
from urllib.parse import unquote, urlsplit

from sqlalchemy import func, or_
from sqlalchemy.orm import Session, joinedload

from app.config import Settings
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
    "priority",
    "queue_position",
    "attempts",
    "retry_at",
)

# Auto-retry (transient failures only): at most 3 scheduled retries with
# fixed backoff. Manual retry resets attempts/retry_at.
MAX_RETRY_ATTEMPTS = 3
RETRY_BACKOFF_SECONDS = (30, 120, 600)

# Conservative text heuristic. _apply_status persists only aria2's
# errorMessage string on the job (no errorCode column), so classification
# is primarily over that text; an aria2 errorCode seen at apply time is
# consulted too (code 2 = timeout). Explicit non-retryable signals win
# over retryable ones when both appear.
_NON_RETRYABLE_PHRASES = (
    "file not found",
    "resource not found",
    "no such file",
    "permission denied",
    "forbidden",
    "unauthorized",
    "no space",
    "insufficient space",
    "not enough space",
    "disk full",
    "enospc",
    "not installed",
    "unsupported protocol",
    "invalid url",
    "malformed",
    "cancelled",
    "canceled",
)
_NON_RETRYABLE_CODES = re.compile(r"\b(401|403|404|410)\b")
_RETRYABLE_PHRASES = (
    "timeout",
    "timed out",
    "connection reset",
    "connection refused",
    "connection closed",
    "connection aborted",
    "connection error",
    "connection lost",
    "network",
    "temporar",  # temporary / temporarily
    "bad gateway",
    "service unavailable",
    "server error",
    "too many requests",
    "rate limit",
    "broken pipe",
    "name resolution",
    "could not resolve",
    "failed to resolve",
    "reset by peer",
    "econnreset",
    "econnrefused",
    "etimedout",
    "try again",
)
_RETRYABLE_CODES = re.compile(r"\b(429|500|502|503|504)\b")
_ILLEGAL_CHARS = set('/\\:*?"<>|')


class InsufficientSpaceError(Exception):
    def __init__(self, needed: int, free: int):
        self.needed = needed
        self.free = free
        super().__init__(f"insufficient space: needs {needed} bytes, free {free} bytes")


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


def create_download_job(
    session: Session, episode: Episode, library_path
) -> DownloadJob:
    """The single job-creation path shared by POST /api/downloads and
    the keep-next-episode-ready automation: builds the queued job for
    ``episode`` at the canonical dest path and marks the episode queued.
    Caller commits and enqueues with the worker."""
    title = episode.title
    dest = dest_path_for(library_path, title, episode)
    job = DownloadJob(
        episode_id=episode.id,
        title_id=episode.title_id,
        url=episode.file_url or "",
        dest_path=str(dest),
        status=DownloadJobStatus.QUEUED,
        total_bytes=episode.size_bytes,
    )
    session.add(job)
    episode.status = EpisodeStatus.QUEUED
    return job


def read_battery(
    root: str | Path = "/sys/class/power_supply",
) -> tuple[int | None, bool]:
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
                discharging = (
                    status_file.read_text(encoding="utf-8").strip().lower()
                    == "discharging"
                )
            return capacity, discharging
        except (OSError, ValueError):
            continue
    return None, False


def battery_is_low(
    capacity: int | None, discharging: bool, threshold: int = BATTERY_LOW_PERCENT
) -> bool:
    return capacity is not None and discharging and capacity < threshold


def _normalize_dt(value):
    """Aware UTC datetime from a possibly-naive DB value (SQLite drops
    tzinfo); naive values are assumed UTC. None passes through."""
    if value is None:
        return None
    if getattr(value, "tzinfo", None) is None:
        return value.replace(tzinfo=timezone.utc)
    return value.astimezone(timezone.utc)


def _classify_retryable(text, error_code=None) -> bool:
    lowered = str(text or "").lower()
    if _NON_RETRYABLE_CODES.search(lowered):
        return False
    if any(phrase in lowered for phrase in _NON_RETRYABLE_PHRASES):
        return False
    if any(phrase in lowered for phrase in _RETRYABLE_PHRASES):
        return True
    if _RETRYABLE_CODES.search(lowered):
        return True
    # aria2 errorCode 2 is its timeout code; everything else text-governed.
    try:
        if error_code is not None and int(error_code) == 2:
            return True
    except (TypeError, ValueError):
        pass
    return False


# Exception types whose mere raising signals a transient transport/engine
# failure even when ``str(exc)`` is empty (httpx transport errors frequently
# carry no message). Matched by type NAME so httpx need not be imported here.
# ``Aria2Error`` covers a dead/unready RPC engine at start time; the poll
# path never passes an exception, so poll classification stays text-only.
_RETRYABLE_EXCEPTION_NAMES = {
    "ConnectError",
    "ConnectTimeout",
    "ReadTimeout",
    "WriteTimeout",
    "PoolTimeout",
    "TimeoutException",
    "NetworkError",
    "ReadError",
    "WriteError",
    "RemoteProtocolError",
    "Aria2Error",
}


def _exception_status_code(exc) -> int | None:
    status = getattr(exc, "status_code", None)
    if isinstance(status, int):
        return status
    code = getattr(getattr(exc, "response", None), "status_code", None)
    return code if isinstance(code, int) else None


def _classify_failure(message, error_code=None, exc=None, _depth: int = 0) -> bool:
    """Classification for start failures: text rules first (explicit
    non-retryable text/codes win), then the exception's status code,
    then its type (empty-message transport errors), then chained causes,
    finally the plain text classification."""
    lowered = str(message or "").lower()
    if _NON_RETRYABLE_CODES.search(lowered):
        return False
    if any(phrase in lowered for phrase in _NON_RETRYABLE_PHRASES):
        return False
    if exc is not None:
        if type(exc).__name__ == "Aria2Unavailable":
            return False  # missing binary is permanent, not transient
        status = _exception_status_code(exc)
        if status is not None:
            if status == 429 or status >= 500:
                return True
            if 400 <= status < 500:
                return False
        if isinstance(exc, (ConnectionError, TimeoutError)):
            return True
        if type(exc).__name__ in _RETRYABLE_EXCEPTION_NAMES:
            return True
        if _depth < 5:
            cause = exc.__cause__ if exc.__cause__ is not None else exc.__context__
            if cause is not None and cause is not exc:
                if _classify_failure(message, None, cause, _depth + 1):
                    return True
    return _classify_retryable(message, error_code)


def _start_failure_message(exc, prefix: str = "failed to start download") -> str:
    detail = str(exc).strip() or type(exc).__name__
    return f"{prefix}: {detail}"


def is_retryable_error(job) -> bool:
    """True when ``job``'s persisted failure looks transient and worth an
    automatic retry: timeout/connection/network/HTTP 429+5xx patterns in
    ``job.error`` (or an aria2 errorCode 2 if one is attached). 404/403,
    file-not-found, permission and no-space failures are NOT retryable.
    Accepts a DownloadJob, a dict with ``error``, or a raw error string.
    """
    if isinstance(job, str):
        return _classify_retryable(job)
    if isinstance(job, dict):
        return _classify_retryable(job.get("error"), job.get("error_code"))
    text = getattr(job, "error", None)
    code = getattr(job, "error_code", None)
    return _classify_retryable(text, code)


def _status_value(obj) -> str:
    return str(getattr(obj, "value", obj))


# Scheduler order (every dequeue/start site): priority DESC, created_at
# ASC, id ASC. ``queue_position`` on DownloadJobOut is the 1-based rank
# in this order among queued+paused jobs.
SCHEDULER_ORDER = (
    DownloadJob.priority.desc(),
    DownloadJob.created_at.asc(),
    DownloadJob.id.asc(),
)


def compute_queue_positions(session: Session) -> dict[int, int]:
    """Map job_id -> 1-based queue_position among queued+paused jobs in
    scheduler order. Single-pass ORDER BY query (no N+1)."""
    rows = (
        session.query(DownloadJob.id)
        .filter(
            DownloadJob.status.in_([DownloadJobStatus.QUEUED, DownloadJobStatus.PAUSED])
        )
        .order_by(*SCHEDULER_ORDER)
        .all()
    )
    return {row[0]: idx + 1 for idx, row in enumerate(rows)}


# --------------------------------------------------------------------- limits


@dataclass
class DownloadLimits:
    max_overall_download_limit_kbps: int = 0  # 0 = unlimited
    max_concurrent_downloads: int = 1
    connections_per_file: int = 8
    # Master queue switch (persisted in the same download-limits.json):
    # while true the scheduler starts NOTHING; queued jobs stay queued
    # and pause-all parks every active job.
    queue_paused: bool = False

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
            "queue_paused": bool(self.queue_paused),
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
            raw_paused = data.get("queue_paused", defaults.queue_paused)
            candidate = cls(
                max_overall_download_limit_kbps=int(
                    data.get(
                        "max_overall_download_limit_kbps",
                        defaults.max_overall_download_limit_kbps,
                    )
                ),
                max_concurrent_downloads=int(
                    data.get(
                        "max_concurrent_downloads", defaults.max_concurrent_downloads
                    )
                ),
                connections_per_file=int(
                    data.get("connections_per_file", defaults.connections_per_file)
                ),
                queue_paused=raw_paused
                if isinstance(raw_paused, bool)
                else defaults.queue_paused,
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
        now_fn=None,
        notify_fn=None,
        notify_timeout: float | None = None,
    ):
        self.settings = settings
        self.client = (
            client if client is not None else Aria2Client(settings.aria2c_path)
        )
        self._session_factory = session_factory or (lambda: open_session(settings))
        self._battery_reader = battery_reader or read_battery
        self._disk_usage_fn = disk_usage_fn
        # Injectable clock (tests monkeypatch it to drive retry_at
        # without real waits); defaults to aware UTC now.
        self._now_fn = now_fn
        # Download-complete notification seam: None -> app.notify async
        # dispatch (lazy import at completion time, off the event loop);
        # tests inject a recording sink. notify_timeout None -> the
        # notify module's default dispatch bound.
        self._notify_fn = notify_fn
        self._notify_timeout = notify_timeout
        self.poll_interval = poll_interval
        self.limits_path = (
            Path(limits_path) if limits_path else settings.download_limits_path
        )
        self._limits = self._load_limits()

        self._queue: asyncio.Queue[int] | None = None
        self._wake: asyncio.Event | None = None
        self._task: asyncio.Task | None = None
        self._poll_tasks: dict[int, asyncio.Task] = {}
        self._active: set[int] = set()
        self._deferred: set[int] = set()
        self._retry_waiting: set[int] = set()
        self._subscribers: set[asyncio.Queue] = set()
        self._subscriber_dropped: dict[asyncio.Queue, asyncio.Event] = {}
        self._stopping = False
        # Test seam (documented): incremented once per scheduler-loop
        # iteration so tests can prove the loop blocks instead of
        # busy-spinning in any parked state (future/due retry, full
        # concurrency, battery-deferred, queue_paused). Production
        # code never reads it.
        self._scheduler_iterations = 0

    # ------------------------------------------------------------- guardrail

    @staticmethod
    def assert_fits(
        size: int | None, library_path, *, disk_usage_fn=shutil.disk_usage
    ) -> int:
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

    def _now(self) -> datetime:
        raw = self._now_fn() if self._now_fn is not None else datetime.now(timezone.utc)
        normalized = _normalize_dt(raw)
        return normalized if normalized is not None else datetime.now(timezone.utc)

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
            updated.max_overall_download_limit_kbps = int(
                max_overall_download_limit_kbps
            )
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
        # Battery-deferred jobs alone are idle (nothing active or
        # running; aria2 is stopped while parked).
        queue_empty = self._queue is None or self._queue.empty()
        return queue_empty and not self._active

    def _reconcile_on_start(self) -> list[int]:
        """Demote DB-active jobs to queued (clear the dead gid,
        keep byte counters) and return queued+demoted ids in DB order.
        Jobs already tracked (in the internal queue, battery-deferred, or
        with a live poller) are skipped, so calling start() on a running
        worker only sweeps up orphans. A DB failure here must never
        prevent the worker from starting."""
        # Retry-waiting jobs are owned by the scheduler's timed retry
        # wait; the restart sweep must not double-enqueue them.
        skip_queued = set(self._deferred) | set(self._retry_waiting)
        if self._queue is not None:
            try:
                skip_queued.update(self._queue._queue)  # asyncio.Queue deque
            except Exception:  # noqa: BLE001 - duplicate entries are harmless
                pass
        skip_active = {
            job_id for job_id, task in self._poll_tasks.items() if not task.done()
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
                .order_by(*SCHEDULER_ORDER)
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
            positions = compute_queue_positions(session)
            return [
                download_job_to_out(j, queue_position=positions.get(j.id)).model_dump(
                    mode="json"
                )
                for j in jobs
            ]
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
        """Event set when ``queue`` is dropped for falling behind;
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
            [{field: job.get(field) for field in _SNAPSHOT_FIELDS} for job in snap],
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
        and only calls this when a job actually changed.
        A subscriber whose bounded queue is full is dropped.
        """
        if not self._subscribers:
            return
        try:
            snap = self.snapshot()
        except Exception:  # noqa: BLE001 - a dead DB must not kill the worker
            logger.warning("failed to build snapshot for broadcast", exc_info=True)
            return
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
            positions = compute_queue_positions(session)
            return download_job_to_out(job, queue_position=positions.get(job_id))
        finally:
            session.close()

    # ---------------------------------------------------------------- enqueue

    def _requeue_deferred(self) -> None:
        if not self._deferred or self._queue is None:
            return
        for job_id in sorted(self._deferred):
            self._queue.put_nowait(job_id)
        self._deferred.clear()

    def _promote_due_retries(self) -> None:
        """Move due auto-retries back onto the internal queue.

        DB-driven: the DB is the source of truth, so promotion
        works for every failure path — poll-status terminal failures,
        ``_fail_job``, start failures, and jobs seeded/left queued
        across a restart — regardless of whether the in-memory
        ``_retry_waiting`` set was ever populated. (``_apply_failure``
        also registers there at failure time as a fast path, and
        ``_try_start`` still parks already-enqueued future retries.)
        A job is promoted when its DB row is ``queued`` and either
        its ``retry_at`` is set and due, or its ``retry_at`` was
        cleared while it sat in ``_retry_waiting``. Jobs already on
        the internal queue or battery-deferred are never duplicated
        (a due retry parked by the battery guard stays deferred
        until the next job event re-checks it). Future-dated jobs
        stay parked; the scheduler's wait timeout (see
        ``_next_retry_timeout``) wakes us when the earliest one
        comes due — never busy polling.
        """
        if self._queue is None:
            return
        now = self._now()
        already_queued: set[int] = set()
        try:
            already_queued.update(self._queue._queue)  # asyncio.Queue deque
        except Exception:  # noqa: BLE001 - membership is an optimization
            pass
        waiting_snapshot = set(self._retry_waiting)
        retry_condition = DownloadJob.retry_at.isnot(None)
        if waiting_snapshot:
            retry_condition = or_(
                retry_condition,
                DownloadJob.id.in_(list(waiting_snapshot)),
            )
        due: list[int] = []
        try:
            session = self._open()
            try:
                rows = (
                    session.query(
                        DownloadJob.id, DownloadJob.status, DownloadJob.retry_at
                    )
                    .filter(
                        DownloadJob.status == DownloadJobStatus.QUEUED,
                        retry_condition,
                    )
                    .all()
                )
                waiting_status: dict[int, str] = {}
                if waiting_snapshot:
                    waiting_status = {
                        row[0]: _status_value(row[1])
                        for row in session.query(DownloadJob.id, DownloadJob.status)
                        .filter(DownloadJob.id.in_(list(waiting_snapshot)))
                        .all()
                    }
            finally:
                session.close()
        except Exception:  # noqa: BLE001 - a failed sweep retries next wake
            logger.debug("failed to promote due retries", exc_info=True)
            return
        # Drop stale parked ids: row gone, or no longer queued.
        for job_id in waiting_snapshot:
            if waiting_status.get(job_id) != "queued":
                self._retry_waiting.discard(job_id)
        for job_id, _status, retry_at in rows:
            retry_at = _normalize_dt(retry_at)
            if retry_at is not None and retry_at > now:
                continue  # not due yet; stays parked
            # Due now (or retry_at cleared while parked in the set).
            if job_id in self._deferred or job_id in already_queued:
                self._retry_waiting.discard(job_id)
                continue
            due.append(job_id)
        for job_id in due:
            self._retry_waiting.discard(job_id)
            already_queued.add(job_id)
            self._queue.put_nowait(job_id)

    def _next_retry_timeout(self) -> float | None:
        """Seconds until the earliest future retry_at among queued jobs,
        or None when nothing is awaiting a timed retry.

        When the earliest ``retry_at`` is already due this
        returns None, NEVER 0.0. Due jobs are promoted by the
        scheduler loop top (``_promote_due_retries``) on the current
        iteration; a 0-second ``wait_for`` timeout would instead
        expire instantly and busy-spin the loop whenever a due retry
        cannot start yet (full concurrency, battery-deferred,
        queue_paused) or was not yet enqueued. Blocking on the wake
        event is correct in those states: poll completion, resume,
        and the next job event all set it.
        """
        try:
            session = self._open()
            try:
                row = (
                    session.query(func.min(DownloadJob.retry_at))
                    .filter(
                        DownloadJob.status == DownloadJobStatus.QUEUED,
                        DownloadJob.retry_at.isnot(None),
                    )
                    .first()
                )
            finally:
                session.close()
        except Exception:  # noqa: BLE001 - unreadable DB: wait for events only
            logger.debug("failed to compute next retry wakeup", exc_info=True)
            return None
        earliest = _normalize_dt(row[0]) if row else None
        if earliest is None:
            return None
        remaining = (earliest - self._now()).total_seconds()
        if remaining <= 0:
            return None  # already due: promoted at loop top, never timed
        return remaining

    async def enqueue(self, job_ids) -> None:
        await self.start()
        self._ensure_primitives()
        assert self._queue is not None
        self._requeue_deferred()  # next job event: re-check battery-parked jobs
        self._promote_due_retries()  # any retries now due rejoin the queue
        for job_id in job_ids:
            self._queue.put_nowait(int(job_id))
        self._wake_up()
        self.broadcast()

    def schedule_job_ids_sync(self, job_ids) -> None:
        """Synchronous enqueue+broadcast for loop-thread callers that
        cannot await (the job-completion hook inside _apply_status).
        Primitives must already exist (worker started); job ids are
        put on the internal queue and the scheduler woken."""
        if not job_ids:
            return
        self._ensure_primitives()
        assert self._queue is not None
        self._requeue_deferred()
        self._promote_due_retries()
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
                raise InvalidJobState(
                    f"cannot pause a job in status {_status_value(job.status)}"
                )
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
        finally:
            session.close()
        self._deferred.discard(job_id)
        self._retry_waiting.discard(job_id)
        self._active.discard(job_id)
        out = self._job_out(job_id)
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
        finally:
            session.close()
        if status == "active":
            poll_task = self._poll_tasks.get(job_id)
            if poll_task is not None and not poll_task.done():
                return self._job_out(job_id)  # live poller: resume is idempotent
            # Orphaned active row (restart / dead poller) — demote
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
        # While the master queue is paused the fast path is skipped: the
        # job falls through to queued/enqueue and the scheduler gate keeps
        # it from starting until resume-all.
        # Concurrency gate: direct-unpause only when a slot is actually
        # free. Otherwise aria2 (whose max-concurrent-downloads mirrors
        # our limit) internally queues the unpaused gid ("waiting") while
        # the DB row says active — speed 0 forever, indistinguishable from
        # a dead Resume button. Falling through to queued lets scheduler
        # order decide the start; _try_start's live-gid safety net still
        # unpauses this same gid once a slot frees.
        if (
            gid
            and getattr(self.client, "running", False)
            and not self._battery_low_now()
            and not self._limits.queue_paused
            and len(self._active) < self._limits.max_concurrent_downloads
        ):
            try:
                await self.client.unpause(gid)
            except Exception:  # noqa: BLE001 - fall through to queued/addUri
                logger.warning(
                    "unpause of gid %s failed for job %s; falling back to fresh start",
                    gid,
                    job_id,
                    exc_info=True,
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
                            if (
                                episode is not None
                                and _status_value(episode.status) != "downloaded"
                            ):
                                episode.status = EpisodeStatus.DOWNLOADING
                        session.commit()
                finally:
                    session.close()
                out = self._job_out(job_id)
                if _status_value(out.status) == "active":
                    self._active.add(job_id)
                    if job_id not in self._poll_tasks:
                        self._poll_tasks[job_id] = asyncio.create_task(
                            self._poll_job(job_id)
                        )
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
                    if episode is not None and _status_value(episode.status) in (
                        "queued",
                        "downloading",
                    ):
                        episode.status = EpisodeStatus.AVAILABLE
                session.commit()
        finally:
            session.close()
        self._deferred.discard(job_id)
        self._retry_waiting.discard(job_id)
        self._active.discard(job_id)
        out = self._job_out(job_id)
        self.broadcast()
        return out

    # --------------------------------------------------------- queue controls

    def _set_queue_paused(self, paused: bool) -> None:
        self._limits = replace(self._limits, queue_paused=bool(paused))
        self._save_limits()

    async def pause_all(self) -> dict:
        """Master pause: persist queue_paused=true and pause every ACTIVE
        job (aria2 pauseAll when the client is running, else per-job
        pause). Queued jobs stay queued; the scheduler gate starts
        nothing while the flag is set. Idempotent."""
        self._set_queue_paused(True)
        session = self._open()
        try:
            active = [
                (job.id, job.aria2_gid)
                for job in session.query(DownloadJob)
                .filter_by(status=DownloadJobStatus.ACTIVE)
                .all()
            ]
        finally:
            session.close()
        if active and getattr(self.client, "running", False):
            rpc_done = False
            pause_all = getattr(self.client, "pause_all", None)
            if pause_all is not None:
                try:
                    await pause_all()
                    rpc_done = True
                except Exception:  # noqa: BLE001 - per-job fallback below
                    logger.debug(
                        "aria2 pauseAll failed; pausing per-job", exc_info=True
                    )
            if not rpc_done:
                for _job_id, gid in active:
                    if not gid:
                        continue
                    try:
                        await self.client.pause(gid)
                    except Exception:  # noqa: BLE001 - DB state below is authoritative
                        logger.debug(
                            "aria2 pause failed for job %s", _job_id, exc_info=True
                        )
        paused = 0
        session = self._open()
        try:
            for job_id, _gid in active:
                job = session.get(DownloadJob, job_id)
                if job is not None and _status_value(job.status) == "active":
                    job.status = DownloadJobStatus.PAUSED
                    job.download_speed_bps = 0
                    paused += 1
            if paused:
                session.commit()
        finally:
            session.close()
        for job_id, _gid in active:
            self._active.discard(job_id)
            self._deferred.discard(job_id)
        self._wake_up()
        self.broadcast()
        return {"queue_paused": True, "paused": paused}

    async def resume_all(self) -> dict:
        """Master resume: clear queue_paused and make every PAUSED job
        eligible through the scheduler (paused -> queued; actual starts
        still respect concurrency/battery via _try_start, whose live-gid
        safety net unpauses rather than re-addUri-ing). Jobs already
        queued behind the pause also become startable. Idempotent;
        ``resumed`` counts only the paused jobs transitioned."""
        self._set_queue_paused(False)
        session = self._open()
        try:
            jobs = (
                session.query(DownloadJob)
                .filter_by(status=DownloadJobStatus.PAUSED)
                .order_by(*SCHEDULER_ORDER)
                .all()
            )
            job_ids = [job.id for job in jobs]
            for job in jobs:
                job.status = DownloadJobStatus.QUEUED
                job.error = None
                job.download_speed_bps = 0
            if job_ids:
                session.commit()
        finally:
            session.close()
        # enqueue([]) also wakes the scheduler for previously queued jobs.
        await self.enqueue(job_ids)
        return {"queue_paused": False, "resumed": len(job_ids)}

    async def move_priority(self, job_id: int, direction: str) -> DownloadJobOut:
        """Swap a queued/paused job with its scheduler-order neighbour.

        Simplest robust scheme at personal scale: reorder the
        queued+paused list, then rewrite every priority to
        ``(n - i) * 10`` so ties/order are always unambiguous afterwards.
        At either end this is a no-op returning the unchanged job.
        """
        if direction not in ("up", "down"):
            raise InvalidJobState(f"unknown priority direction {direction!r}")
        session = self._open()
        try:
            job = session.get(DownloadJob, job_id)
            if job is None:
                raise JobNotFound(f"Download job {job_id} not found")
            status = _status_value(job.status)
            if status not in ("queued", "paused"):
                raise InvalidJobState(
                    f"cannot reorder a job in status {status}; only queued/paused jobs move"
                )
            ordered = (
                session.query(DownloadJob)
                .filter(
                    DownloadJob.status.in_(
                        [DownloadJobStatus.QUEUED, DownloadJobStatus.PAUSED]
                    )
                )
                .order_by(*SCHEDULER_ORDER)
                .all()
            )
            ids = [j.id for j in ordered]
            idx = ids.index(job_id)
            neighbor = idx - 1 if direction == "up" else idx + 1
            if 0 <= neighbor < len(ordered):
                ordered[idx], ordered[neighbor] = ordered[neighbor], ordered[idx]
                total = len(ordered)
                for i, ordered_job in enumerate(ordered):
                    ordered_job.priority = (total - i) * 10
                session.commit()
        finally:
            session.close()
        self._wake_up()
        out = self._job_out(job_id)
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
                raise InvalidJobState(
                    f"cannot retry a job in status {status}; use retry after error/cancel"
                )
            gid = job.aria2_gid
            episode_id = job.episode_id
        finally:
            session.close()
        if gid and getattr(self.client, "running", False):
            try:
                await self.client.remove(gid)
            except Exception:  # noqa: BLE001 - gid is cleared regardless
                logger.debug(
                    "aria2 remove of old gid failed for job %s", job_id, exc_info=True
                )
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
            # Manual retry starts the auto-retry budget fresh.
            job.attempts = 0
            job.retry_at = None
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
        self._retry_waiting.discard(job_id)
        await self.enqueue([job_id])
        return self._job_out(job_id)

    # --------------------------------------------------------------- scheduler

    def _pop_next_job_id(self) -> int | None:
        """Pop the highest-ranked queued id (priority DESC, created_at
        ASC, id ASC) from the internal queue, requeueing the rest.
        Unknown/deleted ids sort last and are discarded by _try_start."""
        assert self._queue is not None
        drained: list[int] = []
        while not self._queue.empty():
            try:
                drained.append(self._queue.get_nowait())
            except asyncio.QueueEmpty:
                break
        if not drained:
            return None
        unique = list(dict.fromkeys(drained))
        best: int | None = None
        try:
            session = self._open()
            try:
                rows = (
                    session.query(
                        DownloadJob.id, DownloadJob.priority, DownloadJob.created_at
                    )
                    .filter(DownloadJob.id.in_(unique))
                    .all()
                )
            finally:
                session.close()
            info = {row[0]: (row[1] or 0, row[2]) for row in rows}

            def _sort_key(job_id: int):
                priority, created_at = info.get(job_id, (0, None))
                return (-priority, created_at is None, created_at, job_id)

            known = [jid for jid in unique if jid in info]
            if known:
                best = min(known, key=_sort_key)
        except Exception:  # noqa: BLE001 - FIFO fallback if DB unreadable
            logger.debug("failed to rank queued jobs; using FIFO order", exc_info=True)
        if best is None:
            best = unique[0]
        for _ in drained:
            self._queue.task_done()
        for job_id in unique:
            if job_id != best:
                self._queue.put_nowait(job_id)
        return best

    async def _scheduler(self) -> None:
        self._ensure_primitives()
        assert self._queue is not None and self._wake is not None
        while not self._stopping:
            self._scheduler_iterations += 1
            self._wake.clear()
            self._promote_due_retries()
            while (
                not self._stopping
                and not self._limits.queue_paused
                and len(self._active) < self._limits.max_concurrent_downloads
                and not self._queue.empty()
            ):
                job_id = self._pop_next_job_id()
                if job_id is None:
                    break
                try:
                    started = await self._try_start(job_id)
                except Exception as exc:  # noqa: BLE001 - one bad job must not kill the scheduler
                    if (
                        asyncio.current_task() is not None
                        and asyncio.current_task().cancelling()
                    ):
                        raise
                    logger.warning("failed to start job %s", job_id, exc_info=True)
                    try:
                        self._fail_job(job_id, _start_failure_message(exc), exc=exc)
                    except Exception:  # noqa: BLE001
                        logger.warning(
                            "failed to mark job %s error", job_id, exc_info=True
                        )
                    started = False
                if started:
                    self._poll_tasks[job_id] = asyncio.create_task(
                        self._poll_job(job_id)
                    )
            if self._stopping:
                break
            await self._maybe_stop_when_idle()  # e.g. guardrail-only drains
            # Sleep until the next job event OR the earliest retry_at,
            # whichever comes first (timeout=None waits indefinitely).
            timeout = None if self._limits.queue_paused else self._next_retry_timeout()
            try:
                await asyncio.wait_for(self._wake.wait(), timeout=timeout)
            except TimeoutError:
                pass  # a retry came due; the loop top promotes it

    async def _maybe_stop_when_idle(self) -> None:
        if self._stopping or not self.is_idle:
            return
        if getattr(self.client, "running", False):
            try:
                await self.client.stop()
            except Exception:  # noqa: BLE001
                logger.warning("failed to stop aria2 when idle", exc_info=True)

    def _apply_failure(
        self,
        session: Session,
        job: DownloadJob,
        message: str,
        error_code=None,
        exc=None,
    ) -> None:
        """Terminal-failure bookkeeping shared by the poll/status and
        start-failure paths: transient failures (see
        :func:`is_retryable_error`) with attempts left are rescheduled
        as queued with ``retry_at = now + backoff[attempts]`` (attempts
        pre-increment) and the gid cleared; anything else is a terminal
        error. The episode returns to available either way; the caller
        commits."""
        job.error = message
        job.download_speed_bps = 0
        attempts = int(getattr(job, "attempts", 0) or 0)
        retryable = (
            _classify_failure(message, error_code, exc)
            if exc is not None
            else _classify_retryable(message, error_code)
        )
        if attempts < MAX_RETRY_ATTEMPTS and retryable:
            job.attempts = attempts + 1
            job.retry_at = self._now() + timedelta(
                seconds=RETRY_BACKOFF_SECONDS[attempts]
            )
            job.status = DownloadJobStatus.QUEUED
            job.aria2_gid = None
            # Register at failure time: the normal failure
            # paths never re-enqueue the job, so without this the
            # parked set stayed empty and promotion depended on a
            # later enqueue() rescue. The caller commits; DB-driven
            # _promote_due_retries is authoritative regardless, so a
            # lost registration (e.g. restart) still promotes.
            if job.id is not None:
                self._retry_waiting.add(job.id)
        else:
            job.status = DownloadJobStatus.ERROR
            job.retry_at = None
            if job.id is not None:
                self._retry_waiting.discard(job.id)
        self._episode_available(session, job)

    def _fail_job(self, job_id: int, message: str, exc=None) -> None:
        session = self._open()
        try:
            job = session.get(DownloadJob, job_id)
            if job is None:
                return
            self._apply_failure(session, job, message, exc=exc)
            session.commit()
        finally:
            session.close()
        self._wake_up()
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
            if self._limits.queue_paused:
                # Master pause landed between scheduler pop and start:
                # put the job back for the post-resume scheduler pass.
                self._ensure_primitives()
                assert self._queue is not None
                self._queue.put_nowait(job_id)
                return False
            episode = session.get(Episode, job.episode_id) if job.episode_id else None
            url = job.url
            dest_path = job.dest_path
            needed = episode.size_bytes if episode is not None else job.total_bytes
            episode_id = job.episode_id
            existing_gid = job.aria2_gid
            retry_at = _normalize_dt(getattr(job, "retry_at", None))
        finally:
            session.close()

        # Auto-retry gate: skip until retry_at; the scheduler parks the
        # job and its wait timeout wakes at the due time (no polling).
        if retry_at is not None and retry_at > self._now():
            self._retry_waiting.add(job_id)
            return False
        # Due (or no retry pending): this start attempt owns the job now.
        self._retry_waiting.discard(job_id)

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
            self._fail_job(job_id, str(exc), exc=exc)
            await self._maybe_stop_when_idle()
            return False
        except Exception as exc:  # noqa: BLE001
            self._fail_job(
                job_id,
                _start_failure_message(exc, "failed to start download engine"),
                exc=exc,
            )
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
                        existing_gid,
                        job_id,
                        exc_info=True,
                    )
            if gid is None:
                gid = await self.client.add_uri(
                    url,
                    dest.parent,
                    dest.name,
                    extra_options={
                        "max-connection-per-server": str(
                            self._limits.connections_per_file
                        )
                    },
                )
        except Exception as exc:  # noqa: BLE001
            self._fail_job(job_id, _start_failure_message(exc), exc=exc)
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
            job.retry_at = None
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
                    # Compare the projected snapshot before/after this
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
                    # A per-poll failure (transient DB/RPC/apply
                    # error) must not wedge the job in active with no
                    # poller. Retry next tick; only after repeated
                    # consecutive failures fail the JOB to a retryable
                    # error state.
                    failures += 1
                    logger.warning(
                        "poll failed for job %s (attempt %s/%s): %s",
                        job_id,
                        failures,
                        _POLL_FAILURE_LIMIT,
                        exc,
                        exc_info=True,
                    )
                    if failures >= _POLL_FAILURE_LIMIT:
                        try:
                            self._fail_job(job_id, f"download polling failed: {exc}")
                        except Exception:  # noqa: BLE001 - DB may be the
                            # very thing failing; keep polling so a
                            # recovered DB can still fail/complete it.
                            logger.warning(
                                "failed to mark job %s error after poll failures",
                                job_id,
                                exc_info=True,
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
            completed_title_id = None
            completed_notify: tuple[str | None, str | None] | None = None
            # "waiting" = aria2-internal queueing (its slot count full).
            # Unreachable via our starts now: the scheduler admits at most
            # max_concurrent_downloads and aria2's limit mirrors ours
            # (_apply_limits_live), and resume's fast-path unpause is
            # gated on a free slot. If it ever appears (e.g. a failed live
            # limit apply left aria2's limit lower), keeping the DB row
            # active with aria2's counters (speed 0 while waiting) is
            # correct: aria2 promotes waiting->active itself when a slot
            # frees, whereas demoting to queued here would double-start.
            if aria_status in ("active", "waiting", "error", ""):
                job.bytes_downloaded = int(st.get("completed") or 0)
                if st.get("total") is not None:
                    job.total_bytes = int(st["total"])
                job.download_speed_bps = int(st.get("downloadSpeed") or 0)
                if aria_status == "error":
                    # _apply_status persists only the message string on
                    # the job; the transient aria2 errorCode (when the
                    # client fetched one) informs this one classification.
                    self._apply_failure(
                        session,
                        job,
                        st.get("error") or "download failed",
                        st.get("error_code"),
                    )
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
                # MINOR: a completed job must not leak a stale
                # "Retry n/3" label via the API (retry_at is already
                # cleared at start; clear attempts with it here).
                job.attempts = 0
                job.retry_at = None
                episode_code = None
                if job.episode_id:
                    episode = session.get(Episode, job.episode_id)
                    if episode is not None:
                        episode.status = EpisodeStatus.DOWNLOADED
                        from app.schemas import episode_code_from

                        episode_code = episode_code_from(
                            episode.season_number, episode.number
                        )
                completed_title_id = job.title_id
                title_obj = session.get(Title, job.title_id)
                completed_notify = (
                    title_obj.name if title_obj is not None else None,
                    episode_code,
                )
                terminal = True
            elif aria_status == "removed":
                self._apply_failure(session, job, "download removed")
                terminal = True
            else:  # unknown aria2 state: keep polling with fresh numbers
                job.bytes_downloaded = int(st.get("completed") or 0)
                if st.get("total") is not None:
                    job.total_bytes = int(st["total"])
                job.download_speed_bps = int(st.get("downloadSpeed") or 0)
            session.commit()
            if completed_title_id is not None:
                # Keep-next-ready completion hook (best-effort: never
                # fail the poll/completion). Lazy import avoids the
                # auto_next <-> worker module cycle.
                try:
                    from app.downloads.auto_next import maybe_enqueue_next_episode

                    hook_session = self._open()
                    try:
                        hook_title = hook_session.get(Title, completed_title_id)
                        new_job_id = (
                            maybe_enqueue_next_episode(
                                hook_session,
                                hook_title,
                                worker=self,
                                settings=self.settings,
                            )
                            if hook_title is not None
                            else None
                        )
                    finally:
                        hook_session.close()
                    if new_job_id is not None:
                        self.schedule_job_ids_sync([new_job_id])
                except Exception:  # noqa: BLE001 - hook failures are logged only
                    logger.warning(
                        "auto-next enqueue after completion failed for title %s",
                        completed_title_id,
                        exc_info=True,
                    )
            if completed_notify is not None:
                # Fires exactly once per job: this branch is reachable only
                # on the active -> complete transition (the status guard
                # above returns terminal for any later poll). Dispatch is
                # scheduled off the event loop (bounded, fire-and-forget):
                # this method runs on the loop thread via the poll loop,
                # so the blocking backend call must never run inline here.
                try:
                    from app.notify import (
                        DISPATCH_TIMEOUT_SECONDS,
                        schedule_download_complete,
                    )

                    schedule_download_complete(
                        completed_notify[0],
                        completed_notify[1],
                        notify_fn=self._notify_fn,
                        timeout=(
                            self._notify_timeout
                            if self._notify_timeout is not None
                            else DISPATCH_TIMEOUT_SECONDS
                        ),
                    )
                except Exception:  # noqa: BLE001 - notify failures are logged only
                    logger.warning(
                        "download-complete notification failed for title %s",
                        completed_title_id,
                        exc_info=True,
                    )
            return terminal
        finally:
            session.close()

    @staticmethod
    def _episode_available(session: Session, job: DownloadJob) -> None:
        if job.episode_id:
            episode = session.get(Episode, job.episode_id)
            if episode is not None and _status_value(episode.status) != "downloaded":
                episode.status = EpisodeStatus.AVAILABLE
