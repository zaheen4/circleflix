# Changelog

All notable changes to CircleFlix are documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/),
and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [Unreleased]

## [0.6.5] - 2026-12-31

### Added

- Windows Setup installs can update in-app: the update banner's Download update button downloads the checksum-verified Setup installer and opens it (portable installs keep the release-page link).
- Update downloads stream with live progress in the banner and on the CLI (`circleflix update --install --yes`) instead of an indeterminate spinner.

### Changed

- The Linux update banner gains a View release link beside Download update, and dismissing it now snoozes the notice for seven days instead of hiding that version permanently.
- The tray's "Check for updates" opens CircleFlix to the update banner when a release is available, instead of the GitHub release page.

## [0.6.4] - 2026-12-28

### Fixed

- Play in VLC and mpv opens a visible window again when CircleFlix starts at boot before the desktop session, and the player window is brought to the front on current Hyprland.
- Repeated Play clicks no longer open several player windows: Play buttons share one launch state, pressing Play for the episode already playing brings its window forward, and stale queued launches are dropped.

## [0.6.3] - 2026-12-26

### Added

- On touch screens, swipe right on an episode row to mark it watched or unwatched; the row reveals the action and ignores swipes while a change is saving.
- Switching themes now wipes in a circle from the button you pressed and swaps the icon with a short blur; reduced-motion mode applies the new theme immediately.
- Home library totals roll to their new values as the library changes, and preview folder rows stagger in when a search preview opens.

### Changed

- Add page: pasted-URL and search previews now share the same summary, warnings, folder list, unmatched files, quality chooser, and action bar; the action bar stays above the mobile navigation.
- Quality choices in the Add preview are marked by border, fill, radio, and weight; preview errors shake into view, and success checks draw in.
- Stacked toasts sit slightly dimmed behind the newest and fan out on hover or focus; menus, selects, and popovers open from their trigger with staggered items, and tooltips appear without delay.
- Settings: the playback card states where the player came from in plain text, saved notes show a check, the section is labelled Playback, and the library panel shows the folder path and status without repeating the folder name.
- Several screens are quieter: duplicate subtitles, uppercase labels, repeated sizes and counts, and extra empty-state buttons are removed across Add, Browse, Import, Downloads, the title page, and the sidebar.

### Fixed

- Poster cards keep the year visible when a long kind label truncates, and Add previews label folder kinds as Movie or TV series instead of raw values.
- Deletion and setup error messages shake into view, and deletion actions lock while a delete is pending.

## [0.6.2] - 2026-12-26

### Changed

- The first-run wizard is shorter to read and easier to resume: completed steps can be revisited from the stepper, progress is saved if the page reloads, the tools step explains what each missing tool affects and can re-check, and the final step reviews your choices before finishing.
- Missing-tool guidance in setup and `doctor` is now specific: Linux shows the exact install command for your distribution (apt/pacman/dnf/zypper/apk/xbps) with a copy button in the wizard, a broken configured path names the setting to fix, and Windows Setup no longer routes fresh installs through the wizard since it already collects the library choice and bundles the tools.

### Added

- First-run setup wizard: fresh installs now land on a short welcome flow for choosing the library folder, seeing which tools (download engine, browser-player tools, player) were found, and deciding on weekly update checks. It can be skipped at any step and rerun from Settings → Advanced; existing installs are never shown it.
- Cancelling a download now deletes its partial file and download-engine state as the confirmation dialog describes, and folders emptied by deletions, import undo, or library moves are cleaned up instead of lingering.
- Script-friendly command line: `circleflix doctor`, `status`, `list`, `search`, and `open` talk to the running app with a documented output format (`--format`/`--json`, JSON when piped) and exit codes (2 usage, 4 not-found, 5 conflict, 6 confirmation-required, 7 service-down), bounded with `--fields`/`--limit`/`--offset`. Agents can also discover the surface without parsing prose: `circleflix --version`, per-command help, and `circleflix --help --json` prints a machine-readable schema; unknown `--fields` names now fail with the valid list, and `doctor` reports the running service's own paths.
- Linux installs can update in place: the update notice gains a Download update button that verifies the release checksum before installing, keeps the previous binary as a rollback copy, and restarts the service. `circleflix update --install --yes` is the command-line twin.
- The Linux installer is now a standalone verified download (no repository checkout needed): it still checksums the binary, refuses a busy port or missing systemd user session with plain guidance, notes a nearly-full library disk, and installs the bundled ffmpeg/ffprobe beside the app when the release carries them. Windows setup can optionally add CircleFlix to your PATH — the old PATH is backed up next to the app first, the change is verified by reading it back, and uninstall removes only our entry.

## [0.6.1] - 2026-12-25

### Added

- Add page recent searches now keep completed searches only, collapse prefix fragments, hold five entries, and can be cleared from both the empty state and the suggestion dropdown; the empty panel offers a retry when discovery fails.

### Changed

- Artwork downloads are downscaled to an 800px longest side at ingest (PNG stays PNG, other formats become JPEG), cutting poster payloads and first-load time; cached thumbnail proxies are downscaled on hit and poster responses revalidate so replaced artwork appears promptly.
- Hashed static assets carry immutable cache headers; secondary routes (Downloads, Browse, Import, Settings, Player) load as separate chunks behind their data loaders, with a reload prompt if a chunk fails after an update. Stable list queries get a 30s freshness window while window-focus refetch stays enabled.
- Continue Watching slides keep one height and poster layout with or without backdrop art; the title pins to the top and resume/progress/actions cluster at the bottom, with a visible inset ring around progress tracks.
- Back/Forward navigation restores scroll and focus without an enter fade or poster morph on POP, and route loaders prefetch data so restoration runs against full-height documents. The title hero uses PosterArtwork so missing artwork shows a placeholder and heals on error.
- Discovery rails show only unambiguous movie/series post types; ambiguous pack types stay available through search and direct picks.
- Home stays mounted while you browse elsewhere, so returning to it (Back, nav tabs, and library filters) reveals the preserved grid instantly instead of rebuilding every poster card; grid posters no longer animate layout on filter changes.

### Fixed

- Missing poster files referenced by a stored relpath are healed on demand from the stored show identity or post fallback, repointing the database relpath when the replacement filename changes.
- Enrichment tracking is per server with an atomic claim on rematch, so concurrent matching cannot collide on title IDs.
- Slugged title URLs prefetch the leading ID correctly in route loaders.
- Focusing an already-open browser window on Windows no longer restores it out of maximized state.

## [0.6.0] - 2026-12-24

### Added

- Light theme: choose Dark, Light, or System in Settings → Appearance, or flip between dark and light with the sidebar footer button on desktop. The choice applies immediately, is remembered per browser profile, and syncs through CircleFlix's preference store. The video player's on-screen controls stay dark in both themes for legibility over video.
- Forgiving search everywhere: the Ctrl+K palette and the Add page now match titles with partial words, words in any order, and small typos, use the year as a hint, and suggest a correction when nothing matches. The palette also searches episode names and codes (e.g. `S01E02`), shows Continue Watching and recently opened titles when empty, and highlights the matching text.
- Add page polish: results already in your library are labelled, matching text is highlighted, movie/series filter chips with counts narrow the list, recent searches (last three) are one click away, and instant suggestions appear while the remote search runs.
- Import matches whole folders: scanning groups files by their series or movie folder, so you assign a title once per folder instead of per file. Folder-name matches are scored, and a title is only pre-selected on an exact match — anything else starts unassigned for you to pick. Episode numbers come from filename tags, season folders, or trailing numbers, with a helper that numbers the rest in order. Subtitle files (`.srt`, `.ass`, `.vtt` and friends, including language suffixes) move alongside their video.
- Undo for file moves: the last 20 import batches and library migrations can be undone from the Import page and Downloads — files move back, and titles created by an import are removed again when nothing was watched or downloaded since.
- Settings reorganized around the things you actually change (playback, library, languages, download speed, updates), with technical options tucked under Advanced & support, and a player selector that shows the player that will actually be used with the consequences of each choice.
- Windows: folder browsing now uses the modern Explorer-style picker (address bar, recent places, opens at the current folder) instead of the old tree dialog, and completion/update notifications are proper Windows toasts with the CircleFlix name and icon that open the app when clicked.
- Archive discovery: with an empty Add search, discovery rails show the most viewed and latest uploads (clicking a card opens the existing preview); duplicate uploads of the same title and year collapse into one row with an uploads count. Browse now opens on an editorial Categories tree, with the raw folder tree kept behind a Folders toggle.
- Post metadata now contributes alias tags to search summaries and season-name context to preview parsing, so flat folders keep their season information.

### Changed

- Import scan results are grouped by folder; the review step before moving files is unchanged.
- The Windows installer now selects the bundled mpv and FFmpeg components by default, so tracked playback and the browser player work on first run (both can still be unchecked in the wizard, and `/COMPONENTS` still overrides for silent installs). Upgrades from versions where the components were unchecked select them again; uncheck them on the components page to decline.
- Tray "Check for updates" now reports its outcome with a notification instead of only changing the tray tooltip, and no longer opens the browser when there is nothing to act on.
- Imported title and episode names strip release-group tags, quality tails, and bracketed hashes, and fill in a missing year from the name when present. Existing library rows are not rewritten.
- Settings sections now follow the tab order (Library before Languages). Menu and form labels use normal-case text, and on mobile the sections flow with spacing instead of individual bordered cards.
- Folder picker requests have their own timeout budget matched to a 600-second server cap, so slow folder selections complete instead of failing with a timeout.
- Play buttons lead their accessible names with the visible label for voice control; movie pages no longer show season-play actions, and file deletion entries are shorter.
- Tray **Open** and app relaunches focus an existing CircleFlix browser window instead of opening duplicate tabs, and tracked VLC windows are brought to the foreground on Windows.
- The Windows tray icon glyph is larger and legible at small sizes, and left-clicking the tray icon now opens the app directly (right-click keeps the menu).

### Removed

- Tracked playback via MPC-HC/MPC-BE. MPC could record progress but never resume from it, and only worked after enabling its web interface by hand, so it is no longer a player option: it now plays untracked through your default app like any other player. Existing `player_mode` settings of `mpc` are treated as `auto`.

### Fixed

- Settings saves no longer overwrite each other when two changes land quickly in different sections.
- Pausing or resuming the whole queue no longer pops a success toast for what is only a status change.
- On Windows, background tools (download engine, media probing, notifications) no longer flash a console window on screen.
- Episode parsing now catches glued season/episode tags, part-numbered and version-suffixed absolute numbers, and anime absolute numbering in Add preview, while keeping movie/series detection strict; unbalanced parentheses are trimmed from cleaned episode names.
- Folder paths in Import, Settings scan results, and the player label display with the OS's own separator, home shorthand, and platform scan-folder names.

## [0.5.0] - 2026-12-22

### Added

- Upgrade safety: before any database schema upgrade, a consistent snapshot is saved automatically (the five newest are kept), the database integrity is checked at every start, and problems are explained in plain language with the backup location instead of a raw error.
- Opening a newer database with an older app version now opens read-only: browsing keeps working, changes are refused with an explanation, and your data is never at risk from a downgrade.
- The Linux installer verifies the SHA256 checksum of a downloaded release binary before installing it, and refuses to install on any mismatch.
- The automatic weekly update check at startup, with an in-app notice when a new release is available (Settings → Updates can disable it or check on demand).

### Changed

- The app now ships as a single self-contained binary with the interface, settings, and library layout unchanged — no separate runtime needs to be installed to run it.
- Settings now live in `config.json` (the in-app Settings page writes there automatically); older `.env` and `settings.json` files are no longer read. On upgrade, values that were only in those old files need to be entered once — the app warns at startup and lists the ignored files. Your database and library files are unaffected: a database from an older checkout can be copied into the new state folder and will upgrade in place.
- Library statistics and the Home page load noticeably faster on large libraries.
- The built-in browser player now streams downloaded files as on-demand HLS segments (with a converted-copy fallback where HLS is unsupported), with seek previews while scrubbing.
- Settings → About now shows the database file location alongside the config, state, and log paths.

### Removed

- Older configuration files (`.env`, `settings.json`) as a settings source — see Changed above for what to do on upgrade.

### Security

- Hardened the local server against hostile web pages and compromised upstream responses: requests with unexpected Host headers are refused in default mode, download links and metadata artwork are validated before fetching, and the download engine's control interface requires a per-run secret that never appears in process listings.
- Database and log files are now written with owner-only permissions, and responses carry standard hardening headers.

## [0.2.0] - 2026-12-16

### Added

- Built-in browser player (opt-in, episode row **More → Play in browser**): the server remuxes a downloaded file once to a bounded, expiring MP4 cache (video stream-copy, audio transcoded to AAC) served with HTTP Range, so native seeking, resume, subtitle/audio switching, and progress saving work in the browser. Files the browser cannot decode (e.g. HEVC where unsupported) are refused up front with a one-click external-player fallback. Needs `ffmpeg`/`ffprobe`: optional Windows installer component, included in portable zips; on Linux, install your distribution's `ffmpeg` package.
- Stream-cache usage (bytes and cap) in library stats and the Downloads Library Storage card.

### Fixed

- Windows uninstaller aborted immediately (`CreateInputOptionPage` cannot be called during uninstall), so uninstalling removed nothing. The data-wipe choice is now an explicit confirmation prompt defaulting to **No** (silent uninstalls always preserve data).

## [0.1.0] - 2026-12-14

### Added

- Windows installer and portable zip, with optional bundled mpv and ffmpeg tools, a library-folder choice during setup, and start-at-sign-in; uninstalling removes the program by default and keeps your library and data unless you explicitly ask otherwise.
- Linux install/uninstall scripts that run CircleFlix as a systemd user service with a desktop entry; uninstall preserves config, state, and library by default.
- Product configuration and data in the standard per-user locations on both platforms, instead of inside the program folder.
- Search and browse the CircleFTP archive in-app, or add titles by post or folder link, with metadata and artwork enrichment.
- Downloads with speed and concurrency limits, queue controls, auto-retry, and keep-next-episode automation.
- Tracked playback in VLC, mpv, and MPC (resume position and watched state), with other players launched untracked.
- An update check against GitHub Releases (at most once a week at startup, silent on failure) with an in-app notice when a release is available; updates are installed manually.
- Windows tray app and download-complete desktop notifications.
- Library management: storage usage at a glance (watched vs unwatched files), deleting downloaded files without losing watch history, imports, and title removal.
- Home discovery rows (Continue Watching, Recently watched), a downloads page with live progress, and a dedicated Settings page.

### Changed

- Settings moved to their own page (Playback, Library, Metadata, Updates, Downloads, About).
- Title pages redesigned around artwork heroes and denser episode rows; download limits and storage consolidated on the Downloads page.

### Fixed

- Library filtering now follows in-app navigation and Back/Forward correctly.
- Page load failures and loading placeholders present clear, stable layouts instead of shifting or stale content.

[Unreleased]: https://github.com/zaheen4/circleflix/compare/v0.6.5...HEAD
[0.6.5]: https://github.com/zaheen4/circleflix/compare/v0.6.4...v0.6.5
[0.6.4]: https://github.com/zaheen4/circleflix/compare/v0.6.3...v0.6.4
[0.6.3]: https://github.com/zaheen4/circleflix/compare/v0.6.2...v0.6.3
[0.6.2]: https://github.com/zaheen4/circleflix/compare/v0.6.1...v0.6.2
[0.6.1]: https://github.com/zaheen4/circleflix/compare/v0.6.0...v0.6.1
[0.6.0]: https://github.com/zaheen4/circleflix/compare/v0.5.0...v0.6.0
[0.5.0]: https://github.com/zaheen4/circleflix/compare/v0.2.0...v0.5.0
[0.2.0]: https://github.com/zaheen4/circleflix/compare/v0.1.0...v0.2.0
[0.1.0]: https://github.com/zaheen4/circleflix/releases/tag/v0.1.0
