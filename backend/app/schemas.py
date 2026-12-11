from datetime import datetime
from typing import Literal

from pydantic import BaseModel, ConfigDict, Field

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
    """Frontend contract for a download job (Task 5/6).

    aria2 internals never cross this boundary: aria2 ``tellStatus`` fields
    are translated to ``bytes_downloaded`` / ``total_bytes`` /
    ``download_speed_bps`` / ``status``, and the aria2 gid is not exposed.
    """

    model_config = ConfigDict(from_attributes=True)

    id: int
    episode_id: int | None = None
    title_id: int
    status: DownloadJobStatus
    dest_path: str
    bytes_downloaded: int = 0
    total_bytes: int | None = None
    download_speed_bps: int = 0
    error: str | None = None
    created_at: datetime
    updated_at: datetime


class DownloadLimitsOut(BaseModel):
    max_overall_download_limit_kbps: int = 0
    max_concurrent_downloads: int = 1
    connections_per_file: int = 8


class DownloadLimitsUpdate(BaseModel):
    """Partial limits update; omitted fields keep their current values."""

    max_overall_download_limit_kbps: int | None = Field(default=None, ge=0)
    max_concurrent_downloads: int | None = Field(default=None, ge=1, le=4)
    connections_per_file: int | None = Field(default=None, ge=1, le=16)


class DownloadRequest(BaseModel):
    episode_ids: list[int] = Field(min_length=1)


class DownloadCreateOut(BaseModel):
    """POST /api/downloads response.

    ``estimated_bytes`` is the sum of known episode sizes, or ``null``
    when any queued episode's size is unknown (never a fabricated 0);
    unknown sizes skip the storage guardrail. ``free_bytes`` is the free
    space on the library filesystem at request time.
    """

    jobs: list[DownloadJobOut] = []
    estimated_bytes: int | None = None
    free_bytes: int


class SourceOut(BaseModel):
    model_config = ConfigDict(from_attributes=True)

    id: int
    title_id: int
    base_url: str
    host: str | None = None
    quality: str | None = None
    is_preferred: bool = False


# ---------------------------------------------------------------------------
# Task 4: library / watch-state API
# ---------------------------------------------------------------------------


class MetadataCandidateOut(BaseModel):
    """One metadata candidate, crossing the API in both directions.

    ``external_source`` is a ``Literal`` on purpose: the server interpolates
    it into poster filenames (``<source>-<id>.jpg``), so anything beyond
    ``"tvmaze"``/``"tmdb"`` (e.g. ``"../../evil"``) must fail validation.
    Used as the request type for match/add payloads and the response type
    for the candidates endpoint.
    """

    external_source: Literal["tvmaze", "tmdb"]
    external_id: int
    name: str
    year: int | None = None
    poster_url: str | None = None
    overview: str | None = None
    backdrop_url: str | None = None


class TitleDetailOut(TitleOut):
    """Detail view of a title: lightweight fields plus nested collections."""

    seasons: list[SeasonOut] = []
    episodes: list[EpisodeOut] = []
    sources: list[SourceOut] = []


class ResolveRequest(BaseModel):
    url: str = Field(min_length=1)


class PreviewEpisodeOut(BaseModel):
    filename: str
    file_url: str
    size_bytes: int | None = None
    quality: str | None = None
    season_number: int | None = None
    number: int | None = None
    matched: bool


class PreviewFolderOut(BaseModel):
    base_url: str
    host: str
    kind_guess: str
    season_number: int | None = None
    episodes: list[PreviewEpisodeOut] = []
    subfolders: list[str] = []
    unmatched_filenames: list[str] = []
    # Null when any file size is unknown (posts-API imports): never a
    # fabricated 0.
    total_bytes: int | None = None


class QualityTotalOut(BaseModel):
    quality: str | None = None
    episode_count: int
    total_bytes: int | None = None


class ResolveOut(BaseModel):
    url: str
    kind_guess: str
    episode_count: int
    total_bytes: int | None = None
    folders: list[PreviewFolderOut] = []
    qualities: list[QualityTotalOut] = []
    unmatched_filenames: list[str] = []


class AddTitleRequest(BaseModel):
    source_url: str = Field(min_length=1)
    # Preferred quality (e.g. "1080p"): when given, only files whose parsed
    # quality equals it are imported; other qualities are ignored.
    quality: str | None = None
    metadata_candidate: MetadataCandidateOut | None = None


class MatchRequest(BaseModel):
    candidate: MetadataCandidateOut


class WatchedRequest(BaseModel):
    watched: bool


class ProgressRequest(BaseModel):
    progress_seconds: int = Field(ge=0)


class EpisodePatchRequest(BaseModel):
    season_number: int | None = Field(default=None, ge=0)
    number: int | None = Field(default=None, ge=0)


class ContinueWatchingOut(BaseModel):
    title: TitleOut
    episode: EpisodeOut


class HomeOut(BaseModel):
    continue_watching: list[ContinueWatchingOut] = []
    recently_added: list[TitleOut] = []
