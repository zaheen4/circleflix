"""Library info + folder picker + library PATCH validation (settings
API), rating_desc sort, and the whole-title watched toggle."""

import json
import os
import subprocess
import sys
import types
from contextlib import contextmanager
from pathlib import Path

import pytest
from fastapi.testclient import TestClient

from app.config import Settings
from app.db import get_session, get_session_factory, init_db, reset_engine
from app.main import create_app
from app.models import Episode, EpisodeStatus, Title, TitleKind


@contextmanager
def _ctx(tmp_path, *, library_path=None, **settings_kwargs):
    settings = Settings(
        db_path=tmp_path / "settings.db",
        library_path=library_path if library_path is not None else tmp_path / "library",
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


# ------------------------------------------------------------------ library_info


def test_library_info_existing_dir(tmp_path):
    lib = tmp_path / "library"
    lib.mkdir()
    with _ctx(tmp_path, library_path=lib) as (client, _app, _settings):
        info = client.get("/api/settings").json()["library_info"]
    assert info["exists"] is True
    assert info["is_dir"] is True
    assert isinstance(info["free_bytes"], int) and info["free_bytes"] >= 0
    assert info["writable"] is True


def test_library_info_missing_path_with_existing_parent(tmp_path):
    missing = tmp_path / "nope" / "sub"
    with _ctx(tmp_path, library_path=missing) as (client, _app, _settings):
        info = client.get("/api/settings").json()["library_info"]
    assert info["exists"] is False
    assert info["is_dir"] is False
    assert isinstance(info["free_bytes"], int)  # device of nearest ancestor
    assert info["writable"] is True  # ancestor (tmp_path) is writable


def test_library_info_file_as_library(tmp_path):
    a_file = tmp_path / "a-file"
    a_file.write_bytes(b"x")
    with _ctx(tmp_path, library_path=a_file) as (client, _app, _settings):
        info = client.get("/api/settings").json()["library_info"]
    assert info["exists"] is True
    assert info["is_dir"] is False
    assert isinstance(info["free_bytes"], int)
    # The library path itself is a file: nothing can be created in it.
    assert info["writable"] is False


def test_library_info_under_existing_file(tmp_path):
    a_file = tmp_path / "a-file"
    a_file.write_bytes(b"x")
    with _ctx(tmp_path, library_path=a_file / "sub") as (
        client,
        _app,
        _settings,
    ):
        info = client.get("/api/settings").json()["library_info"]
    assert info["exists"] is False
    assert info["is_dir"] is False
    assert isinstance(info["free_bytes"], int)  # volume stats still reported
    assert info["writable"] is False


def test_library_info_readonly_ancestor(tmp_path):
    if hasattr(os, "geteuid") and os.geteuid() == 0:
        pytest.skip("os.access always reports writable for root")
    rodir = tmp_path / "rodir"
    rodir.mkdir()
    rodir.chmod(0o555)
    try:
        with _ctx(tmp_path, library_path=rodir / "lib") as (
            client,
            _app,
            _settings,
        ):
            info = client.get("/api/settings").json()["library_info"]
        assert info["exists"] is False
        assert info["writable"] is False
    finally:
        rodir.chmod(0o755)


# ------------------------------------------------------------------ folder picker


def _fake_run(result=None, *, raise_exc=None):
    calls = []

    def run(argv, **kwargs):
        calls.append((list(argv), kwargs))
        if raise_exc is not None:
            raise raise_exc
        stdout = result.get("stdout", "") if result else ""
        stderr = result.get("stderr", "") if result else ""
        returncode = result.get("returncode", 0) if result else 0
        return types.SimpleNamespace(
            stdout=stdout, stderr=stderr, returncode=returncode
        )

    run.calls = calls
    return run


def _patch_picker(monkeypatch, *, platform, fake_run, which_map=None):
    monkeypatch.setattr(sys, "platform", platform)
    if platform.startswith("linux"):
        monkeypatch.setenv("DISPLAY", ":0")
    monkeypatch.setattr("app.api.settings.subprocess.run", fake_run)
    mapping = which_map or {}
    monkeypatch.setattr(
        "app.api.settings.shutil.which", lambda name: mapping.get(name)
    )


def test_picker_windows_ok_and_argv_shape(tmp_path, monkeypatch):
    fake = _fake_run({"stdout": "C:\\Media\\Library\r\n"})
    _patch_picker(monkeypatch, platform="win32", fake_run=fake)
    with _ctx(tmp_path) as (client, _app, _settings):
        r = client.post("/api/settings/library/pick")
    assert r.status_code == 200, r.text
    assert r.json() == {"path": "C:\\Media\\Library", "cancelled": False}
    argv, kwargs = fake.calls[0]
    assert argv[0] == "powershell"
    assert "-STA" in argv and "FolderBrowserDialog" in argv[-1]
    assert kwargs["timeout"] == 180
    assert not kwargs.get("shell")


def test_picker_windows_cancel_empty_output(tmp_path, monkeypatch):
    fake = _fake_run({"stdout": "", "returncode": 0})
    _patch_picker(monkeypatch, platform="win32", fake_run=fake)
    with _ctx(tmp_path) as (client, _app, _settings):
        r = client.post("/api/settings/library/pick")
    assert r.status_code == 200, r.text
    assert r.json() == {"path": None, "cancelled": True}


def test_picker_linux_zenity_ok_and_cancel(tmp_path, monkeypatch):
    fake = _fake_run({"stdout": "/media/lib\n"})
    _patch_picker(
        monkeypatch,
        platform="linux",
        fake_run=fake,
        which_map={"zenity": "/usr/bin/zenity"},
    )
    with _ctx(tmp_path) as (client, _app, _settings):
        r = client.post("/api/settings/library/pick")
        assert r.json() == {"path": "/media/lib", "cancelled": False}
        argv, kwargs = fake.calls[0]
        assert argv[:3] == ["/usr/bin/zenity", "--file-selection", "--directory"]
        assert kwargs["timeout"] == 180

        cancel_fake = _fake_run({"stdout": "", "returncode": 1})
        monkeypatch.setattr("app.api.settings.subprocess.run", cancel_fake)
        r = client.post("/api/settings/library/pick")
        assert r.json() == {"path": None, "cancelled": True}


def test_picker_linux_kdialog_fallback(tmp_path, monkeypatch):
    fake = _fake_run({"stdout": "/media/kdialog-lib\n"})
    _patch_picker(
        monkeypatch,
        platform="linux",
        fake_run=fake,
        which_map={"kdialog": "/usr/bin/kdialog"},
    )
    with _ctx(tmp_path) as (client, _app, _settings):
        r = client.post("/api/settings/library/pick")
    assert r.json() == {"path": "/media/kdialog-lib", "cancelled": False}
    argv, _kwargs = fake.calls[0]
    assert argv[0] == "/usr/bin/kdialog"
    assert "--getexistingdirectory" in argv


def test_picker_unavailable_linux_and_darwin_501(tmp_path, monkeypatch):
    fake = _fake_run({"stdout": "/should/not/run\n"})
    _patch_picker(monkeypatch, platform="linux", fake_run=fake, which_map={})
    with _ctx(tmp_path) as (client, _app, _settings):
        r = client.post("/api/settings/library/pick")
        assert r.status_code == 501, r.text
        assert "No folder picker available" in r.json()["detail"]
        assert fake.calls == []

        _patch_picker(
            monkeypatch,
            platform="darwin",
            fake_run=fake,
            which_map={"zenity": "/usr/bin/zenity"},
        )
        r = client.post("/api/settings/library/pick")
        assert r.status_code == 501, r.text
        assert fake.calls == []


def test_picker_headless_linux_fails_fast_without_spawning(
    tmp_path, monkeypatch
):
    fake = _fake_run({"stdout": "/should/not/run\n"})
    _patch_picker(
        monkeypatch,
        platform="linux",
        fake_run=fake,
        which_map={"zenity": "/usr/bin/zenity"},
    )
    monkeypatch.delenv("DISPLAY", raising=False)
    monkeypatch.delenv("WAYLAND_DISPLAY", raising=False)
    with _ctx(tmp_path) as (client, _app, _settings):
        r = client.post("/api/settings/library/pick")
        assert r.status_code == 501, r.text
        assert "No folder picker available" in r.json()["detail"]
        assert fake.calls == []

        # WAYLAND_DISPLAY alone also counts as a display server.
        monkeypatch.setenv("WAYLAND_DISPLAY", "wayland-1")
        r = client.post("/api/settings/library/pick")
        assert r.status_code == 200, r.text
        assert r.json()["path"] == "/should/not/run"
        assert len(fake.calls) == 1


def test_picker_timeout_is_502(tmp_path, monkeypatch):
    fake = _fake_run(
        raise_exc=subprocess.TimeoutExpired(cmd="zenity", timeout=180)
    )
    _patch_picker(
        monkeypatch,
        platform="linux",
        fake_run=fake,
        which_map={"zenity": "/usr/bin/zenity"},
    )
    with _ctx(tmp_path) as (client, _app, _settings):
        r = client.post("/api/settings/library/pick")
    assert r.status_code == 502, r.text
    assert "timed out" in r.json()["detail"]


# ------------------------------------------------------------------ library PATCH validation


def test_patch_library_rejects_inside_config_and_state(tmp_path):
    with _ctx(tmp_path) as (client, _app, settings):
        for bad in (
            settings.config_dir / "sub",
            settings.state_dir,
            settings.state_dir / "posters",
        ):
            r = client.patch(
                "/api/settings/library", json={"path": str(bad)}
            )
            assert r.status_code == 422, (bad, r.text)


def test_patch_library_rejects_existing_file(tmp_path):
    a_file = tmp_path / "a-file"
    a_file.write_bytes(b"x")
    with _ctx(tmp_path) as (client, _app, _settings):
        r = client.patch("/api/settings/library", json={"path": str(a_file)})
        assert r.status_code == 422, r.text
        assert "not a directory" in r.json()["detail"]


def test_patch_library_rejects_path_under_existing_file(tmp_path):
    a_file = tmp_path / "a-file"
    a_file.write_bytes(b"x")
    with _ctx(tmp_path) as (client, _app, settings):
        json_path = settings.config_dir / "settings.json"
        before = json_path.read_bytes() if json_path.exists() else None

        r = client.patch(
            "/api/settings/library", json={"path": str(a_file / "sub")}
        )
        assert r.status_code == 422, r.text
        assert "not a directory" in r.json()["detail"]
        after = json_path.read_bytes() if json_path.exists() else None
        assert after == before  # settings.json unchanged


def test_patch_library_symlink_loop_is_422_not_500(tmp_path):
    loop_a = tmp_path / "loop-a"
    loop_b = tmp_path / "loop-b"
    os.symlink(loop_b, loop_a)
    os.symlink(loop_a, loop_b)

    with _ctx(tmp_path, library_path=loop_a) as (client, _app, _settings):
        info_response = client.get("/api/settings")
        assert info_response.status_code == 200, info_response.text
        assert info_response.json()["library_info"] == {
            "exists": False,
            "is_dir": False,
            "free_bytes": None,
            "writable": False,
        }

        r = client.patch("/api/settings/library", json={"path": str(loop_a)})
        assert r.status_code == 422, r.text
        assert "cannot be resolved" in r.json()["detail"]


def test_patch_library_nul_path_is_422_not_500(tmp_path):
    with _ctx(tmp_path) as (client, _app, settings):
        json_path = settings.config_dir / "settings.json"
        before = json_path.read_bytes() if json_path.exists() else None

        r = client.patch(
            "/api/settings/library", json={"path": "bad\u0000path"}
        )
        assert r.status_code == 422, r.text
        assert "cannot be resolved" in r.json()["detail"]
        after = json_path.read_bytes() if json_path.exists() else None
        assert after == before  # settings.json unchanged


def test_get_library_info_nul_path_from_settings_json(tmp_path, monkeypatch):
    from app.main import create_app

    config_dir = tmp_path / "config"
    config_dir.mkdir()
    (config_dir / "settings.json").write_text(
        json.dumps({"CIRCLEFLIX_LIBRARY": "bad\u0000path"}), encoding="utf-8"
    )
    monkeypatch.delenv("CIRCLEFLIX_LIBRARY", raising=False)
    monkeypatch.delenv("CIRCLEFLIX_LIBRARY_PATH", raising=False)

    settings = Settings(
        db_path=tmp_path / "settings.db",
        config_dir=config_dir,
        state_dir=tmp_path / "state",
    )
    assert "\x00" in str(settings.library_path)  # json layer delivered it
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
            r = client.get("/api/settings")
            assert r.status_code == 200, r.text
            assert r.json()["library_info"] == {
                "exists": False,
                "is_dir": False,
                "free_bytes": None,
                "writable": False,
            }
    finally:
        app.dependency_overrides.clear()
        reset_engine()


def test_patch_library_rejects_unwritable_ancestor(tmp_path):
    if hasattr(os, "geteuid") and os.geteuid() == 0:
        pytest.skip("os.access always reports writable for root")
    rodir = tmp_path / "rodir"
    rodir.mkdir()
    rodir.chmod(0o555)
    try:
        with _ctx(tmp_path) as (client, _app, _settings):
            r = client.patch(
                "/api/settings/library",
                json={"path": str(rodir / "lib")},
            )
            assert r.status_code == 422, r.text
            assert "not writable" in r.json()["detail"]
    finally:
        rodir.chmod(0o755)


def test_patch_library_409_takes_precedence_over_validation(tmp_path):
    with _ctx(tmp_path) as (client, app, settings):
        worker = app.state.download_worker
        worker._active.add(999999)
        try:
            r = client.patch(
                "/api/settings/library",
                json={"path": str(settings.state_dir / "x")},
            )
            assert r.status_code == 409, r.text
        finally:
            worker._active.discard(999999)


# ------------------------------------------------------------------ rating sort


def _seed_rated_title(name, rating):
    session = get_session_factory()()
    try:
        title = Title(kind=TitleKind.TV, name=name, year=2020, rating=rating)
        session.add(title)
        session.commit()
        session.refresh(title)
        return title.id
    finally:
        session.close()


def test_titles_sort_rating_desc_nulls_last_name_tiebreak(client):
    _seed_rated_title("Beta Show", 7.5)
    _seed_rated_title("Alpha Show", None)
    _seed_rated_title("Gamma Show", 9.0)
    _seed_rated_title("Delta Show", 7.5)

    r = client.get("/api/titles?sort=rating_desc")
    assert r.status_code == 200, r.text
    names = [t["name"] for t in r.json()]
    assert names == ["Gamma Show", "Beta Show", "Delta Show", "Alpha Show"]


# ------------------------------------------------------------------ whole-title watched


def _seed_watched_episode(title_id, number, season=1, status=EpisodeStatus.AVAILABLE):
    session = get_session_factory()()
    try:
        episode = Episode(
            title_id=title_id,
            season_number=season,
            number=number,
            name=f"E{number}",
            filename=f"s{season}e{number}.mkv",
            file_url="http://ftp6.circleftp.net/x.mkv",
            status=status,
        )
        session.add(episode)
        session.commit()
        session.refresh(episode)
        return episode.id
    finally:
        session.close()


def test_title_watched_bulk_toggle_and_keep_next_once(client, monkeypatch):
    from app.api import library as library_api

    title_id = _seed_rated_title("Bulk Show", None)
    ep1 = _seed_watched_episode(title_id, 1, season=1)
    ep2 = _seed_watched_episode(
        title_id, 2, season=2, status=EpisodeStatus.DOWNLOADED
    )
    ep3 = _seed_watched_episode(title_id, 3, season=None)

    calls = []

    async def fake_keep_next(request, session, tid):
        calls.append(tid)

    monkeypatch.setattr(
        library_api, "_maybe_enqueue_next_for_title", fake_keep_next
    )

    r = client.post(
        f"/api/titles/{title_id}/watched", json={"watched": True}
    )
    assert r.status_code == 200, r.text
    assert r.json() == {"updated": 3, "watched": True}
    assert calls == [title_id]

    detail = client.get(f"/api/titles/{title_id}").json()
    by_id = {e["id"]: e for e in detail["episodes"]}
    assert all(by_id[e]["watched_at"] is not None for e in (ep1, ep2, ep3))
    assert by_id[ep2]["status"] == "downloaded"  # status untouched

    r = client.post(
        f"/api/titles/{title_id}/watched", json={"watched": False}
    )
    assert r.json() == {"updated": 3, "watched": False}
    assert calls == [title_id]  # hook does not fire on clear

    detail = client.get(f"/api/titles/{title_id}").json()
    by_id = {e["id"]: e for e in detail["episodes"]}
    assert all(by_id[e]["watched_at"] is None for e in (ep1, ep2, ep3))

    assert (
        client.post("/api/titles/9999/watched", json={"watched": True}).status_code
        == 404
    )
