# CircleFlix

Personal local web app for managing CircleFTP series/movie downloads on
this machine (built for a battery-powered laptop, so idle cost matters).

Add a title by pasting a CircleFTP URL (direct `ftp*`/`index*` folder
links, or a `new.circleftp.net/content/<id>` page). CircleFlix resolves
the folder listing into seasons/episodes, enriches it with metadata
(TVmaze first, TMDB optional), downloads files with aria2 into a
Jellyfin-compatible library layout, and tracks watched state /
Continue Watching. There is no account system and no remote service:
the backend, database, and library all live locally.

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

`./run.sh` binds per Settings (shell env + project `.env`), default
`127.0.0.1:18765`, port **18765**. Copy `.env.example` to `.env` to
override port/library/limits/TMDB key; all settings use `CIRCLEFLIX_*`
env vars (see `.env.example`).

- **LAN mode:** `./run.sh --lan` binds `0.0.0.0` so other devices on
  your network can open it — with a startup warning, because there is
  **no auth in v1: anyone on the network can use the app**. Don't
  port-forward it. (Local file-open playback is disabled
  in LAN mode.)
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
(`insufficient space: needs N bytes, free M bytes`), and the worker
re-checks before every single start. Episodes with unknown sizes skip
their own bytes in the guardrail (their download still records the
real total once aria2 reports it).

## Downloads and the speed limiter

Enqueue episodes from a title page (or `POST /api/downloads` with
episode ids). Progress streams live to the Downloads page over SSE.
Pause / resume / cancel / retry are per-job:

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

## Battery behavior

- **Idle is near-zero** (measured numbers below): the download worker
  blocks on an internal event when idle — it never sleep-polls — and
  SSE only sends on actual job changes (no heartbeats).
- **aria2 runs only while downloading.** It is spawned lazily on the
  first job and stopped as soon as the queue drains.
- **Low-battery pause:** with `CIRCLEFLIX_PAUSE_ON_LOW_BATTERY` on
  (default), while on battery below 30% new downloads are **not
  started**. Parked jobs are re-checked only at the next job event
  (enqueue/resume), never by polling. Downloads already active are
  not force-paused by this guard — pause them manually if needed.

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
| Avg CPU (one core) | **0.12 %** (7 ticks = 0.07 CPU-s in 60.0 s; per-interval 0.0–0.2 %) | < 0.5 % ✅ |
| RSS | **80,900 KiB = 79.0 MiB**, constant across all 13 samples (PSS 70,308 KiB = 68.7 MiB) | < 80 MB ✅ |

Sensitivity: the first API request after startup (anyio thread-pool
thread + connection setup) raises steady-state RSS to 82,284 KiB
(80.4 MiB; PSS 70.0 MiB), and a few more requests leave it around
82–83 MiB — so in-use idle is ~1–3 MiB above the fresh-start number.
Before the Task 8 lazy-import fix (deferring `httpx`/`bs4` to first
real use) the same post-request RSS was 86,976 KiB (84.9 MiB). CPU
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
  API and work, but that payload carries **no file sizes** (so the
  storage guardrail can't size those episodes and estimates show as
  unknown) and **may miss the latest season** (some posts only list
  earlier seasons). Prefer a direct folder URL when you can get one.
- **Port busy:** intentional fail-fast with a clear bind error — see
  *Run* above.
- **`503` on download:** aria2c is not installed/found — see
  *Prerequisites* (your distribution's `aria2` package).
- **No TMDB candidates:** almost always the key format — you need the
  long Read Access Token (Bearer), not a v3 API key. TVmaze results
  should still appear without any key.

## Development

```sh
uv run pytest                                   # backend tests (offline)
RUN_IDLE_TEST=1 uv run pytest backend/tests/test_idle.py
                                                # idle smoke test (skipped otherwise)
cd frontend && npm install && npm run dev       # Vite dev server (proxies /api to :18765)
cd frontend && npm run build                    # production build into frontend/dist
```

Tests are offline: aria2 JSON-RPC/process spawn, HTTP transports, and
metadata clients are faked or injected. The one real-network check is
manual (see the git history / task reports), never part of the suite.
