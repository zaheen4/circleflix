"""Update-check: version compare, state persistence, GET (no network),
POST with fake fetchers, startup 7-day gate, toggle persistence."""

import asyncio
import json
import time
from contextlib import contextmanager
from datetime import datetime, timedelta, timezone
from pathlib import Path

import httpx
import pytest
from fastapi.testclient import TestClient

import app.update_check as update_check
from app.config import Settings
from app.db import get_session, get_session_factory, init_db, reset_engine
from app.main import create_app


@pytest.fixture(autouse=True)
def _clean_update_env(monkeypatch):
    monkeypatch.delenv("CIRCLEFLIX_UPDATE_CHECK_ENABLED", raising=False)
    monkeypatch.delenv("CIRCLEFLIX_UPDATE_REPO", raising=False)
    monkeypatch.setattr(update_check, "current_version", lambda: "0.1.0")


@contextmanager
def _client_ctx(tmp_path, fetcher=None, **settings_kwargs):
    settings = Settings(
        db_path=tmp_path / "update.db",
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
    if fetcher is not None:
        app.state.update_check_fetcher = fetcher
    try:
        with TestClient(app) as client:
            yield client, app, settings
    finally:
        app.dependency_overrides.clear()
        reset_engine()


class FakeFetcher:
    def __init__(self, result=None, exc=None):
        self.result = result or {"latest_version": "0.2.0", "release_url": None}
        self.exc = exc
        self.calls = 0

    async def __call__(self):
        self.calls += 1
        if self.exc is not None:
            raise self.exc
        return dict(self.result)


def _wait_for(predicate, timeout=3.0):
    deadline = time.monotonic() + timeout
    while time.monotonic() < deadline:
        if predicate():
            return True
        time.sleep(0.05)
    return predicate()


def _state_path(settings):
    return Path(settings.state_dir) / "update-check.json"


def _seed_state(settings, latest="0.2.0", checked_at="2026-12-13T04:00:00+00:00"):
    path = _state_path(settings)
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text(
        json.dumps({"last_checked_at": checked_at, "latest_version": latest}),
        encoding="utf-8",
    )
    return path


@pytest.mark.parametrize(
    "latest,current,expected",
    [
        ("1.2.4", "1.2.3", True),
        ("1.2.3", "1.2.3", False),
        ("1.2.2", "1.2.3", False),
        ("v1.2.4", "1.2.3", True),
        ("1.2.3", "v1.2.3", False),
        ("1.10.0", "1.9.9", True),
        ("1.2", "1.2.0", False),
        ("1.2.1", "1.2", True),
        ("99.0.0", "0.1.0", True),
        ("0.2.0", "0.1.0", True),
        (None, "1.0.0", False),
        ("", "1.0.0", False),
        ("garbage", "0.1.0", False),
        ("1.0.0", "garbage", True),
    ],
)
def test_is_newer_version_table(latest, current, expected):
    assert update_check.is_newer_version(latest, current) is expected


def test_should_check_seven_day_gate():
    now = datetime(2026, 12, 13, 12, 0, tzinfo=timezone.utc)
    assert update_check.should_check({"last_checked_at": None}, now) is True
    assert update_check.should_check({"last_checked_at": "junk"}, now) is True
    six_days = (now - timedelta(days=6)).isoformat()
    seven_days = (now - timedelta(days=7)).isoformat()
    assert update_check.should_check({"last_checked_at": six_days}, now) is False
    assert update_check.should_check({"last_checked_at": seven_days}, now) is True
    future = (now + timedelta(days=1)).isoformat()
    assert update_check.should_check({"last_checked_at": future}, now) is False


def test_get_update_check_shape_no_network(tmp_path):
    fetcher = FakeFetcher()
    # Preseed a fresh check before entering the app so the startup gate is
    # not due; then any fetcher call could only come from the GET itself.
    checked_at = datetime.now(timezone.utc).isoformat()
    state_path = tmp_path / "state" / "update-check.json"
    state_path.parent.mkdir(parents=True, exist_ok=True)
    state_path.write_text(
        json.dumps({"last_checked_at": checked_at, "latest_version": "0.2.0"}),
        encoding="utf-8",
    )
    with _client_ctx(tmp_path, fetcher=fetcher) as (client, _app, settings):
        r = client.get("/api/settings/update-check")
        assert r.status_code == 200, r.text
        body = r.json()
        assert set(body) == {
            "enabled",
            "current_version",
            "latest_version",
            "update_available",
            "checked_at",
            "release_url",
        }
        assert body["enabled"] is True
        assert body["current_version"] == "0.1.0"
        assert body["latest_version"] == "0.2.0"
        assert body["update_available"] is True
        assert body["checked_at"] == checked_at
        assert body["release_url"].endswith("/releases/tag/v0.2.0")
        assert fetcher.calls == 0  # GET is computation-only


def test_get_update_check_never_checked(tmp_path):
    with _client_ctx(tmp_path) as (client, _app, _settings):
        body = client.get("/api/settings/update-check").json()
        assert body["latest_version"] is None
        assert body["update_available"] is False
        assert body["checked_at"] is None
        assert body["release_url"] is None


def test_post_check_newer_persists_state(tmp_path):
    fetcher = FakeFetcher(
        {"latest_version": "v0.2.0", "release_url": "https://example.test/r2"}
    )
    with _client_ctx(tmp_path, fetcher=fetcher) as (client, _app, settings):
        r = client.post("/api/settings/update-check/now")
        assert r.status_code == 200, r.text
        body = r.json()
        assert fetcher.calls >= 1
        assert body["latest_version"] == "0.2.0"
        assert body["update_available"] is True
        assert body["current_version"] == "0.1.0"
        assert body["release_url"] == "https://example.test/r2"
        assert "error" not in body
        assert body["checked_at"] is not None
        saved = json.loads(_state_path(settings).read_text(encoding="utf-8"))
        assert saved["latest_version"] == "0.2.0"
        assert saved["last_checked_at"] == body["checked_at"]


@pytest.mark.parametrize("latest,expected", [("0.0.9", False), ("0.1.0", False)])
def test_post_check_older_or_equal(tmp_path, latest, expected):
    fetcher = FakeFetcher({"latest_version": latest, "release_url": None})
    with _client_ctx(tmp_path, fetcher=fetcher) as (client, _app, _settings):
        body = client.post("/api/settings/update-check/now").json()
        assert body["latest_version"] == latest
        assert body["update_available"] is expected
        assert "error" not in body


def test_post_check_fetch_failure_keeps_latest(tmp_path):
    fetcher = FakeFetcher(exc=RuntimeError("network down"))
    with _client_ctx(tmp_path, fetcher=fetcher) as (client, _app, settings):
        _seed_state(settings, latest="0.2.0")
        r = client.post("/api/settings/update-check/now")
        assert r.status_code == 200, r.text
        body = r.json()
        assert body["latest_version"] == "0.2.0"  # unchanged
        assert body["update_available"] is True  # unchanged computation
        assert "network down" in body["error"]


def test_post_check_manual_works_when_disabled(tmp_path):
    fetcher = FakeFetcher()
    with _client_ctx(tmp_path, fetcher=fetcher, update_check_enabled=False) as (
        client,
        _app,
        settings,
    ):
        r = client.post("/api/settings/update-check/now")
        assert r.status_code == 200, r.text
        body = r.json()
        assert body["enabled"] is False
        assert body["latest_version"] == "0.2.0"
        saved = json.loads(_state_path(settings).read_text(encoding="utf-8"))
        assert saved["latest_version"] == "0.2.0"


def test_fetch_latest_release_http_error_and_malformed(tmp_path):
    settings = Settings(
        db_path=tmp_path / "x.db",
        state_dir=tmp_path / "state",
        config_dir=tmp_path / "config",
    )

    def handler_503(request):
        return httpx.Response(503, text="nope")

    async def run_with(handler):
        transport = httpx.MockTransport(handler)
        async with httpx.AsyncClient(transport=transport) as client:
            return await update_check.perform_check(settings, http_client=client)

    body = asyncio.run(run_with(handler_503))
    assert "error" in body and "503" in body["error"] or "Error" in body["error"]

    def handler_bad_json(request):
        return httpx.Response(
            200, text="{not json", headers={"content-type": "application/json"}
        )

    body = asyncio.run(run_with(handler_bad_json))
    assert body["latest_version"] is None
    assert "error" in body


def test_startup_skips_when_disabled(tmp_path):
    fetcher = FakeFetcher()
    with _client_ctx(tmp_path, fetcher=fetcher, update_check_enabled=False) as (
        client,
        _app,
        settings,
    ):
        assert client.get("/api/health").status_code == 200
        time.sleep(0.3)
        assert fetcher.calls == 0
        assert not _state_path(settings).exists()


def test_startup_runs_once_when_due(tmp_path):
    fetcher = FakeFetcher()
    with _client_ctx(tmp_path, fetcher=fetcher) as (client, _app, settings):
        assert client.get("/api/health").status_code == 200
        path = _state_path(settings)
        assert _wait_for(lambda: fetcher.calls >= 1 and path.exists())
        saved = json.loads(path.read_text(encoding="utf-8"))
        assert saved["latest_version"] == "0.2.0"
        assert saved["last_checked_at"] is not None


def test_startup_skips_when_checked_recently(tmp_path):
    fetcher = FakeFetcher()
    # Seed via a throwaway client first (state dir shared through tmp_path).
    with _client_ctx(tmp_path) as (_client, _app, settings):
        pass
    _seed_state(settings, checked_at=datetime.now(timezone.utc).isoformat())
    with _client_ctx(tmp_path, fetcher=fetcher) as (client, _app, _settings):
        assert client.get("/api/health").status_code == 200
        time.sleep(0.3)
        assert fetcher.calls == 0


def test_patch_toggle_persists_and_applies(tmp_path):
    with _client_ctx(tmp_path) as (client, _app, settings):
        r = client.patch("/api/settings/update-check", json={"enabled": False})
        assert r.status_code == 200, r.text
        assert r.json() == {"ok": True, "enabled": False, "restart_required": False}
        data = json.loads(
            (Path(settings.config_dir) / "settings.json").read_text(encoding="utf-8")
        )
        assert data["CIRCLEFLIX_UPDATE_CHECK_ENABLED"] is False
        assert Settings().update_check_enabled is False  # json layer round-trip
        body = client.get("/api/settings/update-check").json()
        assert body["enabled"] is False  # running singleton updated

        r = client.patch("/api/settings/update-check", json={"enabled": True})
        assert r.json()["enabled"] is True
        assert Settings().update_check_enabled is True


def test_enabled_env_and_json_layering(tmp_path, monkeypatch):
    monkeypatch.setenv("CIRCLEFLIX_UPDATE_CHECK_ENABLED", "false")
    assert Settings().update_check_enabled is False
    monkeypatch.delenv("CIRCLEFLIX_UPDATE_CHECK_ENABLED")
    config = tmp_path / "config"
    config.mkdir(parents=True, exist_ok=True)
    (config / "settings.json").write_text(
        json.dumps({"CIRCLEFLIX_UPDATE_CHECK_ENABLED": False}), encoding="utf-8"
    )
    assert Settings().update_check_enabled is False
