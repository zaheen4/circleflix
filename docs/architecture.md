# Architecture

How CircleFlix is put together, for contributors and the curious.
User tasks live in the [User Guide](user-guide.md); settings in
[Configuration](configuration.md).

## Components

| Area | What it does |
| --- | --- |
| `cmd/circleflix` | Entry point: console/tray/`--background` modes, single-instance guard, bundled-component staging checks. |
| `internal/api` | HTTP API (library, downloads, playback, metadata, settings), embedded frontend serving, poster serving. |
| `internal/config` | Settings resolution: environment > `config.json` > defaults; platform and portable directories. |
| `internal/db` + `migrations/` | SQLite store (pure-Go driver, no CGO) and embedded, versioned schema migrations applied fail-closed at startup. |
| `internal/downloads` | aria2 client (authenticated local RPC), queue worker, live job snapshots, library migration job. |
| `internal/playback` | Player discovery and tracked-playback transports (VLC, mpv, MPC). |
| `internal/scraper` | CircleFTP client: posts API, folder listings, guarded redirects, caches. |
| `internal/metadata` | TVmaze/TMDB clients and artwork downloading. |
| `internal/streaming` | Browser-player remuxing and the bounded stream cache. |
| `internal/shell` | Tray/console lifecycle, rotation logging, notifications, restart handoff. |
| `frontend/` | React + Vite single-page app; built into `frontend/embed` and embedded in the binary. |
| `packaging/` | Windows installer/portable and Linux install scripts; pinned component fetcher. |

## Request flow

One process serves everything: the browser loads the embedded frontend,
which calls the JSON API on the same origin. Downloads run in a worker
goroutine driving aria2 over its local RPC interface; job and
tracked-playback changes are pushed to open pages as they happen (see
Live updates). Page data itself is refetched on navigation/focus —
there is no polling loop for library state.

## Security model

- **Loopback by default.** The server binds `127.0.0.1` unless LAN mode
  is enabled. LAN mode has **no authentication** — anyone on the
  network can use the app, including file operations — and local
  file-open playback is disabled there. Never port-forward it.
- **Host and origin guards.** In loopback mode, requests whose `Host`
  is not a loopback name are refused (DNS-rebinding resistance), and
  mutating requests with a foreign `Origin` are refused.
- **SSRF surface is fenced.** Archive fetches only follow redirects to
  CircleFTP hosts, re-validated on every hop. Download jobs validate
  their URL against the same allowlist before aria2 touches it.
  Metadata artwork downloads refuse non-public addresses (loopback,
  private, link-local, userinfo), including across redirects.
- **The download engine is authenticated.** aria2 runs loopback-only
  with a per-start random RPC secret kept in a `0600` config file —
  never in process arguments.
- **Secrets stay local.** `config.json` is written mode `0600`; settings
  responses never echo a configured API key. Database and log files
  are owner-only (`0600`).
- **Path containment.** Playback and file operations resolve inside
  the library folder; episode file lookup refuses destinations outside
  it.

## Upstream fetching

CircleFlix is a guest on the CircleFTP server, so fetches are bounded
and identifiable:

- CircleFTP archive fetches send `User-Agent: CircleFlix/0.2 (personal local media organizer - bounded listing fetches)`; metadata and update-check requests identify with their own `CircleFlix/<version>`-style agents.
- At most **4 requests in flight** for listing enrichment and folder
  child counts; at most **12 folders** are enriched per post.
- Search results cache for 5 minutes and the folder index for 1 hour
  (successful responses only); folder listings are not cached.
- `429`/`5xx` responses retry **once** after 2 seconds.
- Posts carry no file sizes, so sizes for post-resolved folders are
  filled by filename match against parent listings; failures leave
  sizes unknown rather than fabricated.

## Database and upgrades

- Schema migrations are embedded, versioned SQL files applied
  fail-closed at startup. Before migrating an existing database, a
  consistent snapshot is written to `<state>/backups/` (five newest
  kept; failure aborts the upgrade rather than risking the data).
- `PRAGMA quick_check` runs on every open.
- Opening a database newer than the binary knows opens **read-only**:
  browsing works, writes are refused with a plain explanation, and no
  migration or worker runs. Update to regain write access.
- Released migrations are never edited; data-format changes ship as
  new migrations. Committed per-version fixture databases under
  `testdata/upgrade/` are migrated to HEAD in tests asserting that
  data survives.

## Live updates and idle cost

Downloads and tracked-playback sessions push snapshots over a
server-sent events stream **only when something changes** — no
heartbeats, no polling. The one exception: while a tracked playback
session is active, the backend reads the player position every few
seconds to persist progress. Stopping playback ends that immediately.

Measured idle cost (2026-12-22; Linux laptop, AC power, no browser tab, update
check disabled, server started via `--console`, `/proc` sampled every
5 s over 40 s): **0 CPU ticks** and constant RSS of **19,964 KiB**
(≈19.5 MiB), rising only ~64 KiB after the first API request. The
download worker blocks on an internal event when idle, and aria2 runs
only while downloading.

## Playback

Player discovery resolves in order: explicit setting → OS default
association → `PATH` → standard install locations → bundled mpv beside
the executable. VLC (HTTP interface), mpv (control socket), and MPC
(web interface, when enabled in MPC) are **tracked**: startup position
is handed to the player, progress is read back while playing, and
≥92% watched marks the episode watched. Everything else launches
untracked.

The optional browser player streams a downloaded file as
full-timeline HLS: segment playlists are generated on demand from the
original (video segments copied, audio converted to AAC where the
browser needs it), with a converted MP4 fallback where HLS is
unsupported. Seek previews come from lazily generated storyboard
sprites (with per-slot frame fallback), all served from the bounded,
expiring stream cache — so native seeking, resume, and
subtitle/audio switching work in the page. Files the browser cannot
decode are refused up front with the external-player fallback.

## Testing

- **Go tests** are fully offline: HTTP transports, aria2, and metadata
  clients are faked or injected; handler tests run against in-process
  servers. The gate (`scripts/verify.sh`) includes vet, the race
  detector, Windows cross-build/vet, and lint.
- **Frontend tests** (Vitest + jsdom) pin logic: seek/HLS math,
  keyboard/gesture handling, formatting, and component contracts.
- **Browser smoke tests** (`e2e/`, Playwright) drive the built binary
  in a real browser: rendering, navigation, keyboard flow, narrow
  viewports, and plain error surfaces.
- **Parity fixtures** under `testdata/parity/` pin API shapes;
  **upgrade fixtures** under `testdata/upgrade/` pin data survival
  across schema versions.
