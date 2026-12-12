"""Best-effort desktop notifications for download completion.

Dispatch is by platform: Windows uses plyer (imported lazily inside the
Windows branch so a headless Linux server never touches plyer backends),
Linux shells out to ``notify-send``, everything else is a no-op. Setting
``CIRCLEFLIX_NOTIFICATIONS`` to ``0``/``false``/``no``/``off`` disables all
dispatch. This module never raises into callers: the worker completion hook
logs and moves on no matter what the desktop/notification stack does.
"""

import logging
import os
import subprocess
import sys
from collections.abc import Callable, Mapping

logger = logging.getLogger(__name__)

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
