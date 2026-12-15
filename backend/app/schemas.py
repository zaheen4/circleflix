import json
from datetime import datetime
from typing import Literal

from pydantic import BaseModel, ConfigDict, Field, field_validator, model_validator

from app.models import DownloadJobStatus, EpisodeStatus, TitleKind


def _coerce_genres(value) -> list[str]:
    """Genres contract: always ``list[str]`` (never null). Legacy/JSON-text
    shapes (a stored ``'[]'`` string, ``None``) coerce to a list."""
    if value is None:
        return []
    if isinstance(value, str):
        text = value.strip()
        if not text:
            return []
        try:
            parsed = json.loads(text)
        except ValueError:
            return [text]
        if isinstance(parsed, list):
            return [str(item) for item in parsed if str(item).strip()]
        if parsed is None:
            return []
        return [str(parsed)]
    if isinstance(value, (list, tuple, set)):
        return [str(item) for item in value if item is not None and str(item).strip()]
    return [str(value)]


def _kind_value(kind) -> str:
    return str(getattr(kind, "value", kind) or "").strip().lower()


def metadata_complete_value(genres, kind, has_runtime: bool) -> bool:
    """Single-source completeness rule: genres non-empty AND (movie OR
    any episode runtime known). ``api/library.py`` delegates here with a
    precomputed ``has_runtime`` (grouped aggregate or one EXISTS query)
    instead of duplicating the genre/kind logic."""
    if not _coerce_genres(genres):
        return False
    kind_text = _kind_value(kind)
    if kind_text == "movie" or kind_text.endswith(".movie"):
        return True
    return bool(has_runtime)


def metadata_complete_from(genres, kind, episodes) -> bool:
    """True iff genres non-empty AND (movie OR an episode has runtime)."""
    if episodes is None:
        return metadata_complete_value(genres, kind, False)
    has_runtime = False
    for episode in episodes:
        if isinstance(episode, dict):
            if episode.get("runtime_seconds") is not None:
                has_runtime = True
                break
        elif getattr(episode, "runtime_seconds", None) is not None:
            has_runtime = True
            break
    return metadata_complete_value(genres, kind, has_runtime)


def _episode_value(episode, attr):
    if isinstance(episode, dict):
        return episode.get(attr)
    try:
        return getattr(episode, attr, None)
    except Exception:  # noqa: BLE001 - detached/partial episode objects
        return None


def watch_progress_fraction(episodes) -> float:
    """Single-source watch progress: per episode 1.0 when watched, else
    clamp(progress/runtime, 0, 1) when both are known and progress > 0,
    else 0.0; summed over total episodes (0.0 when there are none).
    Accepts ORM episodes or plain dicts. The grouped SQL aggregate in
    ``api/library.py`` mirrors this formula exactly."""
    if episodes is None:
        return 0.0
    try:
        episode_list = list(episodes)
    except TypeError:
        return 0.0
    total = len(episode_list)
    if total == 0:
        return 0.0
    contributions = 0.0
    for episode in episode_list:
        if _episode_value(episode, "watched_at") is not None:
            contributions += 1.0
            continue
        try:
            runtime = float(_episode_value(episode, "runtime_seconds") or 0)
            progress = float(_episode_value(episode, "progress_seconds") or 0)
        except (TypeError, ValueError):
            continue
        if runtime > 0 and progress > 0:
            contributions += max(0.0, min(1.0, progress / runtime))
    fraction = contributions / total
    return max(0.0, min(1.0, fraction))


_TITLE_OUT_FIELDS = (
    "id",
    "kind",
    "name",
    "year",
    "synopsis",
    "genres",
    "rating",
    "poster_relpath",
    "backdrop_relpath",
    "tvmaze_id",
    "tmdb_id",
    "source_url",
    "auto_download_next",
    "created_at",
)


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
    genres: list[str] = Field(default_factory=list)
    rating: float | None = None
    poster_relpath: str | None = None
    backdrop_relpath: str | None = None
    tvmaze_id: int | None = None
    tmdb_id: int | None = None
    source_url: str | None = None
    auto_download_next: bool = False
    # Episode aggregates. List/detail serializers compute these in one
    # grouped pass (library.py); the before-validator below also derives
    # them from a loaded ``episodes`` relation for direct ORM validates
    # (e.g. unified search). Defaults keep partial payloads valid.
    watched_episodes: int = 0
    total_episodes: int = 0
    downloaded_episodes: int = 0
    last_watched_at: datetime | None = None
    # Always present; computed by list/detail serializers via the shared
    # ``watch_progress_fraction`` helper (SQL aggregate mirrors it), and
    # derived by the before-validator from a loaded episodes relation.
    watch_progress_fraction: float = 0.0
    created_at: datetime
    # Always present in serialized output. Callers that already know the
    # episode-runtime answer (list/home/detail in library.py) pass it
    # explicitly; the before-validator below derives it from an ORM
    # title's genres/kind/episodes otherwise.
    metadata_complete: bool = False

    @field_validator("genres", mode="before")
    @classmethod
    def _genres_never_null(cls, value) -> list[str]:
        return _coerce_genres(value)

    @field_validator("auto_download_next", mode="before")
    @classmethod
    def _auto_download_next_never_null(cls, value) -> bool:
        return bool(value)

    @model_validator(mode="before")
    @classmethod
    def _fill_metadata_complete(cls, data):
        if isinstance(data, dict):
            filled = dict(data)
            if filled.get("metadata_complete") is None:
                filled["metadata_complete"] = metadata_complete_from(
                    filled.get("genres"), filled.get("kind"), filled.get("episodes")
                )
            if filled.get("watch_progress_fraction") is None and (
                filled.get("episodes") is not None
            ):
                filled["watch_progress_fraction"] = watch_progress_fraction(
                    filled.get("episodes")
                )
            return filled
        if isinstance(data, BaseModel):
            # Already validated (e.g. a TitleOut built with an explicit
            # value): keep it verbatim.
            return data
        values = {field: getattr(data, field, None) for field in _TITLE_OUT_FIELDS}
        try:
            episodes = getattr(data, "episodes", None)
        except Exception:  # noqa: BLE001 - detached/expired ORM object
            episodes = None
        values["metadata_complete"] = metadata_complete_from(
            values.get("genres"), values.get("kind"), episodes
        )
        if episodes is not None:
            try:
                watched_ats = [getattr(ep, "watched_at", None) for ep in episodes]
                values["watched_episodes"] = sum(
                    1 for watcheda in watched_ats if watcheda is not None
                )
                values["total_episodes"] = len(episodes)
                values["downloaded_episodes"] = sum(
                    1
                    for ep in episodes
                    if str(
                        getattr(
                            getattr(ep, "status", None),
                            "value",
                            getattr(ep, "status", None),
                        )
                    )
                    == "downloaded"
                )
                present = [w for w in watched_ats if w is not None]
                values["last_watched_at"] = max(present) if present else None
                values["watch_progress_fraction"] = watch_progress_fraction(episodes)
            except Exception:  # noqa: BLE001 - partial relation data: defaults stand
                pass
        return values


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
    runtime_seconds: int | None = None
    thumb_relpath: str | None = None


def episode_code_from(season_number, number) -> str | None:
    """``S01E02``-style code; season/number each optional, never fabricated."""
    if season_number is not None and number is not None:
        return f"S{season_number:02d}E{number:02d}"
    if season_number is not None:
        return f"S{season_number:02d}"
    if number is not None:
        return f"E{number:02d}"
    return None


def _relation_value(obj, attr):
    """Attribute/key lookup on an ORM relation or plain dict; missing or
    detached relations read as ``None`` instead of raising."""
    if obj is None:
        return None
    if isinstance(obj, dict):
        return obj.get(attr)
    try:
        return getattr(obj, attr, None)
    except Exception:  # noqa: BLE001 - detached/expired ORM object
        return None


_DOWNLOAD_JOB_OUT_FIELDS = (
    "id",
    "episode_id",
    "title_id",
    "status",
    "dest_path",
    "bytes_downloaded",
    "total_bytes",
    "download_speed_bps",
    "error",
    "priority",
    "attempts",
    "retry_at",
    "created_at",
    "updated_at",
)


def _download_job_label_values(title, episode) -> dict:
    kind = _kind_value(_relation_value(title, "kind"))
    # Movies are seeded with season=1/number=1 (imports/downloads), so a
    # code would render a fabricated "S01E01"; a missing title gives no
    # kind to trust either, so both yield no code.
    if title is None or not kind or kind == "movie" or kind.endswith(".movie"):
        episode_code = None
    else:
        episode_code = episode_code_from(
            _relation_value(episode, "season_number"),
            _relation_value(episode, "number"),
        )
    return {
        "title_name": _relation_value(title, "name"),
        "episode_code": episode_code,
        "episode_name": _relation_value(episode, "name"),
        "thumb_relpath": (
            _relation_value(episode, "thumb_relpath")
            or _relation_value(title, "poster_relpath")
        ),
    }


class DownloadJobOut(BaseModel):
    """Frontend contract for a download job.

    aria2 internals never cross this boundary: aria2 ``tellStatus`` fields
    are translated to ``bytes_downloaded`` / ``total_bytes`` /
    ``download_speed_bps`` / ``status``, and the aria2 gid is not exposed.

    ``title_name`` / ``episode_code`` / ``episode_name`` are server-resolved
    display labels (downloads-v2), derived from the job's Title/Episode
    relations by the before-validator below; missing relations (e.g. an
    orphan job whose episode was deleted, ``episode_id`` NULL) yield
    ``None`` labels, never an error. ``episode_code`` is always ``None``
    for movie titles (and when the title is missing). ``thumb_relpath``
    is likewise server-resolved: the episode thumbnail when set, else
    the title poster, else ``None``.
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
    priority: int = 0
    # 1-based position among queued+paused jobs in scheduler order
    # (priority DESC, created_at ASC, id ASC); null for other statuses.
    # Computed by list/snapshot serializers (see download_job_to_out).
    queue_position: int | None = None
    attempts: int = 0
    retry_at: datetime | None = None
    created_at: datetime
    updated_at: datetime
    title_name: str | None = None
    episode_code: str | None = None
    episode_name: str | None = None
    thumb_relpath: str | None = None

    @model_validator(mode="before")
    @classmethod
    def _fill_label_fields(cls, data):
        if isinstance(data, dict):
            label_keys = (
                "title_name",
                "episode_code",
                "episode_name",
                "thumb_relpath",
            )
            if all(key in data for key in label_keys):
                return data
            filled = dict(data)
            labels = _download_job_label_values(
                filled.get("title"), filled.get("episode")
            )
            for key in label_keys:
                filled.setdefault(key, labels[key])
            return filled
        if isinstance(data, BaseModel):
            # Already validated (e.g. a DownloadJobOut returned by a worker
            # control method): keep it verbatim.
            return data
        values = {
            field: getattr(data, field, None) for field in _DOWNLOAD_JOB_OUT_FIELDS
        }
        try:
            title = getattr(data, "title", None)
        except Exception:  # noqa: BLE001 - detached/expired ORM object
            title = None
        try:
            episode = getattr(data, "episode", None)
        except Exception:  # noqa: BLE001 - detached/expired ORM object
            episode = None
        values.update(_download_job_label_values(title, episode))
        return values


def download_job_to_out(job, *, queue_position: int | None = None) -> DownloadJobOut:
    """The single DownloadJob serializer: REST create/list, worker job
    controls, and the SSE snapshot all build ``DownloadJobOut`` through
    here so every path emits the same shape (including label fields).
    Callers that know the full queued+paused ordering pass
    ``queue_position`` (see ``compute_queue_positions`` in the worker);
    single-job paths leave it null unless they compute it the same way."""
    out = DownloadJobOut.model_validate(job)
    if queue_position is not None:
        out.queue_position = queue_position
    return out


class ClearFinishedRequest(BaseModel):
    """POST /api/downloads/clear-finished body. ``statuses`` omitted/None
    defaults to complete+error; queued/active/paused values validate but
    are never deleted (see the endpoint). Unknown strings -> 422."""

    statuses: (
        list[Literal["complete", "error", "queued", "active", "paused"]] | None
    ) = None


class ClearFinishedOut(BaseModel):
    deleted: int


class DownloadLimitsOut(BaseModel):
    max_overall_download_limit_kbps: int = 0
    max_concurrent_downloads: int = 1
    connections_per_file: int = 8
    queue_paused: bool = False


class PauseAllOut(BaseModel):
    queue_paused: bool = True
    paused: int


class ResumeAllOut(BaseModel):
    queue_paused: bool = False
    resumed: int


class PriorityRequest(BaseModel):
    direction: Literal["up", "down"]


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
# library / watch-state API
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
    genres: list[str] = Field(default_factory=list)
    rating: float | None = None

    @field_validator("genres", mode="before")
    @classmethod
    def _genres_never_null(cls, value) -> list[str]:
        return _coerce_genres(value)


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


class PossibleDuplicateOut(BaseModel):
    title_id: int
    name: str


class ResolveOut(BaseModel):
    url: str
    kind_guess: str
    episode_count: int
    total_bytes: int | None = None
    folders: list[PreviewFolderOut] = []
    qualities: list[QualityTotalOut] = []
    unmatched_filenames: list[str] = []
    possible_duplicate: PossibleDuplicateOut | None = None


class PostSummaryOut(BaseModel):
    post_id: int
    name: str
    year: str | None = None
    quality: str | None = None
    type: str = ""
    image_url: str | None = None
    image_filename: str | None = None
    categories: list[str] = []


class PostSearchOut(BaseModel):
    results: list[PostSummaryOut] = []


class UnifiedSearchOut(BaseModel):
    """GET /api/search payload: library hits grouped apart from remote
    CircleFTP post hits. ``remote_error`` is set (and ``remote`` empty)
    when the upstream posts search failed — a remote outage never fails
    the whole search."""

    library: list[TitleOut] = []
    remote: list[PostSummaryOut] = []
    remote_error: str | None = None


class AddTitleRequest(BaseModel):
    source_url: str = Field(min_length=1)
    # Preferred quality (e.g. "1080p"): when given, only files whose parsed
    # quality equals it are imported; other qualities are ignored.
    quality: str | None = None
    metadata_candidate: MetadataCandidateOut | None = None


class MatchRequest(BaseModel):
    candidate: MetadataCandidateOut


class PosterFallbackOut(BaseModel):
    """POST /api/titles/{id}/poster-fallback outcome. Nulls = no poster."""

    poster_relpath: str | None = None
    source_post_id: int | None = None


class EnrichOut(BaseModel):
    """POST /api/titles/{id}/enrich outcome (always HTTP 202 when title
    exists and has a TVmaze match)."""

    status: Literal[
        "scheduled",
        "already_complete",
        "already_running",
        "skipped_busy",
        "skipped_battery",
    ]


class WatchedRequest(BaseModel):
    watched: bool


class TitlePatchRequest(BaseModel):
    """PATCH /api/titles/{id} body (currently only the auto-download-next
    toggle). ``auto_download_next`` is required so a partial/empty body
    cannot silently flip the setting."""

    auto_download_next: bool


class ProgressRequest(BaseModel):
    progress_seconds: int = Field(ge=0)


class PlaylistPlayRequest(BaseModel):
    """POST /api/playlists/play body: play the title's downloaded
    episodes from ``from_episode_id`` (inclusive) in season/episode
    order as one tracked player playlist."""

    title_id: int
    from_episode_id: int


class EpisodePatchRequest(BaseModel):
    season_number: int | None = Field(default=None, ge=0)
    number: int | None = Field(default=None, ge=0)


class ContinueWatchingOut(BaseModel):
    title: TitleOut
    episode: EpisodeOut
    # Mirrors episode.runtime_seconds; progress_fraction is
    # progress_seconds/runtime_seconds clamped to 0..1, null when the
    # runtime is unknown/0.
    runtime_seconds: int | None = None
    progress_fraction: float | None = None


class HomeOut(BaseModel):
    continue_watching: list[ContinueWatchingOut] = []
    recently_added: list[TitleOut] = []


# ---------------------------------------------------------------------------
# UX round: folder browse
# ---------------------------------------------------------------------------


class IndexRootOut(BaseModel):
    group: str
    name: str
    url: str


class SourceRootsOut(BaseModel):
    roots: list[IndexRootOut] = []


class FolderEntryOut(BaseModel):
    name: str
    url: str
    size_bytes: int | None = None
    is_dir: bool = False
    # Immediate-child count for dir entries when the listing was small
    # enough to count subdirs (see MAX_COUNTED_DIRS in api/sources.py);
    # None for files and for dirs in listings above that threshold.
    child_count: int | None = None


class FolderListOut(BaseModel):
    url: str
    entries: list[FolderEntryOut] = []


# ---------------------------------------------------------------------------
# UX round: stats / delete / bulk season watched
# ---------------------------------------------------------------------------


class LibraryStatsOut(BaseModel):
    library_bytes: int
    free_bytes: int
    total_bytes: int
    title_count: int
    downloaded_episodes: int
    watched_episodes: int
    # Watched+downloaded candidates (reclaimable pool): count = candidate
    # episodes; bytes = existing inside-library dest file sizes deduped
    # by resolved path (missing files count 0).
    watched_downloaded_bytes: int = 0
    watched_downloaded_count: int = 0
    # Unwatched+downloaded candidates (same rules, inverted partition).
    unwatched_downloaded_bytes: int = 0
    unwatched_downloaded_count: int = 0
    # Built-in player remux cache (state_dir/stream-cache): bytes on
    # disk right now and the configured cap; 0 when no cache exists.
    stream_cache_bytes: int = 0
    stream_cache_max_bytes: int = 0


class DeleteFilesRequest(BaseModel):
    """POST /api/library/delete-files body. `scope` partitions candidates
    by watched_at; title_id/season scope further (season scopes within
    the title and requires title_id; NULL season_number counts as
    season 1). Omit both for a global sweep."""

    scope: Literal["watched", "unwatched"]
    title_id: int | None = None
    season: int | None = None


class DeleteFilesOut(BaseModel):
    deleted_files: int
    freed_bytes: int
    skipped: int
    episode_ids: list[int] = []


class DeleteTitleOut(BaseModel):
    deleted: bool = True
    files_deleted: int = 0


class SeasonWatchedOut(BaseModel):
    updated: int
    watched: bool


# ---------------------------------------------------------------------------
# UX round: import existing local files
# ---------------------------------------------------------------------------


class ImportScanRequest(BaseModel):
    path: str | None = None


class ParsedEpisodeOut(BaseModel):
    season: int
    episode: int


class ImportSuggestionOut(BaseModel):
    episode_id: int
    title_id: int
    title_name: str
    season_number: int | None = None
    number: int | None = None
    file_url_filename: str = ""
    score: int = 0


class ImportScanItemOut(BaseModel):
    path: str
    size_bytes: int
    parsed_episode: ParsedEpisodeOut | None = None
    parent_name: str
    suggestions: list[ImportSuggestionOut] = []


class ImportScanOut(BaseModel):
    path: str
    items: list[ImportScanItemOut] = []


class NewMovieIn(BaseModel):
    name: str = Field(min_length=1)
    year: int | None = None


class ImportCommitItem(BaseModel):
    src_path: str
    episode_id: int | None = None
    new_movie: NewMovieIn | None = None

    @model_validator(mode="after")
    def _exactly_one_target(self):
        if (self.episode_id is None) == (self.new_movie is None):
            raise ValueError("exactly one of episode_id or new_movie must be provided")
        return self


class ImportCommitRequest(BaseModel):
    items: list[ImportCommitItem] = Field(min_length=1)


class ImportCommitResultOut(BaseModel):
    src_path: str
    ok: bool
    dest_path: str | None = None
    error: str | None = None


class ImportCommitOut(BaseModel):
    results: list[ImportCommitResultOut] = []


# ---------------------------------------------------------------------------
# In-app settings (player / library / TMDB key; persisted to settings.json)
# ---------------------------------------------------------------------------


class PlayerSettingsPatchRequest(BaseModel):
    """PATCH /api/settings/player body. `mode` omitted/null leaves the
    preference unchanged; `player_path` null (when the field is sent)
    clears the explicit path."""

    mode: str | None = None
    player_path: str | None = None


class LibrarySettingsPatchRequest(BaseModel):
    path: str


class TmdbSettingsPatchRequest(BaseModel):
    """Write-only TMDB key update; empty string clears it."""

    api_key: str


class PlayerTestRequest(BaseModel):
    mode: str | None = None
    player_path: str | None = None


class UpdateCheckSettingsPatchRequest(BaseModel):
    """PATCH /api/settings/update-check body: the weekly update-check
    opt-in flag (persisted to settings.json)."""

    enabled: bool


class SettingsDetectedOut(BaseModel):
    """GET /api/settings `detected` block: player discovery summary."""

    default_player: str | None = None
    tracked: bool = False
    binary: str | None = None
    source: str | None = None


class LibraryInfoOut(BaseModel):
    """Filesystem facts about the configured library path (read-only)."""

    exists: bool
    is_dir: bool
    free_bytes: int | None = None
    writable: bool


class SettingsOut(BaseModel):
    """GET /api/settings response. Read-only About fields (app_version,
    platform, config_dir, state_dir, log_file) are additive; the TMDB
    key itself is never included."""

    player_mode: str
    player_path: str | None = None
    detected: SettingsDetectedOut
    library_path: str
    library_info: LibraryInfoOut
    tmdb_configured: bool
    queue_paused: bool
    app_version: str
    platform: str
    config_dir: str
    state_dir: str
    log_file: str
