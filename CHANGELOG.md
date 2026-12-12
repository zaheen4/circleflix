# Changelog

All notable changes to CircleFlix are documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/),
and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [Unreleased]

<!-- Add an entry for every user-facing change before release, under a
     subheading (Added, Changed, Deprecated, Removed, Fixed, Security)
     when there is content. Do not edit released sections. -->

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
