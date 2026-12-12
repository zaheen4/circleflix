"""Frontend dist resolution and serving: dev frontend/dist wins, packaged
app/_static is the fallback, neither existing resolves to None. Also pins
serve() bind/env behavior and packaged-layout serving end to end."""

import os
import sys

from fastapi.testclient import TestClient

import app.main as main_module
from app.config import Settings
from app.db import get_session, get_session_factory, init_db, reset_engine
from app.main import LAN_WARNING, _resolve_frontend_dist, create_app


def _point(monkeypatch, tmp_path, *, dev: bool, packaged: bool):
    dev_dir = tmp_path / "frontend-dist"
    packaged_dir = tmp_path / "_static"
    if dev:
        dev_dir.mkdir()
    if packaged:
        packaged_dir.mkdir()
    monkeypatch.setattr("app.main.FRONTEND_DIST", dev_dir)
    monkeypatch.setattr("app.main._PACKAGED_STATIC", packaged_dir)
    return dev_dir, packaged_dir


def test_dev_dist_wins_over_packaged_static(tmp_path, monkeypatch):
    dev_dir, _packaged_dir = _point(
        monkeypatch, tmp_path, dev=True, packaged=True
    )
    assert _resolve_frontend_dist() == dev_dir


def test_packaged_static_used_when_no_dev_dist(tmp_path, monkeypatch):
    _dev_dir, packaged_dir = _point(
        monkeypatch, tmp_path, dev=False, packaged=True
    )
    assert _resolve_frontend_dist() == packaged_dir


def test_no_dist_anywhere_resolves_none(tmp_path, monkeypatch):
    _point(monkeypatch, tmp_path, dev=False, packaged=False)
    assert _resolve_frontend_dist() is None


# --------------------------------------------------------------------- serve()


def _capture_serve_run(monkeypatch):
    captured = {}

    def fake_run(app, host=None, port=None, **kwargs):
        captured["app"] = app
        captured["host"] = host
        captured["port"] = port
        captured["kwargs"] = kwargs

    monkeypatch.setattr("app.main.uvicorn.run", fake_run)
    return captured


def _serve_env(monkeypatch, tmp_path):
    posters = tmp_path / "posters"
    monkeypatch.setattr(
        Settings, "posters_dir", property(lambda self, p=posters: p)
    )
    monkeypatch.setenv("CIRCLEFLIX_PORT", "18799")
    monkeypatch.setenv("CIRCLEFLIX_DB_PATH", str(tmp_path / "serve.db"))
    monkeypatch.setenv("CIRCLEFLIX_LIBRARY", str(tmp_path / "library"))
    # setenv (not delenv) so monkeypatch registers an undo entry even when
    # the variable starts absent; serve() overwriting it directly must not
    # leak LAN mode into later tests.
    monkeypatch.setenv("CIRCLEFLIX_LAN", "0")


def test_serve_lan_flips_env_binds_all_interfaces_and_warns(
    tmp_path, monkeypatch, capsys
):
    _serve_env(monkeypatch, tmp_path)
    monkeypatch.setattr(sys, "argv", ["circleflix", "--lan"])
    captured = _capture_serve_run(monkeypatch)

    try:
        main_module.serve()

        assert os.environ["CIRCLEFLIX_LAN"] == "1"
        assert captured["host"] == "0.0.0.0"
        assert captured["port"] == 18799
        assert LAN_WARNING in capsys.readouterr().err
        # Fresh app from post-flip settings, not the import-time module app.
        assert captured["app"] is not main_module.app
        assert captured["app"].state.settings.lan is True
        assert captured["app"].state.settings.port == 18799
    finally:
        os.environ.pop("CIRCLEFLIX_LAN", None)


def test_serve_without_lan_binds_loopback_without_warning(
    tmp_path, monkeypatch, capsys
):
    _serve_env(monkeypatch, tmp_path)
    monkeypatch.setattr(sys, "argv", ["circleflix"])
    captured = _capture_serve_run(monkeypatch)

    main_module.serve()

    assert os.environ["CIRCLEFLIX_LAN"] == "0"
    assert captured["host"] == "127.0.0.1"
    assert captured["port"] == 18799
    assert LAN_WARNING not in capsys.readouterr().err
    assert captured["app"] is not main_module.app
    assert captured["app"].state.settings.lan is False


# ------------------------------------------------------- packaged static serving


def _make_packaged_client(tmp_path, monkeypatch, static_dir):
    posters = tmp_path / "posters"
    monkeypatch.setattr(
        Settings, "posters_dir", property(lambda self, p=posters: p)
    )
    # Installed layout: no dev frontend/dist, frontend only in _static.
    monkeypatch.setattr("app.main.FRONTEND_DIST", tmp_path / "no-dev-dist")
    monkeypatch.setattr("app.main._PACKAGED_STATIC", static_dir)
    settings = Settings(
        db_path=tmp_path / "packaged.db",
        library_path=tmp_path / "library",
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
    return app


def test_packaged_static_serves_spa_assets_and_api_404(tmp_path, monkeypatch):
    static_dir = tmp_path / "_static"
    assets_dir = static_dir / "assets"
    assets_dir.mkdir(parents=True)
    index_html = '<html><body><div id="root">packaged-spa</div></body></html>'
    (static_dir / "index.html").write_text(index_html, encoding="utf-8")
    (assets_dir / "app.js").write_text(
        "console.log('packaged-asset');\n", encoding="utf-8"
    )
    app = _make_packaged_client(tmp_path, monkeypatch, static_dir)
    try:
        with TestClient(app) as client:
            root = client.get("/")
            assert root.status_code == 200, root.text
            assert root.text == index_html

            asset = client.get("/assets/app.js")
            assert asset.status_code == 200, asset.text
            assert "packaged-asset" in asset.text

            deep_link = client.get("/title/1")
            assert deep_link.status_code == 200, deep_link.text
            assert deep_link.text == index_html

            missing_api = client.get("/api/definitely-not-a-route")
            assert missing_api.status_code == 404
            assert missing_api.json() == {"detail": "Not Found"}
    finally:
        reset_engine()


def test_resolved_dir_without_index_returns_404_for_root_and_deep_links(
    tmp_path, monkeypatch
):
    # Pins current catch-all behavior: a resolved frontend dir with no
    # index.html falls through to a 404 (not an SPA shell) on / and on
    # deep links. Changing that behavior must update this test.
    static_dir = tmp_path / "_static"
    static_dir.mkdir()
    app = _make_packaged_client(tmp_path, monkeypatch, static_dir)
    try:
        with TestClient(app) as client:
            root = client.get("/")
            assert root.status_code == 404
            assert root.json() == {"detail": "Not Found"}

            deep_link = client.get("/title/1")
            assert deep_link.status_code == 404
            assert deep_link.json() == {"detail": "Not Found"}
    finally:
        reset_engine()
