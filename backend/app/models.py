from datetime import datetime
from enum import Enum

from sqlalchemy import (
    BigInteger,
    Boolean,
    DateTime,
    Enum as SQLAlchemyEnum,
    Float,
    ForeignKey,
    Integer,
    JSON,
    String,
    Text,
    UniqueConstraint,
    func,
    text,
)
from sqlalchemy.orm import Mapped, mapped_column, relationship

from app.db import Base


def _enum_values(enum_cls):
    return SQLAlchemyEnum(
        enum_cls,
        native_enum=False,
        validate_strings=False,
        values_callable=lambda e: [member.value for member in e],
    )


class TitleKind(str, Enum):
    TV = "tv"
    MOVIE = "movie"


class EpisodeStatus(str, Enum):
    AVAILABLE = "available"
    QUEUED = "queued"
    DOWNLOADING = "downloading"
    DOWNLOADED = "downloaded"
    WATCHED = "watched"
    UNMATCHED = "unmatched"


class DownloadJobStatus(str, Enum):
    QUEUED = "queued"
    ACTIVE = "active"
    PAUSED = "paused"
    COMPLETE = "complete"
    ERROR = "error"


class Title(Base):
    __tablename__ = "titles"

    id: Mapped[int] = mapped_column(Integer, primary_key=True)
    kind: Mapped[TitleKind] = mapped_column(
        _enum_values(TitleKind), nullable=False, index=True
    )
    name: Mapped[str] = mapped_column(String, nullable=False, index=True)
    year: Mapped[int | None] = mapped_column(Integer, nullable=True)
    synopsis: Mapped[str | None] = mapped_column(Text, nullable=True)
    # JSON text in SQLite (SQLAlchemy JSON type); server_default keeps
    # raw legacy INSERTs that omit the column valid on fresh tables.
    genres: Mapped[list[str]] = mapped_column(
        JSON, default=list, server_default=text("'[]'"), nullable=False
    )
    rating: Mapped[float | None] = mapped_column(Float, nullable=True)
    poster_relpath: Mapped[str | None] = mapped_column(String, nullable=True)
    backdrop_relpath: Mapped[str | None] = mapped_column(String, nullable=True)
    tvmaze_id: Mapped[int | None] = mapped_column(Integer, nullable=True, index=True)
    tmdb_id: Mapped[int | None] = mapped_column(Integer, nullable=True, index=True)
    source_url: Mapped[str | None] = mapped_column(String, nullable=True)
    # Keep-next-episode-ready toggle (buffer fixed at 1 in v1).
    auto_download_next: Mapped[bool] = mapped_column(
        Boolean, default=False, server_default=text("0"), nullable=False
    )
    created_at: Mapped[datetime] = mapped_column(
        DateTime(timezone=True), server_default=func.now(), nullable=False
    )

    seasons: Mapped[list["Season"]] = relationship(
        back_populates="title", cascade="all, delete-orphan"
    )
    episodes: Mapped[list["Episode"]] = relationship(
        back_populates="title", cascade="all, delete-orphan"
    )
    download_jobs: Mapped[list["DownloadJob"]] = relationship(
        back_populates="title", cascade="all, delete-orphan"
    )
    sources: Mapped[list["Source"]] = relationship(
        back_populates="title", cascade="all, delete-orphan"
    )


class Season(Base):
    __tablename__ = "seasons"
    __table_args__ = (UniqueConstraint("title_id", "number", name="uq_seasons_title_number"),)

    id: Mapped[int] = mapped_column(Integer, primary_key=True)
    title_id: Mapped[int] = mapped_column(
        ForeignKey("titles.id", ondelete="CASCADE"), nullable=False, index=True
    )
    number: Mapped[int] = mapped_column(Integer, nullable=False)

    title: Mapped["Title"] = relationship(back_populates="seasons")


class Episode(Base):
    __tablename__ = "episodes"

    id: Mapped[int] = mapped_column(Integer, primary_key=True)
    title_id: Mapped[int] = mapped_column(
        ForeignKey("titles.id", ondelete="CASCADE"), nullable=False, index=True
    )
    season_number: Mapped[int | None] = mapped_column(Integer, nullable=True, index=True)
    number: Mapped[int | None] = mapped_column(Integer, nullable=True)
    name: Mapped[str | None] = mapped_column(String, nullable=True)
    airdate: Mapped[str | None] = mapped_column(String, nullable=True)
    filename: Mapped[str | None] = mapped_column(String, nullable=True)
    file_url: Mapped[str | None] = mapped_column(String, nullable=True)
    size_bytes: Mapped[int | None] = mapped_column(BigInteger, nullable=True)
    quality: Mapped[str | None] = mapped_column(String, nullable=True)
    host: Mapped[str | None] = mapped_column(String, nullable=True)
    status: Mapped[EpisodeStatus] = mapped_column(
        _enum_values(EpisodeStatus),
        default=EpisodeStatus.AVAILABLE,
        nullable=False,
        index=True,
    )
    watched_at: Mapped[datetime | None] = mapped_column(
        DateTime(timezone=True), nullable=True
    )
    progress_seconds: Mapped[int] = mapped_column(
        Integer, default=0, nullable=False
    )
    runtime_seconds: Mapped[int | None] = mapped_column(Integer, nullable=True)
    thumb_relpath: Mapped[str | None] = mapped_column(String, nullable=True)

    title: Mapped["Title"] = relationship(back_populates="episodes")
    download_jobs: Mapped[list["DownloadJob"]] = relationship(
        back_populates="episode", cascade="all, delete-orphan"
    )


class DownloadJob(Base):
    __tablename__ = "download_jobs"

    id: Mapped[int] = mapped_column(Integer, primary_key=True)
    episode_id: Mapped[int | None] = mapped_column(
        ForeignKey("episodes.id", ondelete="SET NULL"), nullable=True, index=True
    )
    title_id: Mapped[int] = mapped_column(
        ForeignKey("titles.id", ondelete="CASCADE"), nullable=False, index=True
    )
    url: Mapped[str] = mapped_column(String, nullable=False)
    dest_path: Mapped[str] = mapped_column(String, nullable=False)
    aria2_gid: Mapped[str | None] = mapped_column(String, nullable=True, index=True)
    status: Mapped[DownloadJobStatus] = mapped_column(
        _enum_values(DownloadJobStatus),
        default=DownloadJobStatus.QUEUED,
        nullable=False,
        index=True,
    )
    bytes_downloaded: Mapped[int] = mapped_column(
        BigInteger, default=0, nullable=False
    )
    total_bytes: Mapped[int | None] = mapped_column(BigInteger, nullable=True)
    # aria2 downloadSpeed, translated at the worker boundary (never
    # persisted under the aria2 name, never exposed to the frontend as-is).
    download_speed_bps: Mapped[int] = mapped_column(
        BigInteger, default=0, nullable=False
    )
    error: Mapped[str | None] = mapped_column(Text, nullable=True)
    # Scheduler priority: higher runs first (priority DESC, created_at
    # ASC, id ASC). Reorder rewrites queued/paused jobs to (n-i)*10.
    priority: Mapped[int] = mapped_column(
        Integer, default=0, server_default=text("0"), nullable=False
    )
    # Auto-retry bookkeeping (transient failures only, see worker
    # is_retryable_error): attempts counts scheduled retries (max 3),
    # retry_at is when the next automatic start becomes eligible.
    attempts: Mapped[int] = mapped_column(
        Integer, default=0, server_default=text("0"), nullable=False
    )
    retry_at: Mapped[datetime | None] = mapped_column(
        DateTime(timezone=True), nullable=True
    )
    created_at: Mapped[datetime] = mapped_column(
        DateTime(timezone=True), server_default=func.now(), nullable=False
    )
    updated_at: Mapped[datetime] = mapped_column(
        DateTime(timezone=True),
        server_default=func.now(),
        onupdate=func.now(),
        nullable=False,
    )

    episode: Mapped["Episode | None"] = relationship(back_populates="download_jobs")
    title: Mapped["Title"] = relationship(back_populates="download_jobs")


class Source(Base):
    __tablename__ = "sources"

    id: Mapped[int] = mapped_column(Integer, primary_key=True)
    title_id: Mapped[int] = mapped_column(
        ForeignKey("titles.id", ondelete="CASCADE"), nullable=False, index=True
    )
    base_url: Mapped[str] = mapped_column(String, nullable=False)
    host: Mapped[str | None] = mapped_column(String, nullable=True)
    quality: Mapped[str | None] = mapped_column(String, nullable=True)
    is_preferred: Mapped[bool] = mapped_column(
        Boolean, default=False, nullable=False
    )

    title: Mapped["Title"] = relationship(back_populates="sources")
