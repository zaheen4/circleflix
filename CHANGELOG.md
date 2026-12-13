# Changelog

All notable changes to CircleFlix are documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/),
and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [Unreleased]

### Added

- Windows installer (`CircleFlix-Setup-<version>.exe`, per-user): components page with an optional bundled-mpv component (unchecked by default), library-folder page (default `%USERPROFILE%\Videos\CircleLibrary`, with free space shown), start-at-sign-in option (checked by default), Start menu and optional desktop shortcuts, and launch-on-finish.
- Portable Windows zip (`CircleFlix-Portable-<version>.zip`): the `portable.txt` marker keeps config and state beside the exe under `data\`; deleting the folder uninstalls it.
- Linux install and uninstall scripts (`packaging/linux/install.sh` / `uninstall.sh`): `uv tool` install with `--wheel`/`--library`/`--port`/`--no-autostart`/`--yes`/`--dry-run` options, systemd user service, desktop entry, and health smoke; uninstall preserves config, state, and library by default, with `--purge` deleting config and state only (the library is never deleted).
- Platform configuration/state directories for packaged installs (Windows `%APPDATA%\CircleFlix` / `%LOCALAPPDATA%\CircleFlix`; Linux XDG config/state), with one-time migration of an existing repository `data/` database, posters, and download limits (originals preserved).
- In-app Settings panel (**Settings → Playback**): detected player and tracked/untracked state, player mode and path override with a test action, library path display and change, TMDB API key save/clear (never echoed back), and weekly update-check toggle with manual check.
- Layered player detection (explicit setting, OS default association, `PATH`, standard install locations, bundled mpv beside the exe) including tracked MPC-HC/MPC-BE playback via the MPC web interface; other default players play untracked.
- Weekly update check against GitHub Releases (at most once per 7 days at startup, silent on failure) with in-app and tray notification when a newer release exists; updates are installed manually.
- Windows tray application: single-instance launch (a second launch opens the browser), `--background` autostart mode, `--console` foreground debug mode, tray menu (Open CircleFlix, Open Library Folder, View Log, Check for Updates, Restart, Quit), and rotating log file in the state directory.
- Download-complete desktop notifications (Windows toast, Linux `notify-send`, best-effort; disable with `CIRCLEFLIX_NOTIFICATIONS=0`).
- `INSTALL.md` end-user install guide (Windows installer/portable, Linux scripts, requirements, security, troubleshooting).

### Changed

- Packaged installs store configuration and state in platform directories (above) instead of the repository checkout; the developer `run.sh` flow is unchanged.

## 0.1.0 (next release, not yet tagged)

The next release will be 0.1.0, the first public release. Summary of
the pre-public development history:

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
