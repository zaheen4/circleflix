from datetime import datetime

from pydantic import BaseModel, ConfigDict

from app.models import DownloadJobStatus, EpisodeStatus, TitleKind


class HealthResponse(BaseModel):
    status: str
    port: int


class TitleOut(BaseModel):
    model_config = ConfigDict(from_attributes=True)

    id: int
    kind: TitleKind
    name: str
    year: int | None = None
    synopsis: str | None = None
    poster_relpath: str | None = None
    backdrop_relpath: str | None = None
    tvmaze_id: int | None = None
    tmdb_id: int | None = None
    source_url: str | None = None
    created_at: datetime


class SeasonOut(BaseModel):
    model_config = ConfigDict(from_attributes=True)

    id: int
    title_id: int
    number: int


class EpisodeOut(BaseModel):
    model_config = ConfigDict(from_attributes=True)

    id: int
    title_id: int
    season_number: int | None = None
    number: int | None = None
    name: str | None = None
    airdate: str | None = None
    filename: str | None = None
    file_url: str | None = None
    size_bytes: int | None = None
    quality: str | None = None
    host: str | None = None
    status: EpisodeStatus
    watched_at: datetime | None = None
    progress_seconds: int = 0


class DownloadJobOut(BaseModel):
    model_config = ConfigDict(from_attributes=True)

    id: int
    episode_id: int | None = None
    title_id: int
    url: str
    dest_path: str
    aria2_gid: str | None = None
    status: DownloadJobStatus
    bytes_downloaded: int = 0
    total_bytes: int | None = None
    error: str | None = None
    created_at: datetime
    updated_at: datetime


class SourceOut(BaseModel):
    model_config = ConfigDict(from_attributes=True)

    id: int
    title_id: int
    base_url: str
    host: str | None = None
    quality: str | None = None
    is_preferred: bool = False
