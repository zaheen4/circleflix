"""Idle smoke test (Task 8): skipped unless RUN_IDLE_TEST=1.

Boots the app via TestClient (lifespan runs the download worker), waits
~2s with no jobs, and asserts the worker is idle (blocked on its queue,
not sleep-polling) and aria2 was never started. No network is used:
TestClient is in-process and aria2c only spawns on the first job.
"""

import os
import time

import pytest
from fastapi.testclient import TestClient

from app.config import Settings
from app.db import get_session, get_session_factory, init_db, reset_engine
from app.main import create_app

pytestmark = pytest.mark.skipif(
    os.environ.get("RUN_IDLE_TEST") != "1",
    reason="idle smoke test runs only with RUN_IDLE_TEST=1",
)


def test_app_idle_worker_blocked_and_aria2_not_running(tmp_path):
    settings = Settings(
        db_path=tmp_path / "idle.db",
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
    try:
        with TestClient(app) as client:
            assert client.get("/api/health").status_code == 200
            time.sleep(2)
            worker = app.state.download_worker
            assert worker.is_idle is True
            # Aria2Client exposes `running` (proc+http both set only while
            # spawned); the worker must not have started it while idle.
            assert getattr(worker.client, "running", False) is False
    finally:
        app.dependency_overrides.clear()
        reset_engine()
