"""Best-effort desktop notifications for download completion.

Dispatch is by platform: Windows uses plyer (imported lazily inside the
Windows branch so a headless Linux server never touches plyer backends),
Linux shells out to ``notify-send``, everything else is a no-op. Setting
``CIRCLEFLIX_NOTIFICATIONS`` to ``0``/``false``/``no``/``off`` disables all
dispatch. This module never raises into callers: the worker completion hook
logs and moves on no matter what the desktop/notification stack does.

The synchronous ``notify_download_complete`` must never run on the event
loop thread (a wedged notification daemon would stall the loop for the
whole backend timeout). Production dispatch goes through
``schedule_download_complete`` instead: the blocking backend call runs via
``asyncio.to_thread`` bounded by ``asyncio.wait_for`` and the result is
fire-and-forget. A timeout discards the awaited result (the worker thread
itself cannot be killed and finishes in the background); failures are
logged, never propagated.
"""

import asyncio
import logging
import os
import subprocess
import sys
import threading
from collections.abc import Callable, Mapping

logger = logging.getLogger(__name__)

# Bound on one notification dispatch attempt (both platform backends).
DISPATCH_TIMEOUT_SECONDS = 5.0

APP_NAME = "CircleFlix"
TITLE = "Download complete"
_DISABLED_VALUES = {"0", "false", "no", "off"}


def notifications_enabled(env: Mapping[str, str] | None = None) -> bool:
    env_map = os.environ if env is None else env
    return (
        env_map.get("CIRCLEFLIX_NOTIFICATIONS", "").strip().lower()
        not in _DISABLED_VALUES
    )


def completion_message(title_name: str | None, episode_code: str | None) -> str:
    parts = [str(p).strip() for p in (title_name, episode_code) if p and str(p).strip()]
    return " ".join(parts) if parts else "Download complete"


def _notify_windows(message: str, *, plyer_notify: Callable | None) -> bool:
    if plyer_notify is not None:
        plyer_notify(title=TITLE, message=message, app_name=APP_NAME, timeout=10)
        return True
    from plyer import notification

    notify = notification.notify
    assert notify is not None  # plyer facade always provides notify on win32
    notify(title=TITLE, message=message, app_name=APP_NAME, timeout=10)
    return True


def _default_run(argv: list[str], *, timeout: float):
    return subprocess.run(argv, timeout=timeout, check=False, capture_output=True)


def _notify_linux(message: str, *, run_fn: Callable | None) -> bool:
    run = run_fn if run_fn is not None else _default_run
    result = run(["notify-send", "-a", APP_NAME, TITLE, message], timeout=5)
    return getattr(result, "returncode", 0) == 0


def notify_download_complete(
    title_name: str | None,
    episode_code: str | None,
    *,
    platform_name: str | None = None,
    env: Mapping[str, str] | None = None,
    plyer_notify: Callable | None = None,
    run_fn: Callable | None = None,
) -> bool:
    """Notify that one download finished. Returns True when a notification
    was dispatched without error; False when disabled, unsupported, or the
    platform backend failed. Never raises."""
    try:
        if not notifications_enabled(env):
            return False
        plat = (platform_name or sys.platform).lower()
        message = completion_message(title_name, episode_code)
        if plat.startswith("win"):
            return _notify_windows(message, plyer_notify=plyer_notify)
        if plat.startswith("linux"):
            return _notify_linux(message, run_fn=run_fn)
        return False
    except Exception:  # noqa: BLE001 - notifications must never break downloads
        logger.warning("download-complete notification failed", exc_info=True)
        return False


async def _dispatch_bounded(
    target: Callable[[str | None, str | None], object],
    title_name: str | None,
    episode_code: str | None,
    *,
    timeout: float,
) -> bool:
    """Run the blocking sync target off-loop, bounded by ``timeout``.

    Returns the target's truthy result. A timeout logs a warning and
    returns False (the underlying thread is left to finish on its own —
    threads cannot be cancelled, but nothing awaits it). Any other target
    exception is logged and converted to False."""
    try:
        result = await asyncio.wait_for(
            asyncio.to_thread(target, title_name, episode_code),
            timeout=timeout,
        )
    except TimeoutError:
        logger.warning("download-complete notification timed out after %.1fs", timeout)
        return False
    except Exception:  # noqa: BLE001 - dispatch failures are logged only
        logger.warning("download-complete notification failed", exc_info=True)
        return False
    return bool(result)


def _log_task_failure(task: asyncio.Task) -> None:
    if task.cancelled():
        return
    exception = task.exception()
    if exception is not None:
        logger.warning("download-complete notification task failed: %r", exception)


def _run_thread_dispatch(
    target: Callable[[str | None, str | None], object],
    title_name: str | None,
    episode_code: str | None,
    *,
    timeout: float,
) -> None:
    """No-running-loop fallback (sync callers/tests): same bounded
    dispatch on a daemon thread so the caller never blocks."""
    try:
        asyncio.run(
            _dispatch_bounded(target, title_name, episode_code, timeout=timeout)
        )
    except Exception:  # noqa: BLE001 - dispatch failures are logged only
        logger.warning("download-complete notification failed", exc_info=True)


def schedule_download_complete(
    title_name: str | None,
    episode_code: str | None,
    *,
    notify_fn: Callable[[str | None, str | None], object] | None = None,
    timeout: float = DISPATCH_TIMEOUT_SECONDS,
) -> asyncio.Task | threading.Thread | None:
    """Schedule one completion notification without blocking the caller.

    With a running event loop this creates a fire-and-forget task
    (``asyncio.to_thread`` + ``asyncio.wait_for``, failures logged by a
    done-callback); without one it falls back to a daemon thread running
    the same bounded dispatch. When dispatch would go through the real
    platform backend (no injected ``notify_fn``) and notifications are
    disabled via env, no task/thread is scheduled at all and None is
    returned. An injected ``notify_fn`` is the caller's explicit sink
    and is always scheduled. Never raises."""
    try:
        if notify_fn is None and not notifications_enabled():
            return None
        target: Callable[[str | None, str | None], object] = (
            notify_fn if notify_fn is not None else notify_download_complete
        )
        try:
            loop = asyncio.get_running_loop()
        except RuntimeError:
            thread = threading.Thread(
                target=_run_thread_dispatch,
                args=(target, title_name, episode_code),
                kwargs={"timeout": timeout},
                daemon=True,
            )
            thread.start()
            return thread
        task = loop.create_task(
            _dispatch_bounded(target, title_name, episode_code, timeout=timeout)
        )
        task.add_done_callback(_log_task_failure)
        return task
    except Exception:  # noqa: BLE001 - scheduling must never break the worker
        logger.warning(
            "failed to schedule download-complete notification", exc_info=True
        )
        return None
