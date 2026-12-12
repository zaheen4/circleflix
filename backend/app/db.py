from pathlib import Path
from typing import Iterator

from sqlalchemy import create_engine, event, inspect
from sqlalchemy.engine import Engine
from sqlalchemy.orm import DeclarativeBase, Session, sessionmaker

from app.config import Settings, migrate_legacy_state


class Base(DeclarativeBase):
    pass


_engine: Engine | None = None
_engine_url: str | None = None
_session_factory: sessionmaker[Session] | None = None


def _set_sqlite_pragmas(dbapi_connection, connection_record) -> None:
    cursor = dbapi_connection.cursor()
    try:
        cursor.execute("PRAGMA journal_mode=WAL")
        cursor.execute("PRAGMA foreign_keys=ON")
        cursor.execute("PRAGMA synchronous=NORMAL")
    finally:
        cursor.close()


def get_engine(settings: Settings | None = None) -> Engine:
    global _engine, _engine_url, _session_factory

    resolved = settings if settings is not None else Settings()
    url = resolved.database_url

    if _engine is not None and _engine_url == url:
        return _engine

    if _engine is not None:
        _engine.dispose()
        _engine = None
        _session_factory = None

    if str(resolved.db_path) != ":memory:":
        Path(resolved.db_path).expanduser().parent.mkdir(parents=True, exist_ok=True)

    engine = create_engine(url, connect_args={"check_same_thread": False})
    event.listen(engine, "connect", _set_sqlite_pragmas)
    _engine = engine
    _engine_url = url
    _session_factory = sessionmaker(bind=engine, expire_on_commit=False)
    return _engine


def get_session_factory(settings: Settings | None = None) -> sessionmaker[Session]:
    global _session_factory

    if settings is not None:
        get_engine(settings)
    elif _session_factory is None:
        get_engine()
    assert _session_factory is not None
    return _session_factory


def _ensure_download_speed_column(engine: Engine) -> None:
    """Additive migration: create_all never alters existing tables."""
    inspector = inspect(engine)
    if "download_jobs" not in inspector.get_table_names():
        return
    columns = {c["name"] for c in inspector.get_columns("download_jobs")}
    if "download_speed_bps" not in columns:
        with engine.begin() as conn:
            conn.exec_driver_sql(
                "ALTER TABLE download_jobs "
                "ADD COLUMN download_speed_bps INTEGER NOT NULL DEFAULT 0"
            )


def _ensure_metadata_columns(engine: Engine) -> None:
    """Additive migration for Majors-UX metadata fields (mirrors
    :func:`_ensure_download_speed_column`): ``create_all`` never alters
    existing tables, so add any missing column by guarded ALTER TABLE.
    Idempotent: columns already present are skipped."""
    additions: dict[str, dict[str, str]] = {
        "download_jobs": {
            "priority": "ALTER TABLE download_jobs ADD COLUMN priority INTEGER NOT NULL DEFAULT 0",
            "attempts": "ALTER TABLE download_jobs ADD COLUMN attempts INTEGER NOT NULL DEFAULT 0",
            "retry_at": "ALTER TABLE download_jobs ADD COLUMN retry_at DATETIME",
        },
        "titles": {
            "genres": "ALTER TABLE titles ADD COLUMN genres JSON NOT NULL DEFAULT '[]'",
            "rating": "ALTER TABLE titles ADD COLUMN rating FLOAT",
            "auto_download_next": "ALTER TABLE titles ADD COLUMN auto_download_next BOOLEAN NOT NULL DEFAULT 0",
        },
        "episodes": {
            "runtime_seconds": "ALTER TABLE episodes ADD COLUMN runtime_seconds INTEGER",
            "thumb_relpath": "ALTER TABLE episodes ADD COLUMN thumb_relpath VARCHAR",
        },
    }
    inspector = inspect(engine)
    tables = set(inspector.get_table_names())
    for table, columns in additions.items():
        if table not in tables:
            continue
        existing = {c["name"] for c in inspector.get_columns(table)}
        for column, ddl in columns.items():
            if column not in existing:
                with engine.begin() as conn:
                    conn.exec_driver_sql(ddl)


def _normalize_legacy_watched_status(engine: Engine) -> None:
    """Pre-fix rows may carry status='watched'; watched-ness now lives only
    in watched_at. Normalize every such row to 'available' (watched_at is
    preserved; rows with watched_at NULL were not watched either way).
    Idempotent: a second run matches no rows."""
    inspector = inspect(engine)
    if "episodes" not in inspector.get_table_names():
        return
    columns = {c["name"] for c in inspector.get_columns("episodes")}
    if "status" not in columns:
        return
    with engine.begin() as conn:
        conn.exec_driver_sql(
            "UPDATE episodes SET status='available' WHERE status='watched'"
        )


def init_db(settings: Settings | None = None) -> Engine:
    import app.models  # noqa: F401 - registers models on Base.metadata

    resolved = settings if settings is not None else Settings()
    # One-time legacy data/ copy must land before the engine opens the
    # state-dir database; a no-op for explicit/:memory: db paths.
    migrate_legacy_state(resolved)
    engine = get_engine(resolved)
    Base.metadata.create_all(engine)
    _ensure_download_speed_column(engine)
    _ensure_metadata_columns(engine)
    _normalize_legacy_watched_status(engine)
    return engine


def get_session() -> Iterator[Session]:
    session = get_session_factory()()
    try:
        yield session
    finally:
        session.close()


def open_session(settings: Settings | None = None) -> Session:
    return get_session_factory(settings)()


def reset_engine() -> None:
    global _engine, _engine_url, _session_factory

    if _engine is not None:
        _engine.dispose()
    _engine = None
    _engine_url = None
    _session_factory = None
