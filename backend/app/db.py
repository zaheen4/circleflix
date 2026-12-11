from pathlib import Path
from typing import Iterator

from sqlalchemy import create_engine, event
from sqlalchemy.engine import Engine
from sqlalchemy.orm import DeclarativeBase, Session, sessionmaker

from app.config import Settings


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


def init_db(settings: Settings | None = None) -> Engine:
    import app.models  # noqa: F401 - registers models on Base.metadata

    engine = get_engine(settings)
    Base.metadata.create_all(engine)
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
