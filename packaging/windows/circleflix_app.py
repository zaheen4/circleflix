"""CircleFlix frozen shell: server + tray in one process, single instance.

Entry point for the PyInstaller build. Also runnable unfrozen
(`python packaging/windows/circleflix_app.py`) for tests and smokes.

Modes:
- default: server + tray icon, open the browser once health-ready.
- ``--background``: server + tray, no browser (autostart).
- ``--console``: foreground server, no tray, logs to stdout + file,
  no browser open (support/debug mode, mirroring ``app.main:serve``).

Single instance: before binding, the loopback health endpoint is probed.
A CircleFlix answer means one is already running: open the browser
(unless ``--background``) and exit 0. A foreign answer means the port is
taken by another app: friendly stderr+log message, exit nonzero.
Connection-refused means the port is free: start normally.

Restart (tray menu) relaunches a fresh process instead of restarting
in-process: uvicorn's event loop, the tray icon, and signal handlers
cannot be torn down and rebuilt reliably inside one process, and the
startup `Settings` singleton/worker state would go stale. The old
process stops its server first (releasing the port) and only then
spawns the replacement, so the new process's single-instance probe
cannot mistake the dying instance for a live one.

Tray icon asset: if ``circleflix.ico`` sits beside
this file it is used as-is; otherwise a placeholder icon is drawn at
runtime with PIL (dark rounded square, white play triangle).
"""

from __future__ import annotations

import asyncio
import json
import logging
import os
import signal
import socket
import subprocess
import sys
import threading
import time
import urllib.error
import urllib.request
import webbrowser
from dataclasses import dataclass, field
from pathlib import Path
from typing import Any, Callable

import uvicorn

logger = logging.getLogger("circleflix_app")


def _tray_icon_candidates() -> list[Path]:
    """Packaged icon locations, in preference order: bundle ``assets/``
    (PyInstaller datas), beside this file (legacy), repo assets (dev),
    exe-dir assets (portable layouts)."""
    candidates: list[Path] = []
    meipass = getattr(sys, "_MEIPASS", None)
    if meipass:
        candidates.append(Path(meipass) / "assets" / "circleflix.png")
    here = Path(__file__).resolve()
    candidates.append(here.parent / "circleflix.ico")
    candidates.append(here.parents[1] / "assets" / "circleflix.png")
    candidates.append(here.parents[1] / "assets" / "circleflix.ico")
    candidates.append(
        Path(sys.executable).resolve().parent / "assets" / "circleflix.png"
    )
    return candidates


TRAY_ICON_ASSET = Path(__file__).resolve().with_name("circleflix.ico")
HEALTH_READY_TIMEOUT_SECONDS = 10.0
HEALTH_POLL_INTERVAL_SECONDS = 0.1
SERVER_JOIN_TIMEOUT_SECONDS = 10.0
LOG_MAX_BYTES = 1_000_000
LOG_BACKUP_COUNT = 3

MODE_DEFAULT = "default"
MODE_BACKGROUND = "background"
MODE_CONSOLE = "console"


# --------------------------------------------------------------------- modes


def resolve_mode(argv: list[str]) -> str:
    """Console beats background when both flags appear; default otherwise."""
    if "--console" in argv:
        return MODE_CONSOLE
    if "--background" in argv:
        return MODE_BACKGROUND
    return MODE_DEFAULT


def apply_lan_flag(argv: list[str]) -> None:
    """Mirror ``app.main.serve``/run.sh: ``--lan`` flips the env var before
    any Settings construction so bind resolution sees it."""
    if "--lan" in argv:
        os.environ["CIRCLEFLIX_LAN"] = "1"


# ------------------------------------------------------------------- logging


def log_file_path(settings: Any) -> Path:
    return Path(settings.state_dir) / "logs" / "circleflix.log"


def setup_logging(settings: Any, *, console: bool = False) -> Path:
    """Attach the rotating state-dir log file (and stdout in console mode)
    to the root logger. Idempotent per path: re-calling with the same
    settings reuses handlers instead of stacking duplicates."""
    from logging.handlers import RotatingFileHandler

    path = log_file_path(settings)
    path.parent.mkdir(parents=True, exist_ok=True)
    root = logging.getLogger()
    root.setLevel(logging.INFO)
    formatter = logging.Formatter("%(asctime)s %(levelname)s %(name)s: %(message)s")

    file_handlers = [
        h for h in root.handlers if getattr(h, "_circleflix_log_path", None)
    ]
    keep_file = None
    for handler in file_handlers:
        if getattr(handler, "_circleflix_log_path") == path and keep_file is None:
            keep_file = handler
        else:
            root.removeHandler(handler)
            handler.close()
    if keep_file is None:
        keep_file = RotatingFileHandler(
            path,
            maxBytes=LOG_MAX_BYTES,
            backupCount=LOG_BACKUP_COUNT,
            encoding="utf-8",
        )
        keep_file._circleflix_log_path = path  # type: ignore[attr-defined]
        keep_file.setFormatter(formatter)
        root.addHandler(keep_file)

    console_handlers = [
        h for h in root.handlers if getattr(h, "_circleflix_console", False)
    ]
    if console:
        if not console_handlers:
            stream_handler = logging.StreamHandler(sys.stdout)
            stream_handler._circleflix_console = True  # type: ignore[attr-defined]
            stream_handler.setFormatter(formatter)
            root.addHandler(stream_handler)
    else:
        for handler in console_handlers:
            root.removeHandler(handler)
            handler.close()
    return path


# -------------------------------------------------------------- health probe

PROBE_CIRCLEFLIX = "circleflix"
PROBE_BUSY = "busy"
PROBE_FREE = "free"


def _can_bind(port: int) -> bool:
    """True when 127.0.0.1:port can be bound right now (bind succeeds).

    Bind, not connect, is the free-port test: connect-based refusal
    detection is platform-dependent — on windows-latest CI, SYNs to a
    closed loopback port are dropped (no RST; select times out with
    SO_ERROR=0), so no connect pattern can distinguish free from
    filtered there. Bind success is definitive and immediate on every
    platform. SO_REUSEADDR lets the test succeed over a just-closed
    listener's TIME_WAIT, matching what uvicorn's own bind accepts —
    but only off Windows: there, SO_REUSEADDR permits binding a port
    that already has an active listener, so the probe would report a
    running server's port as free. On Windows the test therefore uses
    a plain bind, whose failure exactly predicts the server's own
    bind failure there (and, in TIME_WAIT, the probe reports busy
    until TIME_WAIT clears, exactly when the server's bind would fail
    equally). The tiny TOCTOU window before the server binds is acceptable:
    uvicorn's bind remains the final arbiter, and when something is
    already listening the bind fails and the caller classifies via
    HTTP (already-running CircleFlix is detected there, never here).
    """
    try:
        with socket.socket(socket.AF_INET, socket.SOCK_STREAM) as sock:
            if os.name != "nt":
                sock.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
            sock.bind(("127.0.0.1", port))
            return True
    except OSError:
        return False


def default_health_probe(
    port: int, *, timeout: float = 1.0, opener: Callable | None = None
) -> str:
    """Classify what answers on the loopback health port.

    ``circleflix``: JSON health payload for this port. ``busy``: anything
    else answering (HTTP or a timeout — never assume free). ``free``:
    the port can be bound right now.

    Production path (``opener=None``) bind-tests first (see
    ``_can_bind``): urllib honors environment proxies and wraps
    loopback failures differently per platform, and connect-based
    refusal detection proved unreliable on Windows CI (closed-port
    SYNs dropped, no RST). Bind success is free immediately, without
    consulting HTTP. When the bind fails, something may be listening:
    HTTP classification runs over a proxy-free opener so proxy env can
    never hijack the loopback health request — a CircleFlix health
    payload still wins for the already-running case, anything else is
    busy. `wait_until_ready` polling is unaffected semantically: while
    the server is not yet listening the bind succeeds (free = not
    ready, keep polling, now without connect timeouts); once it
    listens the bind fails and HTTP decides. An injected ``opener``
    keeps the legacy HTTP-only classification (test seam).

    A privileged port (<1024 as non-root) fails the bind with
    PermissionError and falls through to HTTP → busy (conservative).
    An IPv6-only listener elsewhere does not affect this verdict:
    uvicorn binds 127.0.0.1 explicitly, so IPv4 bindability is the
    operative question.
    """
    if opener is None:
        if _can_bind(port):
            return PROBE_FREE
        open_fn = urllib.request.build_opener(urllib.request.ProxyHandler({})).open
    else:
        open_fn = opener
    url = f"http://127.0.0.1:{port}/api/health"
    try:
        with open_fn(url, timeout=timeout) as response:
            payload = json.loads(response.read().decode("utf-8", "replace"))
    except urllib.error.HTTPError:
        return PROBE_BUSY
    except urllib.error.URLError as exc:
        if isinstance(exc.reason, ConnectionRefusedError):
            return PROBE_FREE
        return PROBE_BUSY
    except (TimeoutError, OSError):
        return PROBE_BUSY
    if (
        isinstance(payload, dict)
        and payload.get("status") == "ok"
        and payload.get("port") == port
    ):
        return PROBE_CIRCLEFLIX
    return PROBE_BUSY


def wait_until_ready(
    port: int,
    *,
    probe_fn: Callable[[int], str] = default_health_probe,
    timeout: float = HEALTH_READY_TIMEOUT_SECONDS,
    interval: float = HEALTH_POLL_INTERVAL_SECONDS,
    sleep: Callable[[float], None] = time.sleep,
    clock: Callable[[], float] = time.monotonic,
) -> bool:
    deadline = clock() + timeout
    while True:
        if probe_fn(port) == PROBE_CIRCLEFLIX:
            return True
        if clock() >= deadline:
            return False
        sleep(interval)


# -------------------------------------------------------------- open helpers


def _default_popen(argv: list[str]):
    return subprocess.Popen(argv)


def _default_spawn(argv: list[str]):
    return subprocess.Popen(argv)


def open_with_default(
    target: str | Path,
    *,
    platform_name: str | None = None,
    spawn_fn: Callable[[list[str]], Any] | None = None,
    startfile_fn: Callable[[str], Any] | None = None,
) -> bool:
    """Open a file/URL with the OS default handler. Guarded: False on any
    failure, never raises."""
    plat = (platform_name or sys.platform).lower()
    try:
        if plat.startswith("win"):
            starter = startfile_fn or getattr(os, "startfile", None)
            if starter is None:
                return False
            starter(str(target))
            return True
        opener = "open" if plat.startswith("darwin") else "xdg-open"
        (spawn_fn or _default_spawn)([opener, str(target)])
        return True
    except Exception:  # noqa: BLE001 - best-effort desktop integration
        logger.warning(
            "failed to open %s with the default handler", target, exc_info=True
        )
        return False


def open_library_folder(
    path: str | Path,
    *,
    platform_name: str | None = None,
    spawn_fn: Callable[[list[str]], Any] | None = None,
) -> bool:
    """Open the library folder in the OS file manager. Guarded."""
    plat = (platform_name or sys.platform).lower()
    try:
        spawn = spawn_fn or _default_spawn
        if plat.startswith("win"):
            spawn(["explorer.exe", str(path)])
        elif plat.startswith("darwin"):
            spawn(["open", str(path)])
        elif plat.startswith("linux"):
            spawn(["xdg-open", str(path)])
        else:
            return False
        return True
    except Exception:  # noqa: BLE001 - best-effort desktop integration
        logger.warning("failed to open library folder %s", path, exc_info=True)
        return False


# ------------------------------------------------------------------- updates


def _notify_icon(icon: Any, message: str) -> None:
    notify = getattr(icon, "notify", None)
    if callable(notify):
        try:
            notify(message, "CircleFlix")
        except Exception:  # noqa: BLE001 - tray notify is best-effort
            logger.debug("tray notify failed", exc_info=True)


def check_for_updates(
    icon: Any,
    settings: Any,
    *,
    perform_check_fn: Callable | None = None,
) -> str:
    """Run one manual update check, notify via the tray icon, log the
    outcome, and return the message. Never raises."""
    try:
        if perform_check_fn is not None:
            payload = perform_check_fn(settings)
        else:
            from app.update_check import perform_check

            payload = asyncio.run(perform_check(settings))
    except Exception:  # noqa: BLE001 - menu action must never crash the tray
        logger.warning("manual update check failed", exc_info=True)
        payload = {"error": "update check failed"}
    error = payload.get("error") if isinstance(payload, dict) else None
    if error:
        message = f"Update check failed: {error}"
    elif isinstance(payload, dict) and payload.get("update_available"):
        message = f"CircleFlix {payload.get('latest_version')} is available"
    else:
        message = "CircleFlix is up to date"
    logger.info("update check: %s", message)
    _notify_icon(icon, message)
    return message


# -------------------------------------------------------------------- restart


def relaunch_argv(
    argv: list[str],
    *,
    frozen: bool | None = None,
    executable: str | None = None,
    script_path: str | None = None,
) -> list[str]:
    """Argv for the replacement process: same user args, forced background.

    Frozen: the exe itself. Unfrozen: ``<python> <this file>``.
    """
    is_frozen = getattr(sys, "frozen", False) if frozen is None else frozen
    rest = [a for a in argv if a not in ("--background", "--console")]
    exe = executable or sys.executable
    if is_frozen:
        return [exe, "--background", *rest]
    script = script_path or str(Path(__file__).resolve())
    return [exe, script, "--background", *rest]


def default_relaunch(argv: list[str], *, popen_fn: Callable | None = None) -> Any:
    return (popen_fn or _default_popen)(relaunch_argv(argv))


# ----------------------------------------------------------------- coordinator


class ShutdownCoordinator:
    """Owns the shutdown event, the uvicorn server handle, and the tray
    icon reference so signal handlers and tray callbacks (other threads)
    can stop everything from anywhere."""

    def __init__(self) -> None:
        self.event = threading.Event()
        self.server: Any = None
        self.server_thread: threading.Thread | None = None
        self.icon: Any = None

    def request_server_stop(self) -> None:
        if self.server is not None:
            try:
                self.server.should_exit = True
            except Exception:  # noqa: BLE001 - shutdown must not raise
                logger.debug("setting server should_exit failed", exc_info=True)

    def join_server(self, timeout: float = SERVER_JOIN_TIMEOUT_SECONDS) -> bool:
        thread = self.server_thread
        if thread is None or thread is threading.current_thread():
            return True
        thread.join(timeout=timeout)
        return not thread.is_alive()

    def request_shutdown(self) -> None:
        self.event.set()
        self.request_server_stop()
        icon = self.icon
        if icon is not None:
            try:
                icon.stop()
            except Exception:  # noqa: BLE001 - shutdown must not raise
                logger.debug("tray icon stop failed", exc_info=True)

    def wait(self) -> None:
        try:
            self.event.wait()
        except KeyboardInterrupt:
            self.request_shutdown()


def _signal_handler(signum: int, frame: Any, coordinator: ShutdownCoordinator) -> None:
    logger.info("received signal %s; shutting down", signum)
    coordinator.request_shutdown()


def install_signal_handlers(coordinator: ShutdownCoordinator) -> dict[int, Any]:
    """Install SIGINT/SIGTERM handlers (main thread only). Returns the
    previous handlers so the caller can restore them."""
    previous: dict[int, Any] = {}
    if threading.current_thread() is not threading.main_thread():
        return previous
    for signum in (signal.SIGINT, signal.SIGTERM):
        try:
            previous[signum] = signal.signal(
                signum, lambda s, f: _signal_handler(s, f, coordinator)
            )
        except (ValueError, OSError):
            logger.debug(
                "could not install handler for signal %s", signum, exc_info=True
            )
    return previous


def restore_signal_handlers(previous: dict[int, Any]) -> None:
    if threading.current_thread() is not threading.main_thread():
        return
    for signum, handler in previous.items():
        try:
            signal.signal(signum, handler)
        except (ValueError, OSError):
            pass


# ------------------------------------------------------------------------ tray


def make_tray_image(asset_path: Path | None = None):
    """The packaged ``assets/circleflix.png`` wins when present;
    otherwise draw the placeholder (dark rounded square, white play
    triangle) at runtime."""
    from PIL import Image, ImageDraw

    if asset_path is not None:
        candidates = [asset_path]
    else:
        candidates = _tray_icon_candidates()
    for asset in candidates:
        if asset.is_file():
            with Image.open(asset) as opened:
                return opened.convert("RGBA").copy()
    image = Image.new("RGBA", (64, 64), (0, 0, 0, 0))
    draw = ImageDraw.Draw(image)
    draw.rounded_rectangle([4, 4, 60, 60], radius=14, fill=(24, 24, 38, 255))
    draw.polygon([(26, 20), (26, 44), (46, 32)], fill=(255, 255, 255, 255))
    return image


@dataclass
class TrayController:
    settings: Any
    url: str
    log_path: Path
    coordinator: ShutdownCoordinator
    argv: list[str] = field(default_factory=list)
    browser_open_fn: Callable[[str], Any] = webbrowser.open
    spawn_fn: Callable[[list[str]], Any] = _default_spawn
    relaunch_fn: Callable[[], Any] | None = None
    thread_starter: Callable[..., Any] = threading.Thread
    check_fn: Callable | None = None
    icon: Any = None

    # -- menu actions (pystray passes (icon, item); both optional here) --

    def open_app(self, icon: Any = None, item: Any = None) -> None:
        try:
            self.browser_open_fn(self.url)
        except Exception:  # noqa: BLE001 - tray actions never crash the tray
            logger.warning("browser open failed", exc_info=True)

    def open_library(self, icon: Any = None, item: Any = None) -> None:
        open_library_folder(self.settings.library_path, spawn_fn=self.spawn_fn)

    def view_log(self, icon: Any = None, item: Any = None) -> None:
        open_with_default(self.log_path, spawn_fn=self.spawn_fn)

    def check_updates(self, icon: Any = None, item: Any = None) -> None:
        effective_icon = icon if icon is not None else self.icon
        self.thread_starter(
            target=check_for_updates,
            args=(effective_icon, self.settings),
            kwargs={"perform_check_fn": self.check_fn},
            daemon=True,
        ).start()

    def restart(self, icon: Any = None, item: Any = None) -> None:
        """Process restart: stop the server and join it first (releases
        the port so the replacement's single-instance probe cannot see
        this dying instance), spawn the replacement, then shut down."""
        effective_icon = icon if icon is not None else self.icon
        try:
            self.coordinator.request_server_stop()
            self.coordinator.join_server()
            relaunch = self.relaunch_fn or (
                lambda: default_relaunch(self.argv, popen_fn=self.spawn_fn)
            )
            relaunch()
        except Exception:  # noqa: BLE001 - log and still shut down cleanly
            logger.warning("tray restart relaunch failed", exc_info=True)
        finally:
            if effective_icon is not None:
                self.coordinator.icon = effective_icon
            self.coordinator.request_shutdown()

    def quit(self, icon: Any = None, item: Any = None) -> None:
        if icon is not None:
            self.coordinator.icon = icon
        self.coordinator.request_shutdown()


def build_menu(pystray_module: Any, controller: TrayController):
    return pystray_module.Menu(
        pystray_module.MenuItem("Open CircleFlix", controller.open_app),
        pystray_module.MenuItem("Open Library Folder", controller.open_library),
        pystray_module.MenuItem("View Log", controller.view_log),
        pystray_module.MenuItem("Check for Updates", controller.check_updates),
        pystray_module.MenuItem("Restart", controller.restart),
        pystray_module.MenuItem("Quit", controller.quit),
    )


def build_tray_icon(pystray_module: Any, controller: TrayController):
    from app.update_check import current_version

    title = f"CircleFlix — running (v{current_version()})"
    return pystray_module.Icon(
        "circleflix",
        make_tray_image(),
        title,
        menu=build_menu(pystray_module, controller),
    )


def run_tray(controller: TrayController, *, pystray_module: Any = None) -> bool:
    """Create the icon and block in the tray loop. Raises on any tray
    failure (import, no display/appindicator, run error) so the caller
    can fall back to a console wait; the icon is registered on the
    controller/coordinator for notify/stop from other threads."""
    module = pystray_module
    if module is None:
        import pystray as module  # lazy: headless imports stay lean
    icon = build_tray_icon(module, controller)
    controller.icon = icon
    controller.coordinator.icon = icon
    icon.run()
    return True


# --------------------------------------------------------------------- server


def _default_server_factory(app: Any, host: str, port: int):
    # log_config=None: setup_logging already owns the handlers (state log
    # file always; stdout in console mode) and uvicorn's loggers
    # propagate to root. uvicorn's own dictConfig formatter assumes a
    # real terminal stream and crashes on null stdio in the windowed
    # build (sys.stdout is None → formatter isatty AttributeError).
    return uvicorn.Server(uvicorn.Config(app, host=host, port=port, log_config=None))


def start_server_thread(
    server: Any, coordinator: ShutdownCoordinator
) -> threading.Thread:
    coordinator.server = server
    thread = threading.Thread(target=server.run, name="circleflix-server", daemon=True)
    coordinator.server_thread = thread
    thread.start()
    return thread


# ------------------------------------------------------------------------ main


def run_app(
    settings: Any,
    *,
    mode: str,
    url: str,
    port: int,
    coordinator: ShutdownCoordinator,
    app_factory: Callable[[Any], Any],
    server_factory: Callable[[Any, str, int], Any],
    probe_fn: Callable[[int], str],
    browser_open_fn: Callable[[str], Any],
    tray_runner: Callable[[TrayController], bool],
    install_signals: bool = True,
    argv: list[str] | None = None,
) -> int:
    from app.config import resolved_bind_address

    host, _bound_port = resolved_bind_address(settings)
    previous_handlers = install_signal_handlers(coordinator) if install_signals else {}
    server_thread: threading.Thread | None = None
    try:
        app = app_factory(settings)
        server = server_factory(app, host, port)
        server_thread = start_server_thread(server, coordinator)
        if not wait_until_ready(port, probe_fn=probe_fn):
            logger.error(
                "server did not become healthy within %.0fs",
                HEALTH_READY_TIMEOUT_SECONDS,
            )
            return 1
        logger.info("CircleFlix listening on http://127.0.0.1:%s", port)
        if mode not in (MODE_BACKGROUND, MODE_CONSOLE):
            try:
                browser_open_fn(url)
            except Exception:  # noqa: BLE001 - browser open is best-effort
                logger.warning("browser open failed", exc_info=True)

        controller = TrayController(
            settings=settings,
            url=url,
            log_path=log_file_path(settings),
            coordinator=coordinator,
            argv=list(argv or []),
            browser_open_fn=browser_open_fn,
        )
        tray_ran = False
        if mode != MODE_CONSOLE:
            try:
                tray_ran = bool(tray_runner(controller))
            except Exception:  # noqa: BLE001 - tray absence must never crash
                logger.warning(
                    "tray unavailable; falling back to background wait",
                    exc_info=True,
                )
                tray_ran = False
        if not tray_ran:
            coordinator.wait()
        return 0
    finally:
        coordinator.request_server_stop()
        if server_thread is not None and not coordinator.join_server():
            logger.warning("server thread did not stop within timeout")
        restore_signal_handlers(previous_handlers)


def _ensure_stdio() -> None:
    """Replace null stdio streams (windowed frozen build) with devnull.

    Only None streams are replaced — real stdout/stderr are never
    touched. This protects setup_logging's console StreamHandler,
    uvicorn's logging setup, and every print(..., file=sys.stderr)
    call site, all of which assume real stream objects.
    """
    if sys.stdout is None:
        sys.stdout = open(os.devnull, "w")
    if sys.stderr is None:
        sys.stderr = open(os.devnull, "w")


def _thread_excepthook(args) -> None:
    """Route unhandled thread exceptions to the app log.

    In the windowed (console=False) frozen build a dying thread's
    traceback goes to a null sys.stderr and is lost forever — the
    server thread can die silently while the main thread waits on the
    coordinator. Logging through the module logger lands it in the
    state-dir log file instead. Never raises.
    """
    try:
        thread_name = getattr(args.thread, "name", None) or "<unknown>"
        # threading.ExceptHookArgs fields are exc_type/exc_value/
        # exc_traceback/thread (not .value).
        exc_value = getattr(args, "exc_value", None)
        if exc_value is None:
            exc_value = getattr(args, "value", None)
        logger.error(
            "unhandled exception in thread %s",
            thread_name,
            exc_info=(args.exc_type, exc_value, args.exc_traceback),
        )
    except Exception:  # noqa: BLE001 - the hook itself must never raise
        pass


def _install_thread_excepthook() -> None:
    """Install _thread_excepthook process-globally (idempotent)."""
    threading.excepthook = _thread_excepthook


def main(
    argv: list[str] | None = None,
    *,
    settings_factory: Callable[[], Any] | None = None,
    probe_fn: Callable[[int], str] | None = None,
    browser_open_fn: Callable[[str], Any] | None = None,
    app_factory: Callable[[Any], Any] | None = None,
    server_factory: Callable[[Any, str, int], Any] | None = None,
    tray_runner: Callable[[TrayController], bool] | None = None,
    coordinator: ShutdownCoordinator | None = None,
    install_signals: bool = True,
) -> int:
    from app.config import Settings as _Settings
    from app.config import resolved_bind_address
    from app.main import LAN_WARNING, create_app as _create_app

    _ensure_stdio()
    _install_thread_excepthook()
    user_argv = list(sys.argv[1:] if argv is None else argv)
    mode = resolve_mode(user_argv)
    apply_lan_flag(user_argv)
    try:
        settings = (settings_factory or _Settings)()
        host, port = resolved_bind_address(settings)
        url = f"http://127.0.0.1:{port}/"
        probe = probe_fn or default_health_probe
        browser_open = browser_open_fn or webbrowser.open

        log_path = setup_logging(settings, console=(mode == MODE_CONSOLE))
        if host == "0.0.0.0":
            logger.warning(LAN_WARNING)
            print(LAN_WARNING, file=sys.stderr)

        existing = probe(port)
        if existing == PROBE_CIRCLEFLIX:
            logger.info("CircleFlix is already running on port %s", port)
            if mode != MODE_BACKGROUND:
                try:
                    browser_open(url)
                except Exception:  # noqa: BLE001 - best-effort
                    logger.warning("browser open failed", exc_info=True)
            return 0
        if existing == PROBE_BUSY:
            message = (
                f"CircleFlix could not start: port {port} is already in use by "
                "another application. Free that port (or set CIRCLEFLIX_PORT) "
                f"and try again. Details: {log_path}"
            )
            logger.error(message)
            print(message, file=sys.stderr)
            return 1

        return run_app(
            settings,
            mode=mode,
            url=url,
            port=port,
            coordinator=coordinator or ShutdownCoordinator(),
            app_factory=app_factory or _create_app,
            server_factory=server_factory or _default_server_factory,
            probe_fn=probe,
            browser_open_fn=browser_open,
            tray_runner=tray_runner or run_tray,
            install_signals=install_signals,
            argv=user_argv,
        )
    except Exception:  # noqa: BLE001 - log it, exit nonzero, never windowed-dialog only
        logger.exception("unhandled error in CircleFlix main")
        return 1


if __name__ == "__main__":
    raise SystemExit(main())
