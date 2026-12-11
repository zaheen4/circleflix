"""Legacy episode-status normalization in init_db (Task 8 ruling 1).

Pre-fix rows may have episodes.status='watched'. The server no longer
assigns that status (watched-ness is watched_at only), so init_db must
normalize every status='watched' row to 'available' — preserving
watched_at — and be idempotent.
"""

from app.config import Settings
from app.db import get_engine, init_db, reset_engine


def _seed_legacy_rows(settings: Settings) -> None:
    engine = get_engine(settings)
    with engine.begin() as conn:
        conn.exec_driver_sql(
            "INSERT INTO titles (id, kind, name, year) "
            "VALUES (1, 'tv', 'Mr. Robot', 2015)"
        )
        conn.exec_driver_sql(
            "INSERT INTO episodes (id, title_id, season_number, number, name, "
            "status, watched_at, progress_seconds) VALUES "
            "(1, 1, 1, 1, 'eps1.0', 'watched', '2026-12-11 09:32:52', 0), "
            "(2, 1, 1, 2, 'eps2.0', 'watched', NULL, 0), "
            "(3, 1, 1, 3, 'eps3.0', 'available', NULL, 0)"
        )


def _episode_status_and_watched_at(settings: Settings, episode_id: int):
    engine = get_engine(settings)
    with engine.connect() as conn:
        row = conn.exec_driver_sql(
            "SELECT status, watched_at FROM episodes WHERE id = :id",
            {"id": episode_id},
        ).fetchone()
    return row[0], row[1]


def test_legacy_watched_status_normalized_to_available(tmp_path):
    settings = Settings(
        db_path=tmp_path / "legacy.db",
        library_path=tmp_path / "library",
    )
    try:
        init_db(settings)
        _seed_legacy_rows(settings)
        assert _episode_status_and_watched_at(settings, 1)[0] == "watched"

        init_db(settings)

        status, watched_at = _episode_status_and_watched_at(settings, 1)
        assert status == "available"
        assert watched_at is not None  # watched-ness preserved via watched_at

        status2, watched_at2 = _episode_status_and_watched_at(settings, 2)
        assert status2 == "available"  # normalized even with watched_at NULL
        assert watched_at2 is None

        status3, _ = _episode_status_and_watched_at(settings, 3)
        assert status3 == "available"

        # Second init_db is a no-op (idempotent).
        init_db(settings)
        status, watched_at = _episode_status_and_watched_at(settings, 1)
        assert status == "available"
        assert watched_at is not None
        assert _episode_status_and_watched_at(settings, 2) == ("available", None)
    finally:
        reset_engine()
