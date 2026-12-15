"""Mutating requests with a browser Origin are validated against
Host (DNS-rebinding / cross-origin protection). No Origin (curl/native/
tests) is allowed; GET is unaffected."""

from contextlib import contextmanager

from fastapi.testclient import TestClient

from app.config import Settings
from app.db import get_session, get_session_factory, init_db, reset_engine
from app.main import create_app


@contextmanager
def _app_client(tmp_path, *, lan=False):
    settings = Settings(
        db_path=tmp_path / "origin.db",
        library_path=tmp_path / "library",
        lan=lan,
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
            yield client
    finally:
        app.dependency_overrides.clear()
        reset_engine()


def _mutate(client, headers=None):
    # Endpoint logic answers 404 for the unknown episode when the request
    # passes the origin guard; a blocked request answers 403 instead.
    return client.post(
        "/api/downloads", json={"episode_ids": [99999]}, headers=headers or {}
    )


def test_evil_origin_and_host_post_403(tmp_path):
    with _app_client(tmp_path) as client:
        r = _mutate(client, {"Origin": "http://evil.com", "Host": "evil.com"})
        assert r.status_code == 403, r.text
        assert "detail" in r.json()


def test_mismatched_origin_vs_host_post_403(tmp_path):
    with _app_client(tmp_path) as client:
        r = _mutate(
            client,
            {"Origin": "http://127.0.0.1:18765", "Host": "evil.com"},
        )
        assert r.status_code == 403, r.text
        r = _mutate(
            client,
            {"Origin": "http://evil.com", "Host": "127.0.0.1:18765"},
        )
        assert r.status_code == 403, r.text


def test_no_origin_post_passes_guard(tmp_path):
    with _app_client(tmp_path) as client:
        r = _mutate(client)
        assert r.status_code == 404, r.text  # expected endpoint outcome


def test_same_origin_loopback_post_passes(tmp_path):
    with _app_client(tmp_path) as client:
        r = _mutate(
            client,
            {
                "Origin": "http://127.0.0.1:18765",
                "Host": "127.0.0.1:18765",
            },
        )
        assert r.status_code == 404, r.text


def test_dev_proxy_shape_post_passes(tmp_path):
    # Vite dev server on 5174 proxying to the backend on 18765: both ends
    # are loopback-class hosts, on different ports.
    with _app_client(tmp_path) as client:
        r = _mutate(
            client,
            {
                "Origin": "http://localhost:5174",
                "Host": "127.0.0.1:18765",
            },
        )
        assert r.status_code == 404, r.text


def test_lan_literal_private_ip_passes_only_when_lan_enabled(tmp_path):
    headers = {
        "Origin": "http://192.168.1.20:18765",
        "Host": "192.168.1.20:18765",
    }
    with _app_client(tmp_path, lan=True) as client:
        assert _mutate(client, headers).status_code == 404
    with _app_client(tmp_path / "off", lan=False) as client:
        assert _mutate(client, headers).status_code == 403


def test_lan_mismatched_port_post_403(tmp_path):
    # Both hostnames are allowed in LAN mode (same private IP), but the
    # netlocs differ and neither is loopback-class: the dev-proxy
    # exception must not apply. This is the final-clause decider case.
    with _app_client(tmp_path, lan=True) as client:
        r = _mutate(
            client,
            {
                "Origin": "http://192.168.1.20:5174",
                "Host": "192.168.1.20:18765",
            },
        )
        assert r.status_code == 403, r.text


def test_get_with_evil_origin_unaffected(tmp_path):
    with _app_client(tmp_path) as client:
        r = client.get(
            "/api/health",
            headers={"Origin": "http://evil.com", "Host": "evil.com"},
        )
        assert r.status_code == 200, r.text
