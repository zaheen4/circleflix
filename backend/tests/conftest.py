import pytest
from fastapi.testclient import TestClient

from app.config import Settings
from app.db import get_session, get_session_factory, init_db, reset_engine
from app.main import create_app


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
