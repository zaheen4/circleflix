"""Frozen tray shell (packaging/windows/circleflix_app.py): mode dispatch,
single-instance probe, tray actions with fakes, relaunch shape, logging.
No real tray/display/server is started in these tests."""

import importlib.util
import io
import json
import logging
import threading
import time
import urllib.error
from pathlib import Path
from types import SimpleNamespace

import pytest

from app.config import Settings


def _load_shell():
    path = (
        Path(__file__).resolve().parents[2]
        / "packaging"
        / "windows"
        / "circleflix_app.py"
    )
    spec = importlib.util.spec_from_file_location("circleflix_app", path)
    module = importlib.util.module_from_spec(spec)
    import sys

    sys.modules[spec.name] = module
    spec.loader.exec_module(module)
    return module


shell = _load_shell()


# ---------------------------------------------------------------------- modes


def test_resolve_mode():
    assert shell.resolve_mode([]) == "default"
    assert shell.resolve_mode(["--background"]) == "background"
    assert shell.resolve_mode(["--console"]) == "console"
    assert shell.resolve_mode(["--background", "--console"]) == "console"
    assert shell.resolve_mode(["--lan"]) == "default"


def test_apply_lan_flag_sets_env(monkeypatch):
    monkeypatch.delenv("CIRCLEFLIX_LAN", raising=False)
    shell.apply_lan_flag(["--lan"])
    import os

    assert os.environ["CIRCLEFLIX_LAN"] == "1"
    monkeypatch.delenv("CIRCLEFLIX_LAN", raising=False)
    shell.apply_lan_flag([])
    assert "CIRCLEFLIX_LAN" not in os.environ


# ---------------------------------------------------------------------- probe


class _FakeResponse:
    def __init__(self, payload: bytes):
        self._payload = payload

    def read(self):
        return self._payload

    def __enter__(self):
        return self

    def __exit__(self, *exc):
        return False


def _opener_returning(payload: dict):
    def opener(url, timeout=None):
        return _FakeResponse(json.dumps(payload).encode())

    return opener


def test_probe_recognizes_circleflix_health():
    probe = shell.default_health_probe(
        18765, opener=_opener_returning({"status": "ok", "port": 18765})
    )
    assert probe == "circleflix"


def test_probe_other_payload_is_busy():
    probe = shell.default_health_probe(
        18765, opener=_opener_returning({"status": "ok", "port": 9999})
    )
    assert probe == "busy"


def test_probe_http_error_is_busy():
    def opener(url, timeout=None):
        raise urllib.error.HTTPError(url, 404, "Not Found", {}, None)

    assert shell.default_health_probe(18765, opener=opener) == "busy"


def test_probe_connection_refused_is_free():
    def opener(url, timeout=None):
        raise urllib.error.URLError(ConnectionRefusedError("refused"))

    assert shell.default_health_probe(18765, opener=opener) == "free"


def test_probe_timeout_is_busy_not_free():
    def opener(url, timeout=None):
        raise TimeoutError("timed out")

    assert shell.default_health_probe(18765, opener=opener) == "busy"


def _patch_production_opener(monkeypatch, open_fn):
    """Make the production (opener=None) HTTP fetch use `open_fn`."""
    import types as _types

    monkeypatch.setattr(
        shell.urllib.request,
        "build_opener",
        lambda *a, **k: _types.SimpleNamespace(open=open_fn),
    )


def test_probe_bindable_port_is_free_without_http(monkeypatch):
    monkeypatch.setattr(shell, "_can_bind", lambda port: True)
    calls = []

    def failing_open(url, timeout=None):
        calls.append(url)
        raise urllib.error.URLError(TimeoutError("proxy timeout"))

    _patch_production_opener(monkeypatch, failing_open)
    assert shell.default_health_probe(18765) == "free"
    assert calls == []


def test_probe_unbindable_falls_through_to_http(monkeypatch):
    monkeypatch.setattr(shell, "_can_bind", lambda port: False)
    _patch_production_opener(
        monkeypatch, _opener_returning({"status": "ok", "port": 18765})
    )
    assert shell.default_health_probe(18765) == "circleflix"


def test_probe_unbindable_http_error_is_busy(monkeypatch):
    monkeypatch.setattr(shell, "_can_bind", lambda port: False)

    def opener(url, timeout=None):
        raise urllib.error.HTTPError(url, 404, "Not Found", {}, None)

    _patch_production_opener(monkeypatch, opener)
    assert shell.default_health_probe(18765) == "busy"


def test_probe_real_socket_listening_and_closed_ports():
    import http.server
    import socket
    import threading

    try:
        probe_sock = socket.socket()
        probe_sock.bind(("127.0.0.1", 0))
        closed_port = probe_sock.getsockname()[1]
        probe_sock.close()
    except OSError as exc:
        pytest.skip(f"loopback bind unavailable: {exc}")

    # Closed port: raw connect refused → free, no HTTP consulted.
    assert shell.default_health_probe(closed_port, timeout=2.0) == "free"

    # Listening dummy HTTP server answering the health payload for its
    # own port → circleflix classification over the real socket path.
    class Handler(http.server.BaseHTTPRequestHandler):
        def do_GET(self):
            body = json.dumps(
                {"status": "ok", "port": self.server.server_address[1]}
            ).encode()
            self.send_response(200)
            self.send_header("Content-Type", "application/json")
            self.send_header("Content-Length", str(len(body)))
            self.end_headers()
            self.wfile.write(body)

        def log_message(self, *args):
            pass

    try:
        server = http.server.ThreadingHTTPServer(("127.0.0.1", 0), Handler)
    except OSError as exc:
        pytest.skip(f"loopback bind unavailable: {exc}")
    thread = threading.Thread(target=server.serve_forever, daemon=True)
    thread.start()
    try:
        port = server.server_address[1]
        assert shell.default_health_probe(port, timeout=2.0) == "circleflix"
        closed2 = socket.socket()
        closed2.bind(("127.0.0.1", 0))
        unused_port = closed2.getsockname()[1]
        closed2.close()
        assert shell.default_health_probe(unused_port, timeout=2.0) == "free"
    finally:
        server.shutdown()
        server.server_close()


def test_wait_until_ready_polls_then_succeeds():
    answers = iter(["busy", "busy", "circleflix"])
    sleeps = []
    now = [0.0]

    def fake_sleep(seconds):
        sleeps.append(seconds)
        now[0] += seconds

    assert (
        shell.wait_until_ready(
            18765,
            probe_fn=lambda port: next(answers),
            timeout=5.0,
            interval=0.1,
            sleep=fake_sleep,
            clock=lambda: now[0],
        )
        is True
    )
    assert len(sleeps) == 2


def test_wait_until_ready_times_out():
    now = [0.0]

    def fake_sleep(seconds):
        now[0] += seconds

    assert (
        shell.wait_until_ready(
            18765,
            probe_fn=lambda port: "busy",
            timeout=0.25,
            interval=0.1,
            sleep=fake_sleep,
            clock=lambda: now[0],
        )
        is False
    )


# -------------------------------------------------------------------- logging


def test_setup_logging_creates_rotating_file_in_state_dir(tmp_path):
    settings = Settings(db_path=tmp_path / "test.db", library_path=tmp_path / "library")
    path = shell.setup_logging(settings, console=False)
    assert path == tmp_path / "state" / "logs" / "circleflix.log"
    assert path.is_file()
    logging.getLogger("circleflix_app").info("probe log line")
    for handler in logging.getLogger().handlers:
        handler.flush()
    assert "probe log line" in path.read_text(encoding="utf-8")
    # Idempotent for the same path: no duplicate file handlers.
    shell.setup_logging(settings, console=False)
    tagged = [
        h
        for h in logging.getLogger().handlers
        if getattr(h, "_circleflix_log_path", None) == path
    ]
    assert len(tagged) == 1


# ---------------------------------------------------------------------- fakes


class FakeServer:
    def __init__(self, app, host, port):
        self.app = app
        self.host = host
        self.port = port
        self.should_exit = False
        self.started = threading.Event()
        self.finished = threading.Event()

    def run(self):
        self.started.set()
        while not self.should_exit:
            time.sleep(0.005)
        self.finished.set()


def _wait_for_server(servers, timeout=5.0):
    deadline = time.monotonic() + timeout
    while time.monotonic() < deadline:
        if servers:
            return servers[0].started.wait(timeout=1.0)
        time.sleep(0.01)
    return False


class SeqProbe:
    def __init__(self, answers):
        self.answers = list(answers)
        self.calls = 0

    def __call__(self, port):
        self.calls += 1
        if len(self.answers) > 1:
            return self.answers.pop(0)
        return self.answers[0]


class FakeIcon:
    def __init__(self):
        self.notifications = []
        self.stopped = False

    def notify(self, message, title=None):
        self.notifications.append((message, title))

    def stop(self):
        self.stopped = True


def _settings(tmp_path):
    return Settings(
        db_path=tmp_path / "test.db",
        library_path=tmp_path / "library",
        port=18999,
    )


def _run_main(tmp_path, argv, probe_answers, tray_runner, **overrides):
    settings = _settings(tmp_path)
    servers = []
    browser_calls = []

    def server_factory(app, host, port):
        server = FakeServer(app, host, port)
        servers.append(server)
        return server

    kwargs = {
        "settings_factory": lambda: settings,
        "probe_fn": SeqProbe(probe_answers),
        "browser_open_fn": browser_calls.append,
        "app_factory": lambda s: object(),
        "server_factory": server_factory,
        "tray_runner": tray_runner,
        "install_signals": False,
    }
    kwargs.update(overrides)
    rc = shell.main(argv, **kwargs)
    return rc, settings, servers, browser_calls


def test_main_default_opens_browser_and_runs_tray(tmp_path):
    order = []

    def tray_runner(controller):
        order.append("tray")
        controller.quit(FakeIcon())
        return True

    def browser(url):
        order.append("browser")

    rc, settings, servers, _ = _run_main(
        tmp_path, [], ["free", "circleflix"], tray_runner, browser_open_fn=browser
    )
    assert rc == 0
    assert order == ["browser", "tray"]
    assert servers[0].should_exit is True
    assert servers[0].finished.is_set()


def test_main_background_suppresses_browser(tmp_path):
    def tray_runner(controller):
        controller.quit(FakeIcon())
        return True

    rc, _, servers, browser_calls = _run_main(
        tmp_path, ["--background"], ["free", "circleflix"], tray_runner
    )
    assert rc == 0
    assert browser_calls == []
    assert servers[0].finished.is_set()


def test_main_already_running_opens_browser_and_exits_zero(tmp_path):
    def tray_runner(controller):
        raise AssertionError("tray must not start when already running")

    rc, _, servers, browser_calls = _run_main(tmp_path, [], ["circleflix"], tray_runner)
    assert rc == 0
    assert browser_calls == ["http://127.0.0.1:18999/"]
    assert servers == []


def test_main_already_running_background_does_not_open_browser(tmp_path):
    rc, _, servers, browser_calls = _run_main(
        tmp_path,
        ["--background"],
        ["circleflix"],
        lambda controller: True,
    )
    assert rc == 0
    assert browser_calls == []
    assert servers == []


def test_main_port_busy_by_other_app_exits_nonzero(tmp_path, capsys):
    rc, _, servers, browser_calls = _run_main(
        tmp_path, [], ["busy"], lambda controller: True
    )
    assert rc == 1
    assert servers == []
    assert browser_calls == []
    assert "already in use" in capsys.readouterr().err


def test_main_console_mode_skips_tray_and_browser(tmp_path):
    coordinator = shell.ShutdownCoordinator()
    settings = _settings(tmp_path)
    servers = []
    browser_calls = []
    tray_calls = []

    def server_factory(app, host, port):
        server = FakeServer(app, host, port)
        servers.append(server)
        return server

    def tray_runner(controller):
        tray_calls.append(controller)
        return True

    result = {}

    def target():
        try:
            result["rc"] = shell.main(
                ["--console"],
                settings_factory=lambda: settings,
                probe_fn=SeqProbe(["free", "circleflix"]),
                browser_open_fn=browser_calls.append,
                app_factory=lambda s: object(),
                server_factory=server_factory,
                tray_runner=tray_runner,
                coordinator=coordinator,
                install_signals=False,
            )
        finally:
            coordinator.request_shutdown()

    thread = threading.Thread(target=target, daemon=True)
    thread.start()
    assert _wait_for_server(servers)
    coordinator.request_shutdown()
    thread.join(timeout=5)
    assert not thread.is_alive()
    assert result["rc"] == 0
    assert tray_calls == []
    assert browser_calls == []
    assert servers[0].finished.is_set()


def test_main_tray_failure_falls_back_to_wait(tmp_path):
    coordinator = shell.ShutdownCoordinator()
    settings = _settings(tmp_path)
    servers = []

    def server_factory(app, host, port):
        server = FakeServer(app, host, port)
        servers.append(server)
        return server

    def tray_runner(controller):
        raise RuntimeError("no appindicator in this environment")

    result = {}

    def target():
        try:
            result["rc"] = shell.main(
                [],
                settings_factory=lambda: settings,
                probe_fn=SeqProbe(["free", "circleflix"]),
                browser_open_fn=lambda url: None,
                app_factory=lambda s: object(),
                server_factory=server_factory,
                tray_runner=tray_runner,
                coordinator=coordinator,
                install_signals=False,
            )
        finally:
            coordinator.request_shutdown()

    thread = threading.Thread(target=target, daemon=True)
    thread.start()
    assert _wait_for_server(servers)
    coordinator.request_shutdown()
    thread.join(timeout=5)
    assert not thread.is_alive()
    assert result["rc"] == 0
    assert servers[0].finished.is_set()


# ---------------------------------------------------------------- tray actions


def _controller(tmp_path):
    settings = _settings(tmp_path)
    coordinator = shell.ShutdownCoordinator()
    spawns: list[list[str]] = []
    browsers: list[str] = []
    controller = shell.TrayController(
        settings=settings,
        url="http://127.0.0.1:18999/",
        log_path=tmp_path / "state" / "logs" / "circleflix.log",
        coordinator=coordinator,
        argv=["--console"],
        browser_open_fn=browsers.append,
        spawn_fn=lambda argv: spawns.append(list(argv)),
    )
    return controller, spawns, browsers


def test_tray_open_app_and_library_and_log(tmp_path, monkeypatch):
    controller, spawns, browsers = _controller(tmp_path)
    icon = FakeIcon()
    controller.open_app(icon)
    assert browsers == ["http://127.0.0.1:18999/"]
    controller.open_library(icon)
    expected_lib = (
        ["explorer.exe", str(tmp_path / "library")]
        if shell.sys.platform.startswith("win")
        else ["xdg-open", str(tmp_path / "library")]
    )
    assert spawns[-1] == expected_lib
    controller.view_log(icon)
    if shell.sys.platform.startswith("win"):
        # startfile path: no spawn recorded for the log action.
        assert len(spawns) == 1
    else:
        assert spawns[-1] == [
            "xdg-open",
            str(tmp_path / "state" / "logs" / "circleflix.log"),
        ]


def test_tray_quit_stops_server_and_icon(tmp_path):
    controller, _, _ = _controller(tmp_path)
    icon = FakeIcon()
    server = SimpleNamespace(should_exit=False)
    controller.coordinator.server = server
    controller.quit(icon)
    assert controller.coordinator.event.is_set()
    assert server.should_exit is True
    assert icon.stopped is True


def test_tray_restart_spawns_background_after_server_stop(tmp_path):
    controller, _, _ = _controller(tmp_path)
    icon = FakeIcon()
    server = SimpleNamespace(should_exit=False)
    controller.coordinator.server = server
    relaunch_observations = []

    def fake_relaunch():
        # At spawn time the old server must already be stopping (its port
        # is being released) so the new process cannot probe it as live.
        relaunch_observations.append(server.should_exit)

    controller.relaunch_fn = fake_relaunch
    controller.restart(icon)
    assert relaunch_observations == [True]
    assert controller.coordinator.event.is_set()
    assert icon.stopped is True


def test_tray_check_updates_notifies_and_never_raises(tmp_path):
    controller, _, _ = _controller(tmp_path)
    icon = FakeIcon()
    message = shell.check_for_updates(
        icon,
        controller.settings,
        perform_check_fn=lambda settings: {
            "update_available": True,
            "latest_version": "9.9.9",
            "error": None,
        },
    )
    assert message == "CircleFlix 9.9.9 is available"
    assert icon.notifications == [("CircleFlix 9.9.9 is available", "CircleFlix")]

    def boom(settings):
        raise RuntimeError("network down")

    message = shell.check_for_updates(icon, controller.settings, perform_check_fn=boom)
    assert message.startswith("Update check failed")
    assert icon.notifications[-1][0] == message


def test_tray_check_updates_action_starts_thread(tmp_path):
    controller, _, _ = _controller(tmp_path)
    icon = FakeIcon()
    started = {}

    class FakeThread:
        def __init__(self, *, target, args, kwargs, daemon):
            started.update(target=target, args=args, kwargs=kwargs, daemon=daemon)

        def start(self):
            started["ran"] = True

    controller.thread_starter = FakeThread
    controller.check_fn = lambda settings: {"update_available": False}
    controller.check_updates(icon)
    assert started["ran"] is True
    assert started["target"] is shell.check_for_updates
    # Run the captured target manually to prove the wiring end to end.
    started["target"](*started["args"], **started["kwargs"])
    assert icon.notifications == [("CircleFlix is up to date", "CircleFlix")]


def test_build_menu_wires_labels_to_actions(tmp_path):
    controller, spawns, browsers = _controller(tmp_path)

    class FakeMenuItem:
        def __init__(self, text, action):
            self.text = text
            self.action = action

    class FakeMenu:
        def __init__(self, *items):
            self.items = items

    fake_pystray = SimpleNamespace(Menu=FakeMenu, MenuItem=FakeMenuItem)
    menu = shell.build_menu(fake_pystray, controller)
    labels = [item.text for item in menu.items]
    assert labels == [
        "Open CircleFlix",
        "Open Library Folder",
        "View Log",
        "Check for Updates",
        "Restart",
        "Quit",
    ]
    icon = FakeIcon()
    menu.items[0].action(icon, menu.items[0])
    assert browsers == ["http://127.0.0.1:18999/"]
    menu.items[-1].action(icon, menu.items[-1])
    assert controller.coordinator.event.is_set()


# -------------------------------------------------------------------- restart


def test_relaunch_argv_frozen():
    argv = shell.relaunch_argv(
        ["--console", "--lan"],
        frozen=True,
        executable=r"C:\Apps\CircleFlix\CircleFlix.exe",
    )
    assert argv == [r"C:\Apps\CircleFlix\CircleFlix.exe", "--background", "--lan"]


def test_relaunch_argv_unfrozen():
    argv = shell.relaunch_argv(
        ["--background"], frozen=False, executable="python", script_path="app.py"
    )
    assert argv == ["python", "app.py", "--background"]


# ----------------------------------------------------------------------- icon


def test_make_tray_image_placeholder():
    Image = pytest.importorskip("PIL.Image")
    image = shell.make_tray_image(asset_path=Path("/nonexistent/circleflix.ico"))
    assert image.size == (64, 64)
    assert image.mode == "RGBA"


def test_make_tray_image_uses_candidate_when_present(tmp_path, monkeypatch):
    Image = pytest.importorskip("PIL.Image")
    asset = tmp_path / "circleflix.png"
    Image.new("RGBA", (32, 32), (255, 0, 0, 255)).save(asset, format="PNG")
    monkeypatch.setattr(shell, "_tray_icon_candidates", lambda: [asset])
    image = shell.make_tray_image()
    assert image.size == (32, 32)


def test_make_tray_image_uses_asset_when_present(tmp_path):
    Image = pytest.importorskip("PIL.Image")
    asset = tmp_path / "circleflix.ico"
    Image.new("RGBA", (16, 16), (255, 0, 0, 255)).save(asset, format="PNG")
    image = shell.make_tray_image(asset_path=asset)
    assert image.size == (16, 16)


# --------------------------------------------------------------------- helpers


def test_open_library_folder_windows_argv():
    spawns = []
    assert (
        shell.open_library_folder(
            r"C:\Lib",
            platform_name="win32",
            spawn_fn=lambda argv: spawns.append(list(argv)),
        )
        is True
    )
    assert spawns == [["explorer.exe", r"C:\Lib"]]


def test_open_with_default_windows_uses_startfile():
    calls = []
    assert (
        shell.open_with_default(
            "C:\\log.txt",
            platform_name="win32",
            startfile_fn=calls.append,
            spawn_fn=lambda argv: calls.append(argv),
        )
        is True
    )
    assert calls == ["C:\\log.txt"]


def test_signal_handler_requests_shutdown():
    coordinator = shell.ShutdownCoordinator()
    shell._signal_handler(15, None, coordinator)
    assert coordinator.event.is_set()


# ------------------------------------------------------- _can_bind


class _FakeBindSocket:
    def __init__(self, bind_error=None):
        self._bind_error = bind_error
        self.reuseaddr = None
        self.bound_addr = None

    def __enter__(self):
        return self

    def __exit__(self, *exc):
        return False

    def setsockopt(self, level, option, value):
        self.reuseaddr = value

    def bind(self, addr):
        if self._bind_error is not None:
            raise self._bind_error
        self.bound_addr = addr


def test_can_bind_success_sets_reuseaddr(monkeypatch):
    fake = _FakeBindSocket()
    monkeypatch.setattr("os.name", "posix")
    monkeypatch.setattr(shell.socket, "socket", lambda *a, **k: fake)
    assert shell._can_bind(18765) is True
    assert fake.reuseaddr == 1
    assert fake.bound_addr == ("127.0.0.1", 18765)


@pytest.mark.parametrize(
    ("fake_name", "expect_reuseaddr"),
    [("nt", False), ("posix", True)],
)
def test_can_bind_reuseaddr_only_off_windows(monkeypatch, fake_name, expect_reuseaddr):
    fake = _FakeBindSocket()
    monkeypatch.setattr(shell.socket, "socket", lambda *a, **k: fake)
    monkeypatch.setattr("os.name", fake_name)
    assert shell._can_bind(18765) is True
    assert (fake.reuseaddr is not None) is expect_reuseaddr


def test_can_bind_failure_is_false(monkeypatch):
    fake = _FakeBindSocket(bind_error=OSError(98, "address already in use"))
    monkeypatch.setattr(shell.socket, "socket", lambda *a, **k: fake)
    assert shell._can_bind(18765) is False


def test_can_bind_real_closed_and_listening_ports():
    import socket

    try:
        sock = socket.socket()
        sock.bind(("127.0.0.1", 0))
        closed_port = sock.getsockname()[1]
        sock.close()
        listener = socket.socket()
        listener.bind(("127.0.0.1", 0))
        listener.listen(1)
        listening_port = listener.getsockname()[1]
    except OSError as exc:
        pytest.skip(f"loopback bind unavailable: {exc}")
    try:
        assert shell._can_bind(closed_port) is True
        assert shell._can_bind(listening_port) is False
    finally:
        listener.close()


# ------------------------------------------------------- thread exception logging


def test_thread_excepthook_logs_with_thread_name(caplog):
    import sys
    from types import SimpleNamespace

    try:
        raise RuntimeError("boom-thread")
    except RuntimeError:
        exc_type, exc_value, exc_traceback = sys.exc_info()
    args = SimpleNamespace(
        thread=SimpleNamespace(name="ServerThread"),
        exc_type=exc_type,
        exc_value=exc_value,
        exc_traceback=exc_traceback,
    )
    with caplog.at_level(logging.ERROR, logger="circleflix_app"):
        shell._thread_excepthook(args)  # must not raise
        shell._thread_excepthook(
            SimpleNamespace(
                thread=None,
                exc_type=exc_type,
                exc_value=exc_value,
                exc_traceback=exc_traceback,
            )
        )
    assert "ServerThread" in caplog.text
    assert "boom-thread" in caplog.text
    assert "<unknown>" in caplog.text
    assert any(record.levelno == logging.ERROR for record in caplog.records)


def test_installed_thread_excepthook_logs_real_thread_failure(caplog):
    previous = threading.excepthook
    shell._install_thread_excepthook()
    try:

        def boom():
            raise RuntimeError("thread-boom-marker")

        thread = threading.Thread(target=boom, name="BoomThread")
        with caplog.at_level(logging.ERROR, logger="circleflix_app"):
            thread.start()
            thread.join(timeout=5)
        assert not thread.is_alive()
    finally:
        threading.excepthook = previous
    assert "BoomThread" in caplog.text
    assert "thread-boom-marker" in caplog.text


def test_main_guard_logs_and_returns_1_on_settings_failure(monkeypatch, caplog):
    monkeypatch.setattr(threading, "excepthook", threading.excepthook)

    def failing_factory():
        raise RuntimeError("settings-boom")

    with caplog.at_level(logging.ERROR, logger="circleflix_app"):
        rc = shell.main([], settings_factory=failing_factory, install_signals=False)
    assert rc == 1
    assert "unhandled error in CircleFlix main" in caplog.text
    assert "settings-boom" in caplog.text


# ------------------------------------------------- null stdio + uvicorn log config


def test_ensure_stdio_replaces_none_streams(monkeypatch):
    import sys

    monkeypatch.setattr(sys, "stdout", None)
    monkeypatch.setattr(sys, "stderr", None)
    shell._ensure_stdio()
    try:
        assert sys.stdout is not None
        assert sys.stderr is not None
        assert sys.stdout.write("probe\n") > 0
        assert sys.stderr.write("probe\n") > 0
    finally:
        sys.stdout.close()
        sys.stderr.close()


def test_ensure_stdio_leaves_real_streams_untouched():
    import sys

    before_out, before_err = sys.stdout, sys.stderr
    shell._ensure_stdio()
    assert sys.stdout is before_out
    assert sys.stderr is before_err


def test_default_server_factory_disables_uvicorn_log_config(monkeypatch):
    captured = {}

    class _FakeConfig:
        def __init__(self, app, host=None, port=None, log_config="unset"):
            captured.update(
                {"app": app, "host": host, "port": port, "log_config": log_config}
            )

    class _FakeServer:
        def __init__(self, config):
            self.config = config

    monkeypatch.setattr(shell.uvicorn, "Config", _FakeConfig)
    monkeypatch.setattr(shell.uvicorn, "Server", _FakeServer)
    app_obj = object()
    server = shell._default_server_factory(app_obj, "127.0.0.1", 18765)
    assert captured == {
        "app": app_obj,
        "host": "127.0.0.1",
        "port": 18765,
        "log_config": None,
    }
    assert isinstance(server, _FakeServer)


def test_uvicorn_config_with_null_stdout_and_no_log_config(monkeypatch):
    # Exact CI crash shape: windowed build, sys.stdout is None,
    # uvicorn's default logging config formatter calls isatty() on it.
    import sys

    monkeypatch.setattr(sys, "stdout", None)
    config = shell.uvicorn.Config(
        object(), host="127.0.0.1", port=18765, log_config=None
    )
    assert config.log_config is None
