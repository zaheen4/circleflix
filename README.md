<p align="center">
  <img src="packaging/assets/circleflix.png" width="128" alt="CircleFlix" />
</p>

<h1 align="center">CircleFlix</h1>

<p align="center">A local-first media library manager for movies and series downloaded from CircleFTP.</p>

<p align="center">
  <a href="https://github.com/zaheen4/circleflix/actions/workflows/ci.yml"><img alt="CI" src="https://github.com/zaheen4/circleflix/actions/workflows/ci.yml/badge.svg" /></a>
  <img alt="Latest release" src="https://img.shields.io/github/v/release/zaheen4/circleflix" />
  <img alt="License: MIT" src="https://img.shields.io/github/license/zaheen4/circleflix" />
  <img alt="Platforms: Windows | Linux" src="https://img.shields.io/badge/platforms-Windows%20%7C%20Linux-blue" />
</p>

Add a title in-app: search CircleFTP posts or paste a CircleFTP URL
(a direct folder link, or a `new.circleftp.net/content/<id>` page).
CircleFlix resolves the folder into seasons/episodes, enriches it with
TVmaze metadata (TMDB optional), downloads with aria2 into a
Jellyfin-compatible library layout, and tracks watched state and
Continue Watching. No accounts, no remote service: backend, database,
and library stay local — built for a battery-powered laptop, so idle
cost matters.

## Get started

Supported platforms: **Windows** and **Linux** (macOS is unsupported
in v1).

- **Windows:** download `CircleFlix-Setup-<version>.exe` from the
  [latest release](https://github.com/zaheen4/circleflix/releases/latest)
  (`CircleFlix-Portable-<version>-windows.zip` is the no-installer
  alternative) and run it — details in
  [INSTALL.md/Windows](INSTALL.md#windows). Releases are unsigned, so
  SmartScreen may warn on first run.
- **Linux:** from a checkout, run `bash packaging/linux/install.sh`
  (installs a systemd user service) — details in
  [INSTALL.md/Linux](INSTALL.md#linux).

Signed releases: currently unsigned — see the signing note near the
end of this document.

### Prerequisites

- **Nothing, for released binaries** — the app is a single Go binary
  (frontend embedded). To build from source you need Go 1.27+ and
  Node (for the frontend build `./run.sh` performs itself; it runs
  `npm ci` automatically the first time).
- **aria2c** — the download engine:
  `sudo pacman -S aria2` (Arch-based distributions; `apt install aria2` on Debian).
  The app **boots and browses fine without it**; downloads are
  unavailable (`POST /api/downloads` returns `503` with "aria2c is not
  installed …" guidance) until aria2 is installed. Set
  `CIRCLEFLIX_ARIA2C_PATH` if aria2c is not on `PATH`.

Optional metadata key:

- **TVmaze needs no key** (it is the primary source and works out of
  the box).
- **TMDB is an optional supplement.** Enable it by pasting a TMDB
  **Read Access Token** (the long Bearer JWT from TMDB account
  settings, starting `eyJ…`) into **Settings → Metadata**, or via the
  `CIRCLEFLIX_TMDB_API_KEY` environment variable / the `tmdb_api_key`
  field in `config.json`. A v3 API
  key (the short 32-character hex key) will **not** work: search here
  uses Bearer auth. With no key, TMDB contributes no candidates and
  nothing breaks.

### Run (from source)

```sh
cd circleflix
./run.sh            # stages+builds the frontend, builds the Go binary, serves http://localhost:18765
```

With the Linux installer, the server runs as a systemd **user**
service (`~/.config/systemd/user/circleflix.service`). The installer
does not enable linger; it checks the state and prints a reminder.
Run `sudo loginctl enable-linger $USER` once so the service starts at
boot, before login:

```sh
systemctl --user status circleflix      # state + recent log lines
systemctl --user restart circleflix     # restart (queue state preserved)
systemctl --user stop circleflix        # stop (then ./run.sh works again)
journalctl --user -u circleflix -f      # live logs
```

While the service runs, a manual `./run.sh` fails fast on the busy
port — stop the service first for a manual run. Idle CPU under the
service is the same ~0.1–0.2% as a manual launch.

`./run.sh` binds per Settings, default `127.0.0.1:18765`, port
**18765**. Precedence, highest first: OS environment variables
(`CIRCLEFLIX_*`) > `config.json` in the platform config directory >
built-in defaults. In-app Settings changes persist to `config.json`
(written mode `0600`). Pre-Go `.env`/`settings.json` files in the
config directory are **ignored** (a startup warning says so, and the
status endpoint reports them as `legacy_config_ignored`) — move any
value you still need into `config.json` or the environment.

- **LAN mode:** `./run.sh --lan` binds `0.0.0.0` for other devices on
  your network, with a startup warning: **no auth in v1 — anyone on
  the network can use the app**. Don't port-forward it. (Local
  file-open playback is off in LAN mode.) Use the literal IP
  (`http://192.168.x.x:18765`): `hostname.local` is unsupported by
  design (DNS-rebinding protection rejects mutating requests from
  non-loopback Origins/Hosts with `403`).
- **Port busy:** if 18765 is taken, the binary exits immediately with
  a clear bind error (fail-fast by design). Set a free `CIRCLEFLIX_PORT`
  environment variable or `"port"` in `config.json`; find the squatter
  with `ss -ltnp 'sport = :18765'`.

**Contents**

- [Get started](#get-started)
- [Features](#features)
- [Library layout](#library-layout)
- [Downloads and the speed limiter](#downloads-and-the-speed-limiter)
- [Browsing CircleFTP folders](#browsing-circleftp-folders)
- [CircleFTP bridge](#circleftp-bridge)
- [Queue control & automation](#queue-control--automation)
- [Watching (tracked playback)](#watching-tracked-playback)
- [Importing files you already have](#importing-files-you-already-have)
- [Removing a title](#removing-a-title)
- [Home, search and title pages](#home-search-and-title-pages)
- [Poster fallback & lazy enrichment](#poster-fallback--lazy-enrichment)
- [Settings page](#settings-page)
- [Battery behavior](#battery-behavior)
- [Backup](#backup)
- [Troubleshooting](#troubleshooting)
- [Design system](#design-system)
- [Navigation & links](#navigation--links)
- [Development](#development)
- [Privacy](#privacy)
- [Support](#support)
- [License](#license)

## Features

| Feature | What it does |
| --- | --- |
| Search & browse CircleFTP | Search posts in-app or browse folders directly, then add by URL. |
| Downloads | aria2 downloads with speed/concurrency limits, priorities, and auto-retry. |
| Library cleanup | Delete watched or unwatched downloaded files while keeping library entries and watch history. |
| Watched tracking | Mark episodes watched and keep a resume position per episode. |
| Tracked playback | VLC and mpv tracked playback, plus MPC when its web interface is enabled; progress tracking and resume. |
| Built-in browser player | Opt-in playback in the browser (episode row **More → Play in browser**) for browser-decodable files, with resume, subtitle/audio track selection, and progress saving. Needs `ffmpeg`/`ffprobe` (optional bundled Windows installer component, included in portable zips; distro package on Linux script installs). External players stay the default. |
| Continue Watching | Rotating billboard plus a Recently Watched row on Home. |
| Import existing files | Scan a local folder and move files you already have into the library. |
| Jellyfin-compatible layout | Files land in `TV/<Show> (<year>)/Season NN/…` naming Jellyfin picks up as-is. |
| Local-first | No accounts, no telemetry — backend, database, and library stay on your machine. |
| Near-zero idle cost | Event-driven worker and SSE updates; no polling loops when idle. |

### Screenshots

![CircleFlix home screen](packaging/assets/readme/home.png)

![CircleFlix downloads page](packaging/assets/readme/downloads.png)

Downloads page: queue and library storage in a two-column layout, with download limits in the rail.

![CircleFlix title page](packaging/assets/readme/title.png)

Title page: hero artwork and actions over episode rows with download and watched state.

Screenshots show a demo library with fictional titles and placeholder artwork.

## Library layout

Downloads land under `~/Videos/CircleLibrary` (override with
`CIRCLEFLIX_LIBRARY`) in Jellyfin-compatible naming:

```text
TV/<Show> (<year>)/Season NN/<episode filename>
Movies/<Movie> (<year>)/<movie filename>
```

Point Jellyfin at the same `~/Videos/CircleLibrary` root and it will
pick the files up as-is. Illegal filename characters are sanitized to
`_`; episode filenames from the source listing are otherwise kept.

### Storage warning

1080p TV is big: one season is roughly **40–54 GiB**; a full
44-episode series can reach about **172 GiB** (listing sizes are
estimates from the FTP pages). Check free space before queueing a
season. The guardrail rejects enqueueing more known bytes than the
library filesystem has free, with `409` showing both numbers (the API
detail carries raw byte counts; the UI shows them humanized, e.g.
"needs 167 GiB, free 82 GiB"), and the worker re-checks before every
start. Episodes with unknown sizes skip their own bytes in the
guardrail; their downloads still record the real total once aria2
reports it.

### Storage stats

`GET /api/library/stats` reports library bytes (actual sizes of
complete-download files inside the library), free/total disk space,
and title/downloaded/watched counts, plus watched-downloaded and
unwatched-downloaded file pools (count and bytes each). Home shows a
slim stats line with a usage bar above the library grid; the Downloads
page Library Storage card breaks library bytes down by those pools.

## Downloads and the speed limiter

Enqueue episodes from a title page (or `POST /api/downloads` with
episode ids). Progress streams live to the Downloads page over SSE:
snapshots go out only when a job changes (bytes/speed/status/error),
never on every poll. A subscriber that falls too far behind is dropped
and reconnects (via EventSource) with a fresh snapshot. On startup,
queued jobs from before a restart are re-enqueued automatically
(active jobs are demoted to queued and restarted). Pause/resume/
cancel/retry are per-job:

- **Cancel** puts the job in `error` ("cancelled by user" — no
  separate cancelled status) and makes the episode available and
  retryable again. The partial file and aria2 control file stay on
  disk, so a **retry resumes** where it left off; delete the partials
  manually to reclaim space.
- **Retry** resets the same job row and resumes via aria2's control
  file rather than starting over.

On the **Downloads page**, the *Download limits* panel controls, live
(applied to a running aria2 immediately, persisted to
`download-limits.json` in the state directory, and used as the
starting point next boot — env `CIRCLEFLIX_MAX_DOWNLOAD_KBPS` etc.
only seed the defaults):

- **Overall speed limit (KB/s):** `0` = unlimited, otherwise capped.
- **Concurrent downloads:** 1–4 (default 1).
- **Connections per file:** 1–16 (default 8).

### Downloads page

The Downloads page groups jobs into **Downloading** (active and
paused), **Queued**, and **Finished** (complete and error, newest
first). Each card shows artwork, the server-resolved
`Title — S01E02 name` heading, a status pill, a progress bar, and
speed/ETA/size/destination meta. Actions by state: Pause/Resume,
Cancel (ghost — partials stay resumable), Retry (danger) on errors,
and **Play** on completed jobs (launches your default player via the
same endpoint as episode rows). **Clear finished** (top right, only
when finished jobs exist) deletes finished job *rows* only —
downloaded files are never touched; use it to tidy test-download
history. On wide screens the page is two columns — the queue on the
left and a sticky rail on the right holding the **Library Storage**
card, the limits panel, and a link to Settings; below that width,
everything stacks storage-first, then queue, limits, and settings
link. The storage card shows library/free space with a
segmented usage bar (watched files in accent, unwatched downloaded
files in success green) and per-scope rows with **Delete** actions
that remove the loose files while keeping library entries and watch
history (episodes become re-downloadable). The limits panel's speed
presets (Unlimited / 2 / 5 / 10 MB/s) feed the same field as the manual
KB/s input. Download state is also visible in context: episode rows
show live progress with Pause/Resume/Retry inline, poster cards get a
thin bottom progress strip while downloading, and the Continue
Watching billboard switches to download progress while its episode
downloads — all from one shared SSE feed, no polling.

Downloaded episodes launch with **Play** (filled triangle) on
episode rows, the Continue Watching billboard/banners, and Up Next —
the old folder-style "Open" affordance is gone.

## Browsing CircleFTP folders

The **Browse** page (`/browse`) lists the grouped CircleFTP index roots
(`GET /api/sources/roots`: the live index-links tree, falling back to
an embedded grouped copy offline). Opening a root or subfolder lists
it via `GET /api/sources/list?url=…` (folders first, files after; the
URL is in the page's `?url=` parameter, so Back/refresh works). The
endpoint fetches only `http`/`https` URLs on `circleftp.net` or a
subdomain — anything else gets `400`, and upstream fetch failures
surface as `502` with the reason. Folder rows show the immediate
child count when the server provides one; drill rows indent by folder
depth. From any folder, **Add this folder** jumps to the Add page,
prefilled with that folder's URL, and auto-resolves it.

## CircleFTP bridge

The Add page has two tabs (**Search CircleFTP** | **Paste URL**; Paste is
the default when you arrive with `?url=` from Browse). Search queries the
site's own posts API (`GET /api/posts?searchTerm=…` on
`new.circleftp.net:5000`, via `GET /api/sources/search?q=…`) and lists
results with poster thumbnails (served same-origin via
`/api/sources/thumb`, so the politeness controls below apply), year, quality, type
(Series/Movie/Other) and categories. Picking a result feeds
`new.circleftp.net/content/<id>` into the normal resolve → preview →
quality → Add flow — no browser copy-paste needed.

Posts-API limits to know:

- The posts payload carries **no file sizes**. For posts-resolved
  folders CircleFlix best-effort fetches each distinct parent folder
  listing once (sequentially, at most 12 folders) and fills sizes by
  exact filename match; a folder that fails leaves sizes unknown —
  never fabricated.
- A post **may miss the newest season** (a post may list Seasons 1–3
  while the direct folder also has Season 4). Posts are the
  discovery index; a direct folder URL remains the complete source.
  `singleVideo` posts (content = one direct file link) resolve the same
  way, enriched from that file's parent folder.

Politeness (CircleFlix is a guest on someone else's server):

- Every CircleFTP fetch declares
  `User-Agent: CircleFlix/0.2 (personal local media organizer - sequential listing fetches)`
  and remains **sequential** — no parallel scraping, ever.
- All fetches (search, detail, enrichment, posters, listings) go through
  the guarded-redirect helper, which re-validates the circleftp
  allowlist on every redirect hop; `429`/`5xx` responses retry
  **once** after 2s.
- In-memory TTL caches: search results **5 minutes** (successful
  responses only, including empty lists; errors are not cached) and the
  index-links tree **1 hour** (successful live payloads only; the
  embedded fallback is never cached). Folder listings are **not** cached.

Poster fallback & duplicate awareness:

- If a `content/<id>` post is added/matched and no poster came from
  TMDB/TVmaze, the post's `/uploads` image is downloaded into
  `posters/circleftp-<id>.jpg` in the state directory (best-effort —
failures never fail
  the add/match).
- The resolve preview warns *"May already be in your library as … —
  adding will create a separate entry unless it's the same source"* when
  its suggested name+year matches an existing title (the hard duplicate
  guard itself is by external id / normalized `source_url` only, and
  also treats trailing-slash / scheme-or-host-case variants of an
  existing `source_url` as duplicates).

## Queue control & automation

The queue runs itself within your limits; you steer it:

- **Pause all / Resume all** (Downloads header) stop and restart the
  whole queue. The paused state persists across restarts; per-job
  pause still works too (the next queued job advances into the freed
  slot, as usual). Aggregate speed shows in the header while anything
  is downloading.
- **Queue order & priorities:** queued rows show their `#N in queue`
  position; the up/down arrows reprioritise them and the scheduler
  always starts the highest-priority queued job first.
- **Auto-retry:** transient failures (network errors, HTTP 5xx/429,
  timeouts) retry automatically up to 3 times with 30s / 2m / 10m
  backoff — the card shows the attempt count and next-try time.
  Permanent errors (404 etc.) stay manual via Retry.
- **Keep next episode ready:** the per-title *Auto-download next
  episode* switch (title page) keeps one unwatched episode buffered:
  marking an episode watched, finishing a download, or flipping the
  switch on automatically queues the next unwatched episode (also
  after tracked playback marks an episode watched) —
  respecting the space guardrail, battery pause, and your limits.
  Off by default; movies count as their own single episode.

## Watching (tracked playback)

**Play** on a downloaded episode launches your default player
(VLC via its HTTP interface, mpv via IPC, MPC via its web interface
when enabled in MPC's preferences — auto-detected, override with
`CIRCLEFLIX_PLAYER=auto|vlc|mpv|mpc|none`) from your saved position. While it
plays, the backend polls position every few seconds and persists
`progress_seconds` and the file's real runtime, so Continue Watching
shows true progress. At ≥92% the episode marks itself
watched; stopping early keeps the resume point. **Play season** /
**Play from here** hand the player the remaining downloaded episodes
as a playlist with the same per-episode tracking as it advances.
Any other player falls back to a plain launch, plus the manual
resume-position marker in the episode row's overflow menu. Home shows
a *Recently watched* row only when your data supports it; otherwise
the section is omitted.

## Importing files you already have

The **Import** page (`/import`) scans a local folder for video
files and moves them into the library:

- `POST /api/import/scan` (default `~/Downloads/Videos`, or the path you
  type) walks up to three levels deep, skipping hidden folders. Paths
  must resolve inside your home directory (`400` otherwise). Each file
  reports its parsed `SxxExx` tag and up to three suggested library
  episodes (same season/episode number plus title-token overlap with the
  filename/parent path).
- `POST /api/import/commit` takes exactly one target per file — an
  existing `episode_id` or a `new_movie` `{name, year}` — and moves
  the file into the Jellyfin layout (`TV/…/Season NN/…` via the
  download worker's path helper, or `Movies/<Name> (<year>)/…` for new
  movies), recording a complete download job and marking the episode
  downloaded. Destination-exists and other per-file problems return
  as per-item errors; the rest of the batch continues.

## Removing a title

Open **Remove from library** in a title page's hero **More** menu and
confirm: removal deletes its Title/Season/Episode/DownloadJob/Source
rows and unlinks its poster and backdrop artwork, but keeps
downloaded files by default. Tick *Also delete downloaded files* to
also unlink completed-download files — only files inside the library
folder are removed; anything resolving outside it is left alone.
Active downloads for the title are cancelled first, best-effort.

## Home, search and title pages

- **Billboard Continue Watching:** the first Continue Watching item is
  a full-width hero (key art, episode, one primary action — Open when
  that episode is downloaded, otherwise View title; the whole banner
  is clickable). The progress bar is **per-episode**:
  `progress_seconds / runtime_seconds` of the next unwatched episode
  (for a movie, that episode is the film itself). Runtime comes from
  TVmaze metadata — often the show average, not the exact file
  runtime — so the fraction is approximate. Titles added before
  runtime capture show the fallback "Resume at m:ss" until re-matched
  on their title page.
- **Global search:** the nav search box (or press `/`) searches your
  library and CircleFTP in one grouped panel. Library hits navigate to
  the title; CircleFTP hits open the Add-page preview modal for that
  post. `GET /api/search?q=…` powers it; Esc/outside-click closes.
  Remote failures degrade to library-only results with a muted note.
- **Filters & sort:** library chips All/Unwatched/Downloaded and a sort
  select (Recently added, Top rated, A–Z, Year) sit beside the kind
  filter; `GET /api/titles?filter=…&sort=…` does the work server-side.
- **Episodes:** rows show a still image and runtime (`48m`) when
  metadata has them (re-match a title to backfill). **Up Next** (TV
  only) picks the first unwatched episode (downloaded preferred) with
  Open/Download/View actions. **More Like This** appears only when at
  least two other library titles share a genre.
- **Honest heroes:** title/billboard heroes use a real backdrop only
  when one exists (TMDB-sourced `backdrop_relpath`); otherwise the
  hero is a clean solid surface with the poster as artwork anchor —
  never a stretched poster. Adding a TMDB token (see Prerequisites)
  unlocks real backdrops; nothing else changes.
- **Typography:** Inter Variable is self-hosted/bundled (no webfont
  requests leave the machine); the billboard title uses a display
  size, section headings one consistent step.
- **Mobile nav:** under 768px a bottom tab bar (Home · Browse ·
  raised centre Add · Downloads with a live active-download badge ·
  Import) replaces the top links; the top bar keeps the wordmark and
  search. At 768px and up a sidebar replaces the top links (full labels
  at 1100px and up, icon rail below that). Content gets bottom padding
  so nothing hides behind the bar.

## Poster fallback & lazy enrichment

- **Fetch poster from CircleFTP:** on a title page with no poster, the
  button calls `POST /api/titles/{id}/poster-fallback`, which finds an
  exact name+year+type posts-API match and downloads its `/uploads`
  image locally (`posters/circleftp-<postid>.jpg` in the state
directory). Movies also
  auto-try once at add time. No match/failure leaves the poster empty
  (200 with nulls); the page never errors.
- **Lazy auto-enrichment:** opening a matched TV title whose metadata
  is incomplete (no genres/runtime/stills) triggers one background
  enrichment (`POST /api/titles/{id}/enrich` → 202), deduped and
  skipped while downloads are active or battery is <30% discharging.
  Stills download 4-at-a-time (bounded, shared client). Results appear
  on the next refetch after a one-shot 15s timer — no polling.
  Unmatched titles are never auto-matched; re-matching manually also
  backfills everything.

## Settings page

The **Settings** page (`/settings`) groups app configuration in one
place: **Playback** (detected player and tracked state; player mode
and path override, with a test action), **Library** (current path,
folder picker, change with restart-required notice; blocked while
downloads are active), **Metadata** (TMDB API key — write-only; the
page shows only whether one is configured), **Updates** (weekly
update-check toggle and manual check), a read-only **Downloads**
limits summary linking to the Downloads page, and **About** (version,
platform, config/state/log paths). Saved player, library, and TMDB
changes take effect at the next restart; the update toggle applies
immediately.

## Battery behavior

- **Idle is near-zero** (measured numbers below): the download worker
  blocks on an internal event when idle (never sleep-polls), and SSE
  sends only on actual job changes (no heartbeats).
- **aria2 runs only while downloading.** Spawned lazily on the first
  job, stopped as soon as the queue drains, and also stopped while
  jobs are battery-parked with nothing active (see below) — never
  kept alive indefinitely by deferred jobs.
- **Low-battery pause:** with `CIRCLEFLIX_PAUSE_ON_LOW_BATTERY` on
  (default), while on battery below 30% new downloads are **not
  started**. Parked jobs stay queued; aria2 stops if nothing else is
  active. Re-check parked jobs only at the next job event
  (enqueue/resume) after power returns — never by polling. This guard
  does not force-pause active downloads; pause them manually if
  needed.

### Idle power (measured 2026-12-22)

Measured on a Linux laptop on AC power: the Go binary started with
`--console` (update check disabled), **no browser tab and no HTTP
requests during the window** (readiness checked via the health
endpoint only), 40 s sample of the binary process every 5 s. CPU from
`/proc/<pid>/stat` (`utime`+`stime`, 100 ticks/s) and RSS from
`/proc/<pid>/status` `VmRSS`.

| Metric | Measured |
| --- | --- |
| CPU over 40 s idle | **0 ticks** (no measurable CPU; the worker blocks on an internal event and SSE sends only on actual job changes) |
| RSS | **19,964 KiB (≈19.5 MiB)**, constant across all samples; 20,028 KiB after one API request |

## Backup

Stop the server first — checkpointing the SQLite WAL files into the
main database file — then copy the files for your install type
(see the path tables in [INSTALL.md](INSTALL.md#windows) and
[INSTALL.md/Linux](INSTALL.md#where-files-live-linux)):

- **Windows installed:** state `%LOCALAPPDATA%\CircleFlix\circleflix.db`
  (titles, episodes, jobs, watch state), config
  `%APPDATA%\CircleFlix\config.json`, plus `download-limits.json`
  (optional; without it, limits fall back to `config.json`/defaults)
  and `posters\` (downloaded artwork) in the state folder.
- **Windows portable:** `<exe folder>\data\state\circleflix.db`,
  `<exe folder>\data\config.json`, plus `download-limits.json` and
  `posters\` under `<exe folder>\data\state\`.
- **Linux:** state `~/.local/state/circleflix/circleflix.db`, config
  `~/.config/circleflix/config.json`, plus `download-limits.json` and
  `posters/` in the state directory.
- **Dev checkout (`./run.sh`):** the same platform config/state
  directories as an installed app (a dev run sets no overrides). Set
  `CIRCLEFLIX_CONFIG_DIR` / `CIRCLEFLIX_STATE_DIR` to keep a
  checkout-local install instead. A pre-Go checkout's `data/`
  database still works: stop the old app, copy `data/circleflix.db`
  into the state directory, and start the new binary (schema upgrades
  run in place, with an automatic pre-migration snapshot kept under
  `<state dir>/backups/` — see INSTALL.md rollback). Pre-Go
  `data/settings.json` / `.env` files are not read (startup warns).

Before a schema upgrade the app also writes consistent snapshots to
`<state dir>/backups/pre-migration-<timestamp>-v<N>.db` (five newest
kept), so restoring an older database is a file copy — procedure in
[INSTALL.md](INSTALL.md#rollback--restore-a-backup).

Restore by putting the files back and starting the app again (dev
checkout: `./run.sh`).

## Troubleshooting

- **A host/mirror died mid-download.** The job errors and the episode
  becomes retryable. Re-resolve another mirror or paste a direct
  folder URL from a living `ftp*` host in Add — direct folder URLs are
  the most robust input.
- **`content/<id>` links:** these resolve via the posts API; file
  sizes enrich best-effort from parent folder listings (the storage
  guardrail can still miss episodes whose listing failed), and a post
  **may miss the latest season** (some posts list only earlier
  seasons). Prefer a direct folder URL — see *CircleFTP bridge* above.
- **Port busy:** intentional fail-fast with a clear bind error — see
  *Run* above.
- **`503` on download:** aria2c is not installed/found — your
  distribution's `aria2` package (see *Prerequisites*).
- **No TMDB candidates:** almost always the key format — you need the
  long Read Access Token (Bearer), not a v3 API key. TVmaze results
  should still appear without any key.

## Design system

All interactive controls go through two primitives in
`frontend/src/components/` — don't hand-roll button classes:

- **`Button`** — variants `primary` (amber), `secondary`, `ghost`,
  `danger`; sizes `md` (44px) and `sm` (44px on mobile, 36px desktop
  dense rows); built-in `loading` spinner + `aria-busy`; `to` renders
  a router link with identical styling. Press/focus/reduced-motion
  behaviour is defined once, here.
- **`SegmentedControl`** — the single segmented style (surface track,
  amber active pill) used by kind filters, library filter chips,
  season tabs and the Add-page tabs.

Button category semantics: Pause/Resume are always `secondary`;
Retry is always `danger` (danger-outlined); Cancel (download) is
`ghost` by design (tertiary — the partial file is retained and
resumable); `primary` is reserved for Open, View title (hero),
Download season, Add and Save. The hero-vs-row View title split
(`primary` on the Continue Watching billboard, `secondary` on banner
rows) is the one documented surface exception.

Rules that fall out of the primitives: every touch target is ≥44px on
mobile (icon-only buttons included; episode-row actions are the one
dense exception at row level), focus rings are the accent outline
everywhere, and class overrides passed to `Button` win via
`tailwind-merge`. Download progress is watched in context, not just
on the Downloads page: episode rows show bar/%/speed with Pause,
queued and error/Retry states inline; poster cards carry a thin
bottom progress strip while downloading; the Continue Watching
billboard switches to download progress while its episode downloads.
All of it reads one app-wide SSE feed (`LiveJobsProvider`); the
Downloads page remains the management surface for limits and history.

## Navigation & links

View state lives in the URL, so Back/Forward, refresh, and copied
links all reproduce the same view at any viewport width:

- **Home library:** `/?q=<search>&kind=tv|movie&filter=unwatched|downloaded&sort=rating_desc|az|year_desc|year_asc`
  (defaults omitted from the URL). Filter/search state survives a
  trip to a title page and back, scroll position included.
- **Title pages:** `/title/<id>?season=<n>&episode=<episodeId>&filter=downloaded|unwatched`.
  Switching season tab is a real history entry (Back returns to the
  previous season); an `episode=` deep link without a matching
  season derives the season from the episode itself and rewrites the
  param, so copied links always land on the highlighted row.
- **Add:** `/add?tab=url&url=<folderUrl>` auto-resolves the folder;
  `/add?post=<postId>` (global-search hits) opens the preview modal.
  The preview modal is a history entry: Back closes it in place
  (your search/results stay put), Forward reopens it, and Esc/Cancel
  dismisses it for good (no Forward resurrection). The resume-position
  and delete/remove confirm dialogs behave the same way — Back
  closes the dialog instead of leaving the page.
- **Browse:** `/browse?url=<folderUrl>` restores the exact folder on
  refresh/share; browser Back/Forward walk the folder depth.
- Unknown URLs render an in-app "Page not found" page inside the
  normal navigation chrome (never a bare framework error page).

## Development

```sh
go test ./...                                   # backend tests (offline, transports faked)
go test -race ./internal/...                    # race-detector pass (part of verify)
cd frontend && npm test                         # frontend tests (Vitest)
cd frontend && npm run dev                      # Vite dev server (proxies /api to :18765)
./scripts/verify.sh                             # full gate: format, vet, test, race, lint, frontend build+test
```

Tests are offline: fake or inject aria2 JSON-RPC/process spawn, HTTP
transports, and metadata clients. The one real-network check is
manual (see git history), never part of the suite.

Project process and history live in [CONTRIBUTING.md](CONTRIBUTING.md),
[CHANGELOG.md](CHANGELOG.md), and [AGENTS.md](AGENTS.md).

## Privacy

CircleFlix is local-first: no accounts, no telemetry; your library
and database stay on the machine. Network activity is limited to
requests you initiate — CircleFTP fetches (search, browse, downloads,
artwork), metadata lookups to TVmaze and (only with a configured TMDB
token) TMDB, and a weekly GitHub Releases check for new versions
(disable in Settings → Updates; it sends no library data). Third-party
services apply their own privacy policies:
[GitHub](https://docs.github.com/en/site-policy/privacy-policies/github-general-privacy-statement),
[TVmaze](https://www.tvmaze.com/privacy),
[TMDB](https://www.themoviedb.org/privacy-policy).

**Code signing.** Releases are currently unsigned; signed builds will
be adopted if the project is later admitted to the SignPath Foundation
program. Each release publishes SHA-256 checksums (`SHA256SUMS.txt`)
with GitHub build-provenance attestations.

## Support

- Questions and general discussion:
  [GitHub Discussions](https://github.com/zaheen4/circleflix/discussions).
- Bugs and feature requests:
  [open an issue](https://github.com/zaheen4/circleflix/issues/new/choose)
  — the templates ask for your version, platform, and logs with secrets
  removed.
- Vulnerabilities: please report privately via
  [GitHub security advisories](https://github.com/zaheen4/circleflix/security/advisories/new)
  (see [SECURITY.md](SECURITY.md)); do not open a public issue.

## License

CircleFlix is released under the MIT License — see [LICENSE](LICENSE).

