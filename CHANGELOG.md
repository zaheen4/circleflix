# Changelog

All notable changes to CircleFlix are documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/),
and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [Unreleased]

## [0.5.0] — 2026-12-22

### Added

- Upgrade safety: before any database schema upgrade, a consistent snapshot is saved automatically (the five newest are kept), the database integrity is checked at every start, and problems are explained in plain language with the backup location instead of a raw error.
- Opening a newer database with an older app version now opens read-only: browsing keeps working, changes are refused with an explanation, and your data is never at risk from a downgrade.
- The Linux installer verifies the SHA256 checksum of a downloaded release binary before installing it, and refuses to install on any mismatch.

### Changed

- The app now ships as a single self-contained binary with the interface, settings, and library layout unchanged — no Python runtime is needed to run it.
- Settings now live in `config.json` (the in-app Settings page writes there automatically); pre-Go `.env` and `settings.json` files are no longer read. On upgrade, values that were only in those old files need to be entered once — the app warns at startup and lists the ignored files. Your database and library files are unaffected: a pre-Go checkout database can be copied into the new state folder and will upgrade in place.
- Library statistics and the Home page load noticeably faster on large libraries.

### Removed

- Python-era configuration files (`.env`, `settings.json`) as a settings source — see Changed above for what to do on upgrade.

### Security

- Hardened the local server against hostile web pages and compromised upstream responses: requests with unexpected Host headers are refused in default mode, download links and metadata artwork are validated before fetching, and the download engine's control interface requires a per-run secret that never appears in process listings.
- Database and log files are now written with owner-only permissions, and responses carry standard hardening headers.

## [0.2.0] — 2026-12-16

### Added

- Built-in browser player (opt-in, episode row **More → Play in browser**): the server remuxes a downloaded file once to a bounded, expiring MP4 cache (video stream-copy, audio transcoded to AAC) served with HTTP Range, so native seeking, resume, subtitle/audio switching, and progress saving work in the browser. Files the browser cannot decode (e.g. HEVC where unsupported) are refused up front with a one-click external-player fallback. Needs `ffmpeg`/`ffprobe`: optional Windows installer component, included in portable zips, distro package on Linux script installs.
- Stream-cache usage (bytes and cap) in library stats and the Downloads Library Storage card.

### Fixed

- Windows uninstaller aborted immediately (`CreateInputOptionPage` cannot be called during uninstall), so uninstalling removed nothing. The data-wipe choice is now an explicit confirmation prompt defaulting to **No** (silent uninstalls always preserve data).

## [0.1.0] — 2026-12-14

### Added

- Windows installer (`CircleFlix-Setup-<version>.exe`, per-user): components page (optional bundled mpv, unchecked by default), library-folder page (default `%USERPROFILE%\Videos\CircleLibrary`, free space shown), start-at-sign-in (checked by default), Start menu and optional desktop shortcuts, and launch-on-finish.
- Portable Windows zip (`CircleFlix-Portable-<version>-windows.zip`): the `portable.txt` marker keeps config and state beside the exe under `data\`; deleting the folder uninstalls it.
- Linux install and uninstall scripts (`packaging/linux/install.sh` / `uninstall.sh`): `uv tool` install (`--wheel`/`--library`/`--port`/`--no-autostart`/`--yes`/`--dry-run`), systemd user service, desktop entry, and health smoke; uninstall preserves config, state, and library by default; `--purge` deletes config and state only, never the library.
- Platform configuration/state directories for packaged installs (Windows `%APPDATA%\CircleFlix` / `%LOCALAPPDATA%\CircleFlix`; Linux XDG config/state), with one-time migration of an existing repository `data/` database, posters, and download limits (originals preserved).
- In-app settings: detected player and tracked/untracked state, player mode and path override with a test action, library path display and change, TMDB API key save/clear (never echoed back), and weekly update-check toggle with manual check.
- Layered player detection (explicit setting, OS default association, `PATH`, standard locations, bundled mpv beside the exe), including tracked MPC-HC/MPC-BE playback via the MPC web interface; other default players play untracked.
- Weekly update check against GitHub Releases (at most once per 7 days at startup, silent on failure), with in-app and tray notification when a newer release exists; install updates manually.
- Windows tray application: single-instance launch (a second launch opens the browser), `--background` autostart, `--console` foreground debug mode, tray menu (Open CircleFlix, Open Library Folder, View Log, Check for Updates, Restart, Quit), and a rotating log file in the state directory.
- Download-complete desktop notifications (Windows toast, Linux `notify-send`, best-effort; disable with `CIRCLEFLIX_NOTIFICATIONS=0`).
- `INSTALL.md` end-user install guide (Windows installer/portable, Linux scripts, requirements, security, troubleshooting).
- Dedicated Settings page (`/settings`) with Playback, Library, Metadata, Updates, Downloads, and About sections; player/library/TMDB/update settings moved there from the Downloads page.
- Sidebar navigation on desktop: collapsible 240px sidebar with Library smart views (All titles / Downloaded / Unwatched), a Downloads badge, an Add title button, and the app version; a 72px icon rail at tablet widths; the mobile header and bottom tab bar are unchanged. The desktop header strip is slim (56px) with a contextual page label, and sidebar collapse preference is persisted across reloads.
- Downloads page overhaul: two-column desktop layout (queue main column; sticky rail with the Library Storage card, download limits, and a settings link), stacked single-column layout below that width.
- Library Storage card with watched/unwatched downloaded-file counts and sizes, a segmented usage bar, and bulk delete for both scopes; deleting files keeps library entries and watch history and returns episodes to an available (re-downloadable) state.
- Generalized file-cleanup endpoint (`POST /api/library/delete-files` with a `watched`/`unwatched` scope, optionally scoped to a title/season) and matching watched/unwatched fields in library stats.
- Browse folder listings show immediate child counts for subfolders, and drill rows indent by folder depth.
- Continue Watching billboard rotates through the first three entries (8s interval; paused on hover/focus, hidden tab, or reduced motion) with overlaid indicator dots; suppress the Recently watched row when it would exactly duplicate the Library grid's visible set.
- Motion polish: animated sidebar collapse, shared page/dialog entrance animations, button press feedback, and poster hover zoom — all inert under reduced motion.
- Clearer iconography: labeled resume-position and play-from-here episode actions behind a row overflow menu, a distinct file-delete glyph separate from remove-title, a drive-download glyph for the Downloaded view, and a larger downloaded-state poster badge glyph.

### Changed

- Packaged installs store configuration and state in platform directories (above) instead of the repository checkout; the `run.sh` flow is unchanged.
- Title actions (Play, downloads, mark-season-watched, overflow menu) now render inside the title hero over its artwork scrim; the match-metadata panel sits below the hero. Episode rows are denser: smaller thumbnails, single-line metadata, and secondary episode actions behind a labeled overflow menu.
- Downloads page layout and settings placement: download limits and the settings link moved into the right rail (stacked below the queue on smaller screens); library storage stats moved from the header into the Library Storage card.
- Settings page content is capped at a 672px measure with tighter section rhythm.
- Raised the surface token one step and strengthened the border token so panels separate from the background without artwork; other design tokens unchanged.
- Episode-row and title-overflow delete actions use a file-delete glyph distinct from the remove-title trash glyph.

### Fixed

- Library grid now always follows the URL view parameters (filter/sort/kind/search) on client-side navigation and Back/Forward, fixing a stale filtered grid after deep-linking to a filtered view and clicking a sidebar smart view.
- Library filter/sort controls are hidden on a truly empty library (kept for filtered-empty views of a non-empty library).
- Queue-wide Pause all / Resume all buttons are disabled when no jobs can be acted on.
- Page load failures present plain-language headings (for example “Could not load downloads.”), with the raw HTTP status demoted to a muted detail line.
- Loading placeholders on Home and Downloads now mirror the geometry of the content they replace (billboard and job-card silhouettes), reducing layout shift on arrival.
- Global search results stay closed while the Add page's own search is in use, so the two searches never open at the same time.
- Hero artwork on title pages is clipped to the card so scaled poster art cannot bleed past its bounds, while the title actions menu still opens unclipped below the card.

### Development history before 0.1.0

Development before the 0.1.0 release:

- Scaffold FastAPI application with Settings-bound host/port and SQLite WAL schema.
- CircleFTP listing scraper, episode-name parser, URL resolver, and TVmaze/TMDB metadata clients.
- Library, watch state, and add-by-URL APIs; aria2 download worker with storage guardrail; initial frontend screens.
- Folder browse, local file import, delete-title, and library stats APIs and pages, with SSRF-safe redirects and bounded scans.
- CircleFTP posts bridge, unified library/CircleFTP search, Continue Watching billboard, episode thumbnails, library filters/sort, and mobile navigation.
- Lazy title enrichment and CircleFTP poster fallback, bounded still downloads, self-hosted Inter font, and responsive hero/action polish.
- UI migrated to shared `Button` primitives; Downloads v2 with grouped job cards, live progress, clear-finished, and download-limit presets.
- Tracked playback sessions (VLC HTTP interface, mpv IPC), queue control, auto-retry, keep-next-episode automation, playlist playback, and Home discovery rows.
- Retry and keep-next refinements; TMDB genre/backdrop backfill; systemd autostart documented.
- Fixed Play/download deduplication, Add preflight, episode filtering, poster handling, and import matching.
- Delete-watched-files endpoint and UI, with library-layout and season-folder path derivation.
- View state synced to URL search params; history-aware dialogs and scroll restoration.
- Fixed remove-title dialog placement, thumbnail placeholders, preview totals, and candidate poster fallback on mobile.
- Tracked VLC playback spawned with `--no-one-instance` to prevent forwarding into an untracked instance.

[Unreleased]: https://github.com/zaheen4/circleflix/compare/v0.5.0...HEAD
[0.5.0]: https://github.com/zaheen4/circleflix/compare/v0.2.0...v0.5.0
[0.2.0]: https://github.com/zaheen4/circleflix/compare/v0.1.0...v0.2.0
[0.1.0]: https://github.com/zaheen4/circleflix/releases/tag/v0.1.0
