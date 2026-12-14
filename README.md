<p align="center">
  <img src="packaging/assets/circleflix.png" width="96" alt="CircleFlix" />
</p>

# CircleFlix

Personal local web app for managing CircleFTP series/movie downloads on
this machine (built for a battery-powered laptop, so idle cost matters).

Add a title by searching CircleFTP posts in-app or pasting a CircleFTP
URL (direct `ftp*`/`index*` folder links, or a
`new.circleftp.net/content/<id>` page). CircleFlix resolves
the folder listing into seasons/episodes, enriches it with metadata
(TVmaze first, TMDB optional), downloads files with aria2 into a
Jellyfin-compatible library layout, and tracks watched state /
Continue Watching. The nav search (or `/` key) searches your library
and CircleFTP together. There is no account system and no remote
service: the backend, database, and library all live locally.

## Install

Supported platforms: **Windows** and **Linux** (macOS is unsupported
in v1). For a packaged install, see [INSTALL.md](INSTALL.md):

- **Windows:** download `CircleFlix-Setup-<version>.exe` from the
  GitHub release (`CircleFlix-Portable-<version>.zip` is the
  no-installer alternative) — [INSTALL.md Windows](INSTALL.md#windows).
- **Linux:** run `packaging/linux/install.sh` from a checkout —
  [INSTALL.md Linux](INSTALL.md#linux).

The sections below this one are the developer checkout workflow
(`uv`, `run.sh`, services).

## Prerequisites

- **uv** — the only Python toolchain you need. `uv run …` creates and
  uses the project venv (Python ≥ 3.12) automatically.
- **Node 24** — only to build/run the frontend (`frontend/`). If
  `frontend/dist/` is missing, build it once (below); `./run.sh`
  serves the built frontend and does not build it for you.
- **aria2c** — the download engine:
  `sudo pacman -S aria2` (Arch-based distributions; `apt install aria2` on Debian).
  The app **boots and browses fine without it**, but downloads are
  unavailable: `POST /api/downloads` returns `503` with "aria2c is not
  installed …" guidance until aria2 is installed. Set
  `CIRCLEFLIX_ARIA2C_PATH` if aria2c lives off `PATH`.

Optional metadata key:

- **TVmaze needs no key** (it is the primary source and works out of
  the box).
- **TMDB is an optional supplement.** To enable it, paste a TMDB
  **Read Access Token** (the long Bearer JWT from TMDB account
  settings, starting `eyJ…`) into `.env` as `TMDB_API_KEY=…`. A v3 API
  key (the short 32-character hex key) will **not** work — TMDB search
  here uses Bearer auth. With no key set, TMDB simply contributes no
  candidates and nothing breaks.

## Run

```sh
cd circleflix
# first time only: build the frontend so ./run.sh can serve it
cd frontend && npm install && npm run build && cd ..

./run.sh            # http://localhost:18765
```

On this machine the server normally runs as a systemd **user**
service (`~/.config/systemd/user/circleflix.service`, linger enabled
so it starts at boot before login):

```sh
systemctl --user status circleflix      # state + recent log lines
systemctl --user restart circleflix     # restart (queue state preserved)
systemctl --user stop circleflix        # stop (then ./run.sh works again)
journalctl --user -u circleflix -f      # live logs
```

While the service is running, a manual `./run.sh` fails fast on the
busy port by design — stop the service first if you want the manual
process. Idle cost under the service measures the same ~0.1–0.2% CPU
as the manual launch.

`./run.sh` binds per Settings (shell env + project `.env`), default
`127.0.0.1:18765`, port **18765**. Copy `.env.example` to `.env` to
override port/library/limits/TMDB key; all settings use `CIRCLEFLIX_*`
env vars (see `.env.example`).

- **LAN mode:** `./run.sh --lan` binds `0.0.0.0` so other devices on
  your network can open it — with a startup warning, because there is
  **no auth in v1: anyone on the network can use the app**. Don't
  port-forward it. (Local file-open playback is disabled
  in LAN mode.) In LAN mode use the literal IP (`http://192.168.x.x:18765`) — `hostname.local` is not supported by design (DNS-rebinding protection: mutating requests from non-loopback Origins/Hosts are rejected with `403`).
- **Port busy:** if 18765 is taken, uvicorn exits immediately with a
  clear bind error. That fail-fast behavior is intentional — set a
  free `CIRCLEFLIX_PORT` in `.env` (find the squatter with
  `ss -ltnp 'sport = :18765'`).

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

1080p TV is big. For scale, one season of 1080p TV is roughly
(listing sizes are estimates from the FTP pages). One season is roughly
one season ≈ **40–54 GB**, the full 44-episode series ≈ **185 GB**
(172 GiB) — check free space before queueing a season. The storage guardrail exists for
exactly this: enqueueing more known-bytes than the library filesystem
has free is rejected with `409` showing both numbers
(the API detail carries raw byte counts; the UI displays them
humanized, e.g. "needs 167 GiB, free 82 GiB"), and the worker
re-checks before every single start. Episodes with unknown sizes skip
their own bytes in the guardrail (their download still records the
real total once aria2 reports it).

## Downloads and the speed limiter

Enqueue episodes from a title page (or `POST /api/downloads` with
episode ids). Progress streams live to the Downloads page over SSE —
snapshots are sent only when a job actually changes (bytes/speed/
status/error), never on every poll; a subscriber that falls too far
behind is dropped and its EventSource reconnects with a fresh snapshot.
Queued jobs left by a server restart are re-enqueued automatically on
startup (active jobs are demoted to queued and restarted). Pause /
resume / cancel / retry are per-job:

- **Cancel** lands the job in `error` ("cancelled by user" — there is
  no separate cancelled status) and makes the episode available and
  retryable again. The partial file and aria2 control file stay on disk, so
  a **retry resumes** where it left off; delete the partials manually
  if you want the space back.
- **Retry** resets the same job row and resumes via aria2's control
  file rather than starting over.

On the **Downloads page**, the *Download limits* panel controls, live
(applied to a running aria2 immediately, persisted to
`data/download-limits.json`, and used as the starting point next boot —
env `CIRCLEFLIX_MAX_DOWNLOAD_KBPS` etc. only seed the defaults):

- **Overall speed limit (KB/s):** `0` = unlimited, otherwise capped.
- **Concurrent downloads:** 1–4 (default 1).
- **Connections per file:** 1–16 (default 8).

## Browsing CircleFTP folders

The **Browse** page (`/browse`) lists the grouped CircleFTP index roots
(`GET /api/sources/roots` — the live index-links tree, falling back to an
embedded grouped copy when offline). Opening a root or subfolder lists it
via `GET /api/sources/list?url=…` (folders first, files after; the URL
lives in the page's `?url=` query parameter so back/refresh works). For
safety the list endpoint only fetches `http`/`https` URLs on
`circleftp.net` or a subdomain of it — anything else is rejected with
`400`, and upstream fetch failures surface as `502` with the reason.
Folder rows show the immediate child count when the server provides
one, and drill rows indent by folder depth. From any folder, **Add
this folder** jumps to the Add page prefilled with that folder's URL
and auto-resolves it.

## CircleFTP bridge

The Add page has two tabs (**Search CircleFTP** | **Paste URL**; Paste is
the default when you arrive with `?url=` from Browse). Search queries the
site's own posts API (`GET /api/posts?searchTerm=…` on
`new.circleftp.net:5000`, via `GET /api/sources/search?q=…`) and lists
results with poster thumbnails (served same-origin via
`/api/sources/thumb`, so the politeness controls below apply), year, quality, type
(Series/Movie/Other) and categories. Picking a result feeds
`new.circleftp.net/content/<id>` into the normal resolve → preview →
quality → Add flow, so no copy-pasting URLs from a browser is needed.

Posts-API limits to know:

- The posts payload carries **no file sizes**. For posts-resolved
  folders CircleFlix best-effort fetches each distinct parent folder
  listing once (sequentially, at most 12 folders) and fills sizes by
  exact filename match; a folder that fails leaves sizes unknown —
  never fabricated.
- A post **may miss the newest season** (e.g. a post lists
  Seasons 1–3 while the direct folder also has Season 4). Posts are the
  discovery index; a direct folder URL remains the complete source.
  `singleVideo` posts (content = one direct file link) resolve the same
  way, enriched from that file's parent folder.

Politeness (CircleFlix is a guest on someone else's server):

- Every CircleFTP fetch declares
  `User-Agent: CircleFlix/0.2 (personal local media organizer - sequential listing fetches)`
  and remains **sequential** — no parallel scraping, ever.
- All fetches (search, detail, enrichment, posters, listings) go through
  the guarded-redirect helper: the circleftp allowlist is re-validated on
  every redirect hop, and `429`/`5xx` responses retry **once** after 2s.
- In-memory TTL caches: search results **5 minutes** (successful
  responses only, including empty lists; errors are not cached) and the
  index-links tree **1 hour** (successful live payloads only; the
  embedded fallback is never cached). Folder listings are **not** cached.

Poster fallback & duplicate awareness:

- If a `content/<id>` post is added/matched and no poster came from
  TMDB/TVmaze, the post's `/uploads` image is downloaded into
  `data/posters/circleftp-<id>.jpg` (best-effort — failures never fail
  the add/match).
- The resolve preview warns *"May already be in your library as … —
  adding will create a separate entry unless it's the same source"* when
  its suggested name+year matches an existing title (the hard duplicate
  guard itself is by external id / normalized `source_url` only, and
  also treats trailing-slash / scheme-or-host-case variants of an
  existing `source_url` as duplicates).

## Queue control & automation

The download queue runs itself within the limits you set — your job is
steering, not babysitting:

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
(VLC via its HTTP interface, mpv via IPC — auto-detected, override
with `CIRCLEFLIX_PLAYER=vlc|mpv`) from your saved position. While it
plays, the backend polls position every few seconds and persists
`progress_seconds` (and the file's real runtime), so Continue
Watching shows a true progress bar. At ≥92% the episode marks itself
watched; stopping early keeps the resume point. **Play season** /
**Play from here** hand the player the remaining downloaded episodes
as a playlist with the same per-episode tracking as it advances.
Any other player falls back to a plain launch plus the manual
resume-position marker on the episode row (labeled in the overflow menu).
Home also gains discovery rows when your data supports them:
*Recently watched* —
sections simply omit when there's nothing real to show.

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
  existing `episode_id`, or a `new_movie` `{name, year}` — and moves the
  file into the Jellyfin layout (`TV/…/Season NN/…` via the download
  worker's path helper, or `Movies/<Name> (<year>)/…` for new movies),
  recording a complete download job and marking the episode downloaded.
  Destination-exists and other per-file problems come back as per-item
  errors without stopping the rest of the batch.

## Removing a title

Each title page has a **Remove** button at the far right of the actions
row under the hero. It opens a confirmation dialog: removing a title
deletes its Title/Season/Episode/DownloadJob/Source rows and unlinks
its poster and backdrop artwork, but keeps downloaded files by default.
Tick *Also delete downloaded files* in the confirmation dialog to also
unlink completed-download files — only files inside the library folder
are removed; anything resolving outside it is left alone. Active
downloads for the title are cancelled first, best-effort.

## Storage stats

`GET /api/library/stats` reports library bytes (actual sizes of
complete-download files present inside the library), free/total disk
space, and title/downloaded/watched counts, plus watched-downloaded
and unwatched-downloaded file pools (count and bytes each). The Home
page shows a slim stats line with a usage bar above the library grid,
and the Downloads page Library Storage card breaks its library bytes
down by those pools.

## Home, search and library views

- **Billboard Continue Watching:** the first Continue Watching item
  becomes a full-width hero (key art, episode, one primary action —
  Open when that episode is downloaded, otherwise View title). The
  progress bar is **per-episode**: `progress_seconds / runtime_seconds`
  of the next unwatched episode (for a movie, that episode is the film
  itself). Runtime comes from TVmaze metadata — frequently the show
  average rather than the exact file runtime, so the fraction is
  approximate; titles added before runtime capture show the fallback
  "Resume at m:ss" text until re-matched on their title page.
- **Global search:** the nav search box (or press `/`) searches your
  library and CircleFTP in one grouped panel. Library hits navigate to
  the title; CircleFTP hits open the Add-page preview modal for that
  post. `GET /api/search?q=…` powers it (remote failures degrade to
  library-only results with a muted note).
- **Library filters:** All/Unwatched/Downloaded chips and a sort select
  (Recently added, Top rated, A–Z, Year) sit beside the kind filter;
  `GET /api/titles?filter=…&sort=…` does the work server-side.
- **Episodes:** rows show a still image and runtime (`48m`) when
  metadata has them (re-match a title to backfill). **Up Next** picks
  the first unwatched episode (downloaded preferred) with Open/Download
  actions. **More Like This** appears only when at least two other
  library titles share a genre.
- **Mobile nav:** under 768px a bottom tab bar (Home · Browse ·
  raised centre Add · Downloads with a live active-download badge ·
  Import) replaces the top links; the top bar keeps the wordmark and
  search. At 768px and up a sidebar replaces the top links (full labels at
1100px and up, icon rail below that).

## Home, search and title pages

- **Billboard Continue Watching:** the first Continue Watching item is
  a full-width hero (key art, episode, one primary action — Open when
  that episode is downloaded, otherwise View title; the whole banner
  is clickable). The progress bar is **per-episode**
  (`progress_seconds / runtime_seconds` of the next unwatched
  episode — for a movie that episode is the film). Runtime comes from
  TVmaze metadata (often the show average rather than the exact file
  runtime), so the fraction is approximate; without runtime it falls
  back to "Resume at m:ss".
- **Global search:** the nav search box (or the `/` key) searches your
  library and CircleFTP together (`GET /api/search?q=…`, grouped
  results). Library hits open the title; CircleFTP hits open the Add
  modal for that post. Esc/outside-click closes.
- **Filters & sort:** library chips All/Unwatched/Downloaded and a
  sort select (Recently added, Top rated, A–Z, Year), wired to
  `GET /api/titles?filter=…&sort=…`.
- **Episodes:** rows show a still image and runtime (`48m`) when
  metadata has them; **Up Next** (TV only) surfaces the next unwatched
  episode with Open/Download/View; **More Like This** appears only
  when at least two other library titles share a genre.
- **Honest heroes:** title/billboard heroes use a real backdrop image
  only when one exists (TMDB-sourced `backdrop_relpath`); otherwise
  the hero is a clean solid surface with the poster as the artwork
  anchor — never a stretched poster. Adding a TMDB token (see
  Prerequisites) unlocks real backdrops; nothing else changes.
- **Typography:** Inter Variable is self-hosted/bundled (no webfont
  requests leave the machine); the billboard title uses a display
  size, section headings one consistent step.

## Poster fallback & lazy enrichment

- **Fetch poster from CircleFTP:** on a title page with no poster, the
  button calls `POST /api/titles/{id}/poster-fallback`, which finds an
  exact name+year+type posts-API match and downloads its `/uploads`
  image locally (`data/posters/circleftp-<postid>.jpg`). Movies also
  auto-try this once at add time. No match/failure leaves the poster
  empty (200 with nulls) — it never errors the page.
- **Lazy auto-enrichment:** opening a matched TV title whose metadata
  is incomplete (no genres/runtime/stills) triggers one background
  enrichment (`POST /api/titles/{id}/enrich` → 202), deduped and
  skipped while downloads are active or battery is <30% discharging.
  Stills download 4-at-a-time (bounded, shared client). Results appear
  on the next refetch after a one-shot 15s timer — no polling.
  Unmatched titles are never auto-matched; re-matching manually also
  backfills everything.

## Mobile navigation

Under 768px a bottom tab bar (Home · Browse · raised centre **Add** ·
Downloads with a live active-download badge · Import) replaces the
top links; the top bar keeps the wordmark and search. At 768px and up
a sidebar replaces the top links (full labels at 1100px and up, icon
rail below that). Content gets bottom padding so nothing hides behind
the bar.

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

## Downloads page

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
card, the limits panel, and a link to Settings; below that width
everything stacks storage-first, then the queue, limits, and the
settings link. The storage card shows library/free space with a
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

Downloaded episodes launch with **Play** (filled triangle) buttons on
episode rows, the Continue Watching billboard/banners, and Up Next —
the old folder-style "Open" affordance is gone.

## Settings page

The **Settings** page (`/settings`) groups the app's configuration in
one place: **Playback** (detected player and tracked state, player
mode and path override with a test action), **Library** (current path,
folder picker, change with restart-required notice; changes are
blocked while downloads are active), **Metadata** (TMDB API key —
write-only, the page only ever shows whether one is configured),
**Updates** (weekly update-check toggle and manual check), a read-only
**Downloads** limits summary linking to the Downloads page, and
**About** (version, platform, config/state/log paths). Saved player,
library, and TMDB changes take effect on the next restart; the update
toggle applies immediately.

## Battery behavior

- **Idle is near-zero** (measured numbers below): the download worker
  blocks on an internal event when idle — it never sleep-polls — and
  SSE only sends on actual job changes (no heartbeats).
- **aria2 runs only while downloading.** It is spawned lazily on the
  first job and stopped as soon as the queue drains — and also stopped
  while jobs are battery-parked with nothing active (see below), so it
  is not kept alive indefinitely by deferred jobs.
- **Low-battery pause:** with `CIRCLEFLIX_PAUSE_ON_LOW_BATTERY` on
  (default), while on battery below 30% new downloads are **not
  started**. Parked jobs stay queued, aria2 stops if nothing else is
  active, and parked jobs are re-checked only at the next job event
  (enqueue/resume) after power returns — never by polling. Downloads
  already active are not force-paused by this guard — pause them
  manually if needed.

### Idle power (measured 2026-12-11)

Measured on a low-power laptop on AC
power during the run:
server started via `./run.sh` (built frontend served), **no browser
tab and no HTTP requests during the window** (readiness was checked
via the listening socket only), 60 s sample of the uvicorn process
every 5 s. CPU came from
`/proc/<pid>/stat` (`utime`+`stime`, 100 ticks/s) and RSS from
`/proc/<pid>/status` `VmRSS`, cross-checked with `ps -o rss=`.

| Metric | Measured | Gate |
| --- | --- | --- |
| Avg CPU (one core) | **0.12 %** (7 ticks = 0.07 CPU-s in 60.0 s; per-interval 0.0–0.2 %) | < 0.5 % — Pass |
| RSS | **80,900 KiB = 79.0 MiB**, constant across all 13 samples (PSS 70,308 KiB = 68.7 MiB) | < 80 MB — Pass |

Sensitivity: the first API request after startup (anyio thread-pool
thread + connection setup) raises steady-state RSS to 82,284 KiB
(80.4 MiB; PSS 70.0 MiB), and a few more requests leave it around
82–83 MiB — so in-use idle is ~1–3 MiB above the fresh-start number.
Before `httpx`/`bs4` imports were deferred to first real use, the
same post-request RSS was 86,976 KiB (84.9 MiB). CPU
stays ~0.1–0.2 % of one core in all of these states: the residual
ticks are event-loop/socket housekeeping at the kernel's 10 ms
accounting granularity, not polling loops.

## Backup

Stop the server, then copy:

- `data/circleflix.db` — titles, episodes, jobs, watch state.
- `data/download-limits.json` — the Downloads-page limiter settings
  (optional; without it, limits fall back to `.env`/defaults).

(`data/posters/` holds downloaded artwork; copy it too if you want
posters without re-downloading.) Restore by putting the files back
and starting `./run.sh`. Copy while the server is stopped so the
SQLite WAL files are checkpointed into the main database file.

## Troubleshooting

- **A host/mirror died mid-download.** The job errors and the episode
  becomes retryable. Re-resolve another mirror or paste a direct
  folder URL from a living `ftp*` host in Add — direct folder URLs are
  the most robust input.
- **`content/<id>` links:** these resolve through the site's posts
  API and work; file sizes are enriched best-effort from the parent
  folder listings (so the storage guardrail can still miss episodes
  whose folder listing failed), and a post **may miss the latest
  season** (some posts only list earlier seasons). Prefer a direct
  folder URL when you can get one — see *CircleFTP bridge* above.
- **Port busy:** intentional fail-fast with a clear bind error — see
  *Run* above.
- **`503` on download:** aria2c is not installed/found — see
  *Prerequisites* (your distribution's `aria2` package).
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
All of it reads one app-wide SSE feed (`LiveJobsProvider`) — the
Downloads page remains the management surface (limits, history).

## Development

```sh
uv run pytest                                   # backend tests (offline, incl. browse/import/delete/stats)
uv run pytest backend/tests/test_ux_browse.py backend/tests/test_ux_import.py backend/tests/test_ux_library.py
                                                # UX-round endpoints only
RUN_IDLE_TEST=1 uv run pytest backend/tests/test_idle.py
                                                # idle smoke test (skipped otherwise)
cd frontend && npm install && npm run dev       # Vite dev server (proxies /api to :18765)
cd frontend && npm run build                    # production build into frontend/dist
```

Tests are offline: aria2 JSON-RPC/process spawn, HTTP transports, and
metadata clients are faked or injected. The one real-network check is
manual (see the git history / task reports), never part of the suite.
