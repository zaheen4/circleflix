"""Settings API: settings.json round-trip through the settings layering,
library-change 409 guard, TMDB write-only behavior, player test probe."""

import json
import sys
from contextlib import contextmanager
from pathlib import Path

import pytest
from fastapi.testclient import TestClient

from app.config import Settings
from app.db import get_session, get_session_factory, init_db, reset_engine
from app.main import create_app
from app.playback import PlayerDetection

_ENV_KEYS = (
    "CIRCLEFLIX_PLAYER",
    "CIRCLEFLIX_PLAYER_PATH",
    "CIRCLEFLIX_LIBRARY",
    "CIRCLEFLIX_TMDB_API_KEY",
    "TMDB_API_KEY",
)


@contextmanager
def _client_ctx(tmp_path, **settings_kwargs):
    settings = Settings(
        db_path=tmp_path / "settings.db",
        library_path=tmp_path / "library",
        config_dir=tmp_path / "config",
        state_dir=tmp_path / "state",
        **settings_kwargs,
    )
    init_db(settings)

    def override_get_session():
        session = get_session_factory()()
        try:
            yield session
        finally:
            session.close()

    app = create_app(settings)
    app.dependency_overrides[get_session] = override_get_session
    try:
        with TestClient(app) as client:
            yield client, app, settings
    finally:
        app.dependency_overrides.clear()
        reset_engine()


@pytest.fixture(autouse=True)
def _clean_player_env(monkeypatch):
    for key in _ENV_KEYS:
        monkeypatch.delenv(key, raising=False)


def _make_fake_player(
    directory, name="fake-player", *, stdout_line=None, stderr_line=None, exit_code=0
):
    """Executable fake player for the test endpoint: .bat on Windows
    (shebang scripts are not executable there), POSIX sh otherwise."""
    directory.mkdir(parents=True, exist_ok=True)
    if sys.platform.startswith("win"):
        script = directory / f"{name}.bat"
        lines = ["@echo off"]
        if stdout_line:
            lines.append(f"echo {stdout_line}")
        if stderr_line:
            lines.append(f"echo {stderr_line} 1>&2")
        lines.append(f"exit /b {exit_code}")
        script.write_text("\r\n".join(lines) + "\r\n", encoding="utf-8")
    else:
        script = directory / name
        lines = ["#!/bin/sh"]
        if stdout_line:
            lines.append(f"echo {stdout_line}")
        if stderr_line:
            lines.append(f"echo {stderr_line} >&2")
        if exit_code:
            lines.append(f"exit {exit_code}")
        script.write_text("\n".join(lines) + "\n", encoding="utf-8")
        script.chmod(0o755)
    return script


def _read_json(settings):
    path = Path(settings.config_dir) / "settings.json"
    return json.loads(path.read_text(encoding="utf-8"))


def test_get_settings_shape_and_no_secret_echo(tmp_path):
    with _client_ctx(tmp_path, tmdb_api_key="super-secret-key") as (
        client,
        _app,
        _settings,
    ):
        r = client.get("/api/settings")
        assert r.status_code == 200, r.text
        body = r.json()
        assert body["player_mode"] == "auto"
        assert body["player_path"] is None
        assert set(body["detected"]) == {
            "default_player",
            "tracked",
            "binary",
            "source",
        }
        assert body["library_path"].endswith("library")
        assert body["tmdb_configured"] is True
        assert body["queue_paused"] is False
        assert "super-secret-key" not in r.text
        assert "tmdb_api_key" not in r.text


def test_get_settings_about_fields(tmp_path):
    import sys

    from app.update_check import current_version

    with _client_ctx(tmp_path, tmdb_api_key="super-secret-key") as (
        client,
        _app,
        settings,
    ):
        r = client.get("/api/settings")
        assert r.status_code == 200, r.text
        body = r.json()

        assert body["app_version"] == current_version()
        assert body["platform"] == sys.platform
        assert body["config_dir"] == str(settings.config_dir)
        assert body["config_dir"] == str(tmp_path / "config")
        assert body["state_dir"] == str(settings.state_dir)
        assert body["state_dir"] == str(tmp_path / "state")
        assert body["log_file"] == str(tmp_path / "state" / "logs" / "circleflix.log")
        # Existing fields unchanged; secret still absent in every form.
        assert body["player_mode"] == "auto"
        assert body["tmdb_configured"] is True
        assert "super-secret-key" not in r.text
        assert "tmdb_api_key" not in r.text


def test_patch_player_persists_and_round_trips(tmp_path):
    fake_exe = tmp_path / "mpc-hc64.exe"
    fake_exe.write_bytes(b"fake")
    fake_exe.chmod(0o755)
    with _client_ctx(tmp_path) as (client, _app, settings):
        r = client.patch(
            "/api/settings/player",
            json={"mode": "mpc", "player_path": f"  {fake_exe} "},
        )
        assert r.status_code == 200, r.text
        body = r.json()
        assert body["restart_required"] is True
        assert body["player_mode"] == "mpc"
        assert body["player_path"] == str(fake_exe)

        data = _read_json(settings)
        assert data["CIRCLEFLIX_PLAYER"] == "mpc"
        assert data["CIRCLEFLIX_PLAYER_PATH"] == str(fake_exe)

        fresh = Settings()
        assert fresh.player == "mpc"
        assert fresh.player_path == str(fake_exe)

        # Clearing the path removes the key; fresh Settings sees None.
        r = client.patch("/api/settings/player", json={"player_path": None})
        assert r.status_code == 200, r.text
        assert "CIRCLEFLIX_PLAYER_PATH" not in _read_json(settings)
        assert Settings().player_path is None
        assert Settings().player == "mpc"


def test_patch_player_rejects_bad_mode_and_empty_body(tmp_path):
    with _client_ctx(tmp_path) as (client, _app, _settings):
        bad = client.patch("/api/settings/player", json={"mode": "potato"})
        assert bad.status_code == 422
        empty = client.patch("/api/settings/player", json={})
        assert empty.status_code == 422


def test_patch_library_round_trips(tmp_path):
    with _client_ctx(tmp_path) as (client, _app, settings):
        new_path = tmp_path / "new-library"
        r = client.patch("/api/settings/library", json={"path": f"  {new_path} "})
        assert r.status_code == 200, r.text
        body = r.json()
        assert body["restart_required"] is True
        assert body["library_path"] == str(new_path)
        assert _read_json(settings)["CIRCLEFLIX_LIBRARY"] == str(new_path)
        assert str(Settings().library_path) == str(new_path)


def test_patch_library_conflicts_while_worker_active(tmp_path):
    with _client_ctx(tmp_path) as (client, app, settings):
        worker = app.state.download_worker
        worker._active.add(999999)  # simulate an in-flight download job
        try:
            r = client.patch(
                "/api/settings/library", json={"path": str(tmp_path / "x")}
            )
            assert r.status_code == 409, r.text
            assert "active or queued" in r.json()["detail"]
        finally:
            worker._active.discard(999999)

        r = client.patch("/api/settings/library", json={"path": str(tmp_path / "x")})
        assert r.status_code == 200, r.text
        assert _read_json(settings)["CIRCLEFLIX_LIBRARY"] == str(tmp_path / "x")


def test_patch_tmdb_write_only_and_clear(tmp_path, monkeypatch):
    # Fresh Settings() in a real checkout would fall back to the developer
    # repo-root .env (which carries a real key and outranks settings.json);
    # point PROJECT_ROOT at an empty tmp dir so only the test's settings
    # layers apply. Worktrees/CI have no repo .env and are unaffected.
    empty_root = tmp_path / "no-env-root"
    empty_root.mkdir()
    monkeypatch.setattr("app.config.PROJECT_ROOT", empty_root)
    api_key = "0123456789abcdef0123456789abcdef"  # 32 hex chars (v3-shaped)
    with _client_ctx(tmp_path) as (client, _app, settings):
        r = client.patch("/api/settings/tmdb", json={"api_key": api_key})
        assert r.status_code == 200, r.text
        body = r.json()
        assert body == {
            "ok": True,
            "restart_required": True,
            "configured": True,
        }
        assert api_key not in r.text
        assert _read_json(settings)["CIRCLEFLIX_TMDB_API_KEY"] == api_key
        assert Settings().tmdb_api_key == api_key

        r = client.patch("/api/settings/tmdb", json={"api_key": ""})
        assert r.status_code == 200, r.text
        assert r.json()["configured"] is False
        assert "CIRCLEFLIX_TMDB_API_KEY" not in _read_json(settings)
        assert Settings().tmdb_api_key is None


def test_player_test_ok_and_bad_path(tmp_path, monkeypatch):
    script = _make_fake_player(tmp_path, stdout_line="FakePlayer 1.2.3")

    with _client_ctx(tmp_path) as (client, _app, _settings):
        ok = client.post(
            "/api/settings/player/test",
            json={"player_path": str(script)},
        )
        assert ok.status_code == 200, ok.text
        body = ok.json()
        assert body["ok"] is True
        assert body["version_first_line"] == "FakePlayer 1.2.3"
        assert body["error"] is None

        bad = client.post(
            "/api/settings/player/test",
            json={"player_path": str(tmp_path / "does-not-exist")},
        )
        assert bad.status_code == 200, bad.text
        body = bad.json()
        assert body["ok"] is False
        assert body["version_first_line"] is None
        assert "not found" in body["error"]

        monkeypatch.setattr(
            "app.api.settings.detect_player_detailed",
            lambda mode, **kw: PlayerDetection(
                mode="vlc", binary=str(script), source="path", tracked=True
            ),
        )
        by_mode = client.post("/api/settings/player/test", json={"mode": "vlc"})
        assert by_mode.status_code == 200, by_mode.text
        assert by_mode.json()["ok"] is True


def test_settings_writes_concurrent_no_lost_updates(tmp_path):
    from concurrent.futures import ThreadPoolExecutor

    from app.api.settings import _write_settings_json

    path = tmp_path / "config" / "settings.json"

    def write_one(index):
        _write_settings_json(path, {f"KEY_{index}": index})

    with ThreadPoolExecutor(max_workers=8) as pool:
        list(pool.map(write_one, range(20)))

    data = json.loads(path.read_text(encoding="utf-8"))
    assert data == {f"KEY_{index}": index for index in range(20)}
    leftovers = list(path.parent.glob(".settings.json.tmp-*"))
    assert leftovers == []


def test_patch_two_different_keys_both_survive(tmp_path):
    with _client_ctx(tmp_path) as (client, _app, settings):
        r1 = client.patch("/api/settings/player", json={"mode": "mpv"})
        assert r1.status_code == 200, r1.text
        r2 = client.patch(
            "/api/settings/tmdb",
            json={"api_key": "0123456789abcdef0123456789abcdef"},
        )
        assert r2.status_code == 200, r2.text

        data = _read_json(settings)
        assert data["CIRCLEFLIX_PLAYER"] == "mpv"
        assert data["CIRCLEFLIX_TMDB_API_KEY"] == ("0123456789abcdef0123456789abcdef")
        leftovers = list(settings.config_dir.glob(".settings.json.tmp-*"))
        assert leftovers == []


def test_player_test_none_mode_is_disabled_without_probing(tmp_path):
    with _client_ctx(tmp_path) as (client, _app, _settings):
        r = client.post("/api/settings/player/test", json={"mode": "none"})
        assert r.status_code == 200, r.text
        body = r.json()
        assert body["ok"] is False
        assert body["binary"] is None
        assert "disabled" in body["error"]

        with_path = client.post(
            "/api/settings/player/test",
            json={"mode": "none", "player_path": str(tmp_path / "whatever")},
        )
        assert with_path.status_code == 200, with_path.text
        assert with_path.json()["ok"] is False
        assert "disabled" in with_path.json()["error"]


def test_player_test_expanduser_tilde(tmp_path, monkeypatch):
    home = tmp_path / "home"
    home.mkdir()
    script = _make_fake_player(home, stdout_line="TildePlayer 3.0")
    monkeypatch.setenv("HOME", str(home))
    # Windows expanduser reads USERPROFILE, not HOME.
    monkeypatch.setenv("USERPROFILE", str(home))

    with _client_ctx(tmp_path) as (client, _app, _settings):
        r = client.post(
            "/api/settings/player/test",
            json={"player_path": "~/" + script.name},
        )
        assert r.status_code == 200, r.text
        body = r.json()
        assert body["ok"] is True, body
        assert body["binary"] == str(script)
        assert body["version_first_line"] == "TildePlayer 3.0"


def test_player_test_undecodable_version_output(tmp_path, monkeypatch):
    if sys.platform.startswith("win"):
        # A .bat cannot emit raw invalid UTF-8 bytes; pin the endpoint's
        # pass-through of replacement characters with a faked run instead
        # (the real decode-with-replace path is exercised on POSIX below).
        import subprocess as subprocess_module

        script = tmp_path / "bad-utf8-player"
        script.write_bytes(b"x")  # run is faked; never executed
        monkeypatch.setattr(
            "app.api.settings.subprocess.run",
            lambda *a, **k: subprocess_module.CompletedProcess(
                args=a[0] if a else [],
                returncode=0,
                stdout="Bad\ufffdName 2.0\n",
                stderr="",
            ),
        )
    else:
        script = tmp_path / "bad-utf8-player"
        script.write_text(
            "#!/usr/bin/env python3\n"
            "import sys\n"
            "sys.stdout.buffer.write(b'Bad\\xffName 2.0\\n')\n",
            encoding="utf-8",
        )
        script.chmod(0o755)

    with _client_ctx(tmp_path) as (client, _app, _settings):
        r = client.post(
            "/api/settings/player/test",
            json={"player_path": str(script)},
        )
        assert r.status_code == 200, r.text
        body = r.json()
        assert body["ok"] is True, body
        assert "\ufffd" in body["version_first_line"]
        assert "2.0" in body["version_first_line"]


# ------------------------------------------------------------------ save validation


def test_patch_tmdb_rejects_short_key_and_does_not_persist(tmp_path):
    with _client_ctx(tmp_path) as (client, _app, settings):
        before = client.get("/api/settings").json()
        assert before["tmdb_configured"] is False

        r = client.patch("/api/settings/tmdb", json={"api_key": "short"})
        assert r.status_code == 422, r.text
        assert r.json()["detail"] == (
            "TMDB API key looks incomplete. Paste the full key "
            "from your TMDB account settings."
        )
        assert "short" not in r.text

        after = client.get("/api/settings").json()
        assert after["tmdb_configured"] is False
        json_path = settings.config_dir / "settings.json"
        saved = _read_json(settings) if json_path.exists() else {}
        assert "CIRCLEFLIX_TMDB_API_KEY" not in saved


def test_patch_tmdb_rejects_internal_whitespace(tmp_path):
    key_with_space = "0123456789abcdef 0123456789abcdef"
    with _client_ctx(tmp_path) as (client, _app, _settings):
        r = client.patch("/api/settings/tmdb", json={"api_key": key_with_space})
        assert r.status_code == 422, r.text
        assert client.get("/api/settings").json()["tmdb_configured"] is False


def test_patch_tmdb_accepts_jwt_shaped_read_token(tmp_path):
    jwt_like = (
        "eyJhbGciOiJIUzI1NiJ9.eyJhdWQiOiIxMjM0NTY3ODkwIiwic3ViIjoidGVzdCJ9"
        ".SflKxwRJSMeKKF2QT4fwpMeJf36POk6yJV_adQssw5c"
    )
    assert len(jwt_like) >= 32
    with _client_ctx(tmp_path) as (client, _app, settings):
        r = client.patch("/api/settings/tmdb", json={"api_key": jwt_like})
        assert r.status_code == 200, r.text
        assert jwt_like not in r.text
        assert _read_json(settings)["CIRCLEFLIX_TMDB_API_KEY"] == jwt_like


def test_patch_player_rejects_nonexistent_path_and_does_not_persist(tmp_path):
    with _client_ctx(tmp_path) as (client, _app, settings):
        r = client.patch(
            "/api/settings/player",
            json={
                "mode": "mpc",
                "player_path": str(tmp_path / "nope" / "mpc-hc64.exe"),
            },
        )
        assert r.status_code == 422, r.text
        assert r.json()["detail"] == "Player executable not found at that path."
        json_path = settings.config_dir / "settings.json"
        saved = _read_json(settings) if json_path.exists() else {}
        assert "CIRCLEFLIX_PLAYER_PATH" not in saved
        assert "CIRCLEFLIX_PLAYER" not in saved


def test_patch_player_rejects_bare_name_not_on_path(tmp_path):
    with _client_ctx(tmp_path) as (client, _app, _settings):
        r = client.patch(
            "/api/settings/player",
            json={"player_path": "definitely-not-a-player-xyz"},
        )
        assert r.status_code == 422, r.text
        assert r.json()["detail"] == "Player executable not found on PATH."


def test_patch_player_rejects_non_executable_file_on_posix(tmp_path):
    import sys

    if sys.platform.startswith("win"):
        pytest.skip("POSIX X_OK requirement does not apply on Windows")
    not_exec = tmp_path / "plain-file"
    not_exec.write_bytes(b"not a binary")
    not_exec.chmod(0o644)
    with _client_ctx(tmp_path) as (client, _app, _settings):
        r = client.patch("/api/settings/player", json={"player_path": str(not_exec)})
        assert r.status_code == 422, r.text
        assert "not executable" in r.json()["detail"]


def test_patch_player_accepts_existing_executable_and_clears(tmp_path):
    fake_exe = tmp_path / "my-player"
    fake_exe.write_bytes(b"fake")
    fake_exe.chmod(0o755)
    with _client_ctx(tmp_path) as (client, _app, settings):
        r = client.patch("/api/settings/player", json={"player_path": str(fake_exe)})
        assert r.status_code == 200, r.text
        assert _read_json(settings)["CIRCLEFLIX_PLAYER_PATH"] == str(fake_exe)

        r = client.patch("/api/settings/player", json={"player_path": ""})
        assert r.status_code == 200, r.text
        assert "CIRCLEFLIX_PLAYER_PATH" not in _read_json(settings)


def test_player_test_failure_carries_stderr_tail(tmp_path):
    script = _make_fake_player(
        tmp_path,
        name="failing-player",
        stderr_line="diagnostic marker xyz",
        exit_code=1,
    )

    with _client_ctx(tmp_path) as (client, _app, _settings):
        r = client.post("/api/settings/player/test", json={"player_path": str(script)})
        assert r.status_code == 200, r.text
        body = r.json()
        assert body["ok"] is False
        assert body["detail"] == "diagnostic marker xyz"
        assert "diagnostic marker xyz" in body["error"]
        assert "--version exited 1" in body["error"]
