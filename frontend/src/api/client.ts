// Typed API client. Interfaces mirror backend/app/schemas.py exactly
// (snake_case JSON fields preserved); enums mirror backend/app/models.py.

export type TitleKind = "tv" | "movie";

export type EpisodeStatus =
  | "available"
  | "queued"
  | "downloading"
  | "downloaded"
  | "watched"
  | "unmatched";

export type DownloadJobStatus =
  | "queued"
  | "active"
  | "paused"
  | "complete"
  | "error";

export interface HealthResponse {
  status: string;
  port: number;
}

export interface TitleOut {
  id: number;
  kind: TitleKind;
  name: string;
  year: number | null;
  synopsis: string | null;
  // Additive fields; optional so the UI tolerates older servers that
  // omit them.
  genres?: string[];
  rating?: number | null;
  // Queue+Streaming pinned aggregates (backend in parallel); optional so
  // the UI tolerates the pre-integration server (treat as false/0/null).
  auto_download_next?: boolean;
  watched_episodes?: number;
  total_episodes?: number;
  downloaded_episodes?: number;
  // Watch-progress aggregates; optional so the UI tolerates older
  // servers that omit them (treat as 0).
  watch_progress_fraction?: number;
  last_watched_at?: string | null;
  poster_relpath: string | null;
  backdrop_relpath: string | null;
  tvmaze_id: number | null;
  tmdb_id: number | null;
  source_url: string | null;
  created_at: string;
  // Always present in serialized output.
  // Required here; UI checks `=== false` so stale-cached payloads that
  // predate the field simply never trigger lazy enrichment.
  metadata_complete: boolean;
}

/** POST /api/titles/{id}/poster-fallback outcome. */
export interface PosterFallbackResult {
  poster_relpath: string | null;
  source_post_id: number | null;
}

/** POST /api/titles/{id}/enrich outcome. */
export type EnrichStatus =
  | "scheduled"
  | "already_complete"
  | "already_running"
  | "skipped_busy"
  | "skipped_battery";

export interface EnrichResult {
  status: EnrichStatus;
}

export interface SeasonOut {
  id: number;
  title_id: number;
  number: number;
}

export interface EpisodeOut {
  id: number;
  title_id: number;
  season_number: number | null;
  number: number | null;
  name: string | null;
  airdate: string | null;
  filename: string | null;
  file_url: string | null;
  size_bytes: number | null;
  quality: string | null;
  host: string | null;
  status: EpisodeStatus;
  watched_at: string | null;
  progress_seconds: number;
  // Additive fields; optional on older servers (see TitleOut).
  runtime_seconds?: number | null;
  thumb_relpath?: string | null;
}

export interface DownloadJobOut {
  id: number;
  episode_id: number | null;
  title_id: number;
  status: DownloadJobStatus;
  dest_path: string;
  bytes_downloaded: number;
  total_bytes: number | null;
  download_speed_bps: number;
  error: string | null;
  created_at: string;
  updated_at: string;
  // Server-resolved display labels; optional so the UI tolerates older
  // servers that omit them.
  title_name?: string | null;
  episode_code?: string | null;
  episode_name?: string | null;
  // Server-resolved artwork (episode thumb ?? title poster ?? null);
  // absent only on a pre-integration server payload (transition fallback).
  thumb_relpath?: string | null;
  // Queue+Streaming pinned fields (backend in parallel); optional so the
  // UI tolerates the pre-integration server, which omits them.
  priority?: number;
  queue_position?: number | null;
  attempts?: number;
  retry_at?: string | null;
}

/** POST /api/downloads/pause-all outcome (Queue+Streaming pinned). */
export interface PauseAllOut {
  queue_paused: boolean;
  paused: number;
}

/** POST /api/downloads/resume-all outcome (Queue+Streaming pinned). */
export interface ResumeAllOut {
  queue_paused: boolean;
  resumed: number;
}

/** POST /api/downloads/{id}/priority body (Queue+Streaming pinned). */
export type JobPriorityDirection = "up" | "down";

export interface SetJobPriorityRequest {
  direction: JobPriorityDirection;
}

/** PATCH /api/titles/{id} body (Queue+Streaming pinned). */
export interface TitlePatchRequest {
  auto_download_next?: boolean;
}

/** POST /api/downloads/clear-finished outcome (Downloads v2). */
export interface ClearFinishedOut {
  deleted: number;
}

export interface ClearFinishedRequest {
  statuses?: DownloadJobStatus[];
}

export interface DownloadLimitsOut {
  max_overall_download_limit_kbps: number;
  max_concurrent_downloads: number;
  connections_per_file: number;
  // Queue+Streaming pinned; absent on the pre-integration server.
  queue_paused?: boolean;
}

export interface DownloadLimitsUpdate {
  max_overall_download_limit_kbps?: number | null;
  max_concurrent_downloads?: number | null;
  connections_per_file?: number | null;
}

export interface DownloadRequest {
  episode_ids: number[];
}

export interface DownloadCreateOut {
  jobs: DownloadJobOut[];
  estimated_bytes: number | null;
  free_bytes: number;
}

export interface SourceOut {
  id: number;
  title_id: number;
  base_url: string;
  host: string | null;
  quality: string | null;
  is_preferred: boolean;
}

export interface MetadataCandidateOut {
  external_source: "tvmaze" | "tmdb";
  external_id: number;
  name: string;
  year: number | null;
  poster_url: string | null;
  overview: string | null;
  backdrop_url: string | null;
}

export interface TitleDetailOut extends TitleOut {
  seasons: SeasonOut[];
  episodes: EpisodeOut[];
  sources: SourceOut[];
}

export interface ResolveRequest {
  url: string;
}

export interface PreviewEpisodeOut {
  filename: string;
  file_url: string;
  size_bytes: number | null;
  quality: string | null;
  season_number: number | null;
  number: number | null;
  matched: boolean;
}

export interface PreviewFolderOut {
  base_url: string;
  host: string;
  kind_guess: string;
  season_number: number | null;
  episodes: PreviewEpisodeOut[];
  subfolders: string[];
  unmatched_filenames: string[];
  total_bytes: number | null;
}

export interface QualityTotalOut {
  quality: string | null;
  episode_count: number;
  total_bytes: number | null;
}

export interface PossibleDuplicateOut {
  title_id: number;
  name: string;
}

export interface ResolveOut {
  url: string;
  kind_guess: string;
  episode_count: number;
  total_bytes: number | null;
  folders: PreviewFolderOut[];
  qualities: QualityTotalOut[];
  unmatched_filenames: string[];
  possible_duplicate: PossibleDuplicateOut | null;
}

export interface PostSummaryOut {
  post_id: number;
  name: string;
  year: string | null;
  quality: string | null;
  type: string;
  image_url: string | null;
  image_filename: string | null;
  categories: string[];
}

export interface PostSearchOut {
  results: PostSummaryOut[];
}

/** GET /api/search payload: unified library + CircleFTP groups. */
export interface GlobalSearchOut {
  library: TitleOut[];
  remote: PostSummaryOut[];
  remote_error?: string | null;
}

export interface AddTitleRequest {
  source_url: string;
  quality?: string | null;
  metadata_candidate?: MetadataCandidateOut | null;
}

export interface MatchRequest {
  candidate: MetadataCandidateOut;
}

export interface WatchedRequest {
  watched: boolean;
}

export interface ProgressRequest {
  progress_seconds: number;
}

/** POST /api/episodes/{id}/play outcome: how playback was handed off. */
export type PlayMode = "vlc" | "mpv" | "fallback";

export interface PlayResult {
  mode: PlayMode;
  episode_id: number;
  resumed_from: number;
}

/** POST /api/playlists/play body (Queue+Streaming pinned). */
export interface PlaylistPlayRequest {
  title_id: number;
  from_episode_id: number;
}

/** POST /api/playlists/play outcome (Queue+Streaming pinned). */
export interface PlaylistPlayOut {
  mode: PlayMode;
  episode_ids: number[];
}

/** GET /api/playback/active session: a tracked vlc/mpv playback. */
export interface PlaybackSession {
  episode_id: number;
  player: "vlc" | "mpv";
  position_seconds: number;
  runtime_seconds: number | null;
  started_at: string;
  // Queue+Streaming pinned playlist fields; absent pre-integration.
  playlist_episode_ids?: number[];
  playlist_index?: number;
}

export interface PlaybackActiveOut {
  session: PlaybackSession | null;
}

/** One embedded media track (GET /api/playback/{episode_id}/tracks). */
export interface PlaybackTrackOut {
  index: number;
  codec: string;
  language: string | null;
  title: string | null;
  default: boolean;
  /** Subtitles only: whether the server can convert this track to WebVTT.
   * Optional for backward compat with pre-flag responses (treat absent
   * as convertible). */
  convertible?: boolean;
}

/** GET /api/playback/{episode_id}/tracks outcome. */
export interface PlaybackTracksOut {
  audio: PlaybackTrackOut[];
  subtitles: PlaybackTrackOut[];
  video_codec: string | null;
  container: string | null;
}

/** Background remux preparation outcome for browser playback. */
export interface PrepareStatusOut {
  state: string;
  percent: number | null;
  eta_seconds: number | null;
  error: string | null;
  native?: boolean;
}

export interface EpisodePatchRequest {
  season_number?: number | null;
  number?: number | null;
}

export interface ContinueWatchingOut {
  title: TitleOut;
  episode: EpisodeOut;
  // Additive fields; optional so the UI tolerates older servers,
  // which return neither field.
  runtime_seconds?: number | null;
  progress_fraction?: number | null;
}

export interface HomeOut {
  continue_watching: ContinueWatchingOut[];
  recently_added: TitleOut[];
}

export interface IndexRootOut {
  group: string;
  name: string;
  url: string;
}

export interface SourceRootsOut {
  roots: IndexRootOut[];
}

export interface FolderEntryOut {
  name: string;
  url: string;
  size_bytes: number | null;
  is_dir: boolean;
  // Per-folder immediate-child count when the backend provides it
  // (absent on current servers; rendered only when present).
  child_count?: number | null;
}

export interface FolderListOut {
  url: string;
  entries: FolderEntryOut[];
}

export interface LibraryStatsOut {
  library_bytes: number;
  free_bytes: number;
  total_bytes: number;
  title_count: number;
  downloaded_episodes: number;
  watched_episodes: number;
  // Delete-files reclaimable pools (backend in parallel); optional so
  // the UI tolerates the pre-integration server (treat undefined as 0).
  watched_downloaded_bytes?: number;
  watched_downloaded_count?: number;
  unwatched_downloaded_bytes?: number;
  unwatched_downloaded_count?: number;
  // Built-in player remux cache usage (optional/pre-integration safe).
  stream_cache_bytes?: number;
  stream_cache_max_bytes?: number;
}

/** POST /api/library/delete-files scope: watched or unwatched files. */
export type DeleteFilesScope = "watched" | "unwatched";

/** POST /api/library/delete-files body. */
export interface DeleteFilesRequest {
  scope: DeleteFilesScope;
  title_id?: number | null;
  season?: number | null;
}

/** POST /api/library/delete-files outcome. */
export interface DeleteFilesOut {
  deleted_files: number;
  freed_bytes: number;
  skipped: number;
  episode_ids: number[];
}

export interface DeleteTitleOut {
  deleted: boolean;
  files_deleted: number;
}

export interface SeasonWatchedOut {
  updated: number;
  watched: boolean;
}

export interface ImportScanRequest {
  path?: string | null;
}

export interface ParsedEpisodeOut {
  season: number;
  episode: number;
}

export interface ImportSuggestionOut {
  episode_id: number;
  title_id: number;
  title_name: string;
  season_number: number | null;
  number: number | null;
  file_url_filename: string;
  score: number;
}

export interface ImportScanItemOut {
  path: string;
  size_bytes: number;
  parsed_episode: ParsedEpisodeOut | null;
  parent_name: string;
  suggestions: ImportSuggestionOut[];
}

export interface ImportScanOut {
  path: string;
  items: ImportScanItemOut[];
}

export interface NewMovieIn {
  name: string;
  year: number | null;
}

export interface ImportCommitItem {
  src_path: string;
  episode_id?: number | null;
  new_movie?: NewMovieIn | null;
}

export interface ImportCommitRequest {
  items: ImportCommitItem[];
}

export interface ImportCommitResultOut {
  src_path: string;
  ok: boolean;
  dest_path: string | null;
  error: string | null;
}

export interface ImportCommitOut {
  results: ImportCommitResultOut[];
}

/** POST /api/titles/{id}/watched outcome (mirrors SeasonWatchedOut). */
export interface TitleWatchedOut {
  updated?: number;
  watched?: boolean;
}

/** In-app settings (backend api/settings.py). `restart_required` PATCHes
 * take effect on next server restart; the update-check toggle applies
 * immediately (restart_required=false). */
export type PlayerMode = "auto" | "vlc" | "mpv" | "mpc" | "none";

export interface DetectedPlayerOut {
  default_player: string | null;
  tracked: boolean;
  binary: string | null;
  source: string | null;
}

export interface LibraryInfoOut {
  // Additive backend fields; read defensively (either free-space spelling).
  exists?: boolean;
  free_bytes?: number | null;
  free_space_bytes?: number | null;
  writable?: boolean;
  is_writable?: boolean;
}

export interface SettingsOut {
  player_mode: string;
  player_path: string | null;
  detected: DetectedPlayerOut;
  library_path: string;
  library_info?: LibraryInfoOut;
  tmdb_configured: boolean;
  queue_paused: boolean;
  // About fields (additive backend fields; absent on older servers).
  app_version?: string;
  platform?: string;
  config_dir?: string;
  state_dir?: string;
  log_file?: string;
}

export interface LibraryPickOut {
  path: string | null;
  cancelled: boolean;
}

export interface PlayerSettingsUpdate {
  mode?: string | null;
  player_path?: string | null;
}

export interface PlayerSettingsPatchOut {
  ok: boolean;
  restart_required: boolean;
  player_mode: string | null;
  player_path: string | null;
}

export interface PlayerTestRequest {
  mode?: string | null;
  player_path?: string | null;
}

export interface PlayerTestOut {
  ok: boolean;
  binary: string | null;
  version_first_line: string | null;
  error: string | null;
}

export interface LibrarySettingsPatchOut {
  ok: boolean;
  restart_required: boolean;
  library_path: string;
}

export interface TmdbSettingsPatchOut {
  ok: boolean;
  restart_required: boolean;
  configured: boolean;
}

export interface UpdateCheckOut {
  enabled: boolean;
  current_version: string;
  latest_version: string | null;
  update_available: boolean;
  checked_at: string | null;
  release_url: string | null;
  error?: string;
}

export interface UpdateCheckPatchOut {
  ok: boolean;
  enabled: boolean;
  restart_required: boolean;
}

// Short aliases matching the brief's naming.
export type Title = TitleOut;
export type Season = SeasonOut;
export type Episode = EpisodeOut;
export type DownloadJob = DownloadJobOut;
export type DownloadLimits = DownloadLimitsOut;
export type Source = SourceOut;
export type MetadataCandidate = MetadataCandidateOut;
export type TitleDetail = TitleDetailOut;
export type HomePayload = HomeOut;

export class ApiError extends Error {
  readonly status: number;
  readonly detail: string;

  constructor(status: number, detail: string, message?: string) {
    super(message ?? detail);
    this.name = "ApiError";
    this.status = status;
    this.detail = detail;
  }
}

/**
 * Muted detail line for page-level load failures: the raw HTTP status,
 * shown under the plain-language heading. Undefined for
 * non-ApiError failures, whose message callers already phrase plainly.
 */
export function apiErrorDetail(error: unknown): string | undefined {
  return error instanceof ApiError
    ? `Request failed with status ${error.status}`
    : undefined;
}

function detailFromBody(body: unknown, fallback: string): string {
  if (body !== null && typeof body === "object" && "detail" in body) {
    const detail = (body as { detail: unknown }).detail;
    if (typeof detail === "string" && detail) {
      return detail;
    }
    if (Array.isArray(detail)) {
      // FastAPI validation errors: detail is a list of error objects.
      const messages = detail
        .map((item) => {
          if (item !== null && typeof item === "object" && "msg" in item) {
            return String((item as { msg: unknown }).msg);
          }
          return String(item);
        })
        .filter(Boolean);
      if (messages.length > 0) {
        return messages.join("; ");
      }
    }
    if (detail != null) {
      return String(detail);
    }
  }
  return fallback;
}

export async function api<T>(path: string, init?: RequestInit): Promise<T> {
  const headers = new Headers(init?.headers);
  if (init?.body != null && !headers.has("Content-Type")) {
    headers.set("Content-Type", "application/json");
  }

  const response = await fetch(path, { ...init, headers });

  if (!response.ok) {
    let detail = `Request failed with status ${response.status}`;
    let serverDetail: string | null = null;
    try {
      const body: unknown = await response.json();
      const parsed = detailFromBody(body, "");
      if (parsed) {
        serverDetail = parsed;
        detail = parsed;
      }
    } catch {
      // Non-JSON error body: keep the status-based fallback detail.
    }
    // Status-only failures carry an empty message so callers' plain
    // fallbacks ("Could not load downloads.") become the heading and the
    // raw status demotes to detail (see apiErrorDetail). Server detail
    // sentences stay the message (action errors keep their copy).
    throw new ApiError(response.status, detail, serverDetail ? undefined : "");
  }

  if (response.status === 204) {
    return undefined as T;
  }
  return (await response.json()) as T;
}

/**
 * Subscribe to download progress over SSE.
 *
 * Backend shape (GET /api/downloads/stream): each `data:` line is a JSON
 * array of DownloadJobOut objects (worker.snapshot()), sent initially and
 * then on every status/bytes change. No heartbeat messages.
 *
 * Returns an unsubscribe function that closes the EventSource.
 */
export function subscribeDownloads(
  onSnapshot: (jobs: DownloadJobOut[]) => void,
): () => void {
  const source = new EventSource("/api/downloads/stream");

  source.addEventListener("message", (event: MessageEvent<string>) => {
    try {
      const parsed: unknown = JSON.parse(event.data);
      if (Array.isArray(parsed)) {
        onSnapshot(parsed as DownloadJobOut[]);
      }
    } catch {
      // Ignore malformed payloads; the next snapshot will resync.
    }
  });

  return () => {
    source.close();
  };
}
