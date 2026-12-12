import pytest
from fastapi.testclient import TestClient

from app.config import Settings
from app.db import get_session, get_session_factory, init_db, reset_engine
from app.main import create_app


@pytest.fixture(autouse=True)
def _isolate_config_state_dirs(tmp_path, monkeypatch):
    """Settings() defaults must resolve config/state dirs under tmp, never
    the developer's real ~/.config / ~/.local/state (or a repo .env)."""
    monkeypatch.setenv("CIRCLEFLIX_CONFIG_DIR", str(tmp_path / "config"))
    monkeypatch.setenv("CIRCLEFLIX_STATE_DIR", str(tmp_path / "state"))
    # Existing worker-completion tests must not pop real desktop
    # notifications; notify tests override this explicitly per case.
    monkeypatch.setenv("CIRCLEFLIX_NOTIFICATIONS", "0")
    yield


@pytest.fixture(autouse=True)
def _clear_bridge_caches():
    """Module-level TTL caches must not leak between tests."""
    from app.scraper import posts as posts_module
    from app.scraper import resolver

    resolver._clear_index_cache()
    posts_module._clear_search_cache()
    yield
    resolver._clear_index_cache()
    posts_module._clear_search_cache()


@pytest.fixture()
def client(tmp_path):
    settings = Settings(
        db_path=tmp_path / "test.db",
        library_path=tmp_path / "library",
        # Hermetic: never resolve the developer .env TMDB key in tests
        # (TMDB-touching tests pass an explicit key + MockTransport).
        tmdb_api_key=None,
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
        with TestClient(app) as test_client:
            yield test_client
    finally:
        app.dependency_overrides.clear()
        reset_engine()
