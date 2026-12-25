# Configuration Reference

Every CircleFlix setting, where it lives, and when it takes effect.
For day-to-day tasks see the [User Guide](user-guide.md); for
installation see [INSTALL.md](../INSTALL.md).

## How settings resolve

Highest precedence first:

1. **OS environment variables** (`CIRCLEFLIX_*`) — win, with one exception: download limits saved on the Downloads page (`download-limits.json`) are loaded after them at worker startup (see the note under the table).
2. **`config.json`** in the config directory — written when you save
   in Settings (mode `0600`, since it may hold your TMDB token).
3. **Built-in defaults.**

Directory overrides (`CIRCLEFLIX_CONFIG_DIR` / `CIRCLEFLIX_STATE_DIR`)
additionally decide *where* `config.json` is loaded from. The resolved
directories themselves are never stored in the file.

Older `.env` and `settings.json` files in the config directory are
**ignored**. Until a `config.json` exists, startup warns about them
and they are listed as `legacy_config_ignored` in system status; once
you save settings once, the warning stops. Move any value you still
need into `config.json` or the environment.

## Where files live

| Install type | Config (`config.json`) | State (database, posters, caches, logs, backups) |
| --- | --- | --- |
| Windows installed | `%APPDATA%\CircleFlix\` | `%LOCALAPPDATA%\CircleFlix\` |
| Windows portable | `<exe folder>\data\` | `<exe folder>\data\state\` |
| Linux | `~/.config/circleflix/` | `~/.local/state/circleflix/` |
| Linux portable | `<exe folder>/data/` | `<exe folder>/data/state/` |

Locations follow the OS defaults (`XDG_CONFIG_HOME` / `XDG_STATE_HOME`
on Linux). Portable mode is selected by `CIRCLEFLIX_PORTABLE=1` or a
`portable.txt` marker beside the executable. A dev checkout using
`./run.sh` uses the same platform directories unless you set the
directory overrides.

## Settings reference

| Setting (`config.json` key) | Environment variable | Default | Applies |
| --- | --- | --- | --- |
| `library_path` | `CIRCLEFLIX_LIBRARY` (alias `CIRCLEFLIX_LIBRARY_PATH`) | `~/Videos/CircleLibrary` | Next start |
| `port` | `CIRCLEFLIX_PORT` | `18765` | Next start |
| `lan` | `CIRCLEFLIX_LAN` | `false` | Next start |
| `db_path` | `CIRCLEFLIX_DB_PATH` (aliases `CIRCLEFLIX_DATABASE_PATH`, `CIRCLEFLIX_DB`) | `<state dir>/circleflix.db` | Next start |
| `player_mode` | `CIRCLEFLIX_PLAYER` | `auto` (`auto`, `vlc`, `mpv`, or `none`) | Next start |
| `player_path` | `CIRCLEFLIX_PLAYER_PATH` | auto-detected | Next start |
| `tmdb_api_key` | `CIRCLEFLIX_TMDB_API_KEY` (alias `TMDB_API_KEY`) | *(empty)* | Next start |
| `aria2c_path` | `CIRCLEFLIX_ARIA2C_PATH` | found on `PATH` | Next start |
| `ffmpeg_path` | `CIRCLEFLIX_FFMPEG` | auto-detected or bundled | Next start |
| `ffprobe_path` | `CIRCLEFLIX_FFPROBE` | auto-detected or bundled | Next start |
| `pause_on_low_battery` | `CIRCLEFLIX_PAUSE_ON_LOW_BATTERY` | `true` | When a download starts (Linux only) |
| `update_check_enabled` | `CIRCLEFLIX_UPDATE_CHECK_ENABLED` | `true` | Immediately |
| `onboarded` | `CIRCLEFLIX_ONBOARDED` | `false` | Immediately (first-run wizard gate) |
| `notifications_enabled` | `CIRCLEFLIX_NOTIFICATIONS` | `true` | Immediately |
| `max_download_kbps` | `CIRCLEFLIX_MAX_DOWNLOAD_KBPS` | `0` (unlimited) | Immediately via the Downloads panel¹ |
| `max_concurrent_downloads` | `CIRCLEFLIX_MAX_CONCURRENT_DOWNLOADS` | `1` (range 1–4) | Immediately via the Downloads panel¹ |
| `max_connections_per_file` | `CIRCLEFLIX_DOWNLOAD_CONNECTIONS_PER_FILE` | `8` (range 1–16) | Immediately via the Downloads panel¹ |
| `stream_cache_max_bytes` | `CIRCLEFLIX_STREAM_CACHE_MAX_BYTES` | built-in cap | Next start |
| `stream_cache_max_age_seconds` | `CIRCLEFLIX_STREAM_CACHE_MAX_AGE_SECONDS` | `604800` (7 days) | Next start |

¹ The Downloads panel persists limits to `download-limits.json` in the
state directory; those saved values are loaded after the environment
at worker startup, so panel-saved limits win. The environment
variables only seed the defaults when no saved limits exist.

`config_dir` and `state_dir` are deliberately not in the table above:
they are environment-only resolution outputs (which directory
`config.json` is loaded from) and are never stored in the file.

A few settings also accept a shorter name in `config.json` only:
`player`, `ffmpeg`, `ffprobe`, and `notifications`.

## TMDB token

TMDB is an optional supplement. Enable it with a TMDB **Read Access
Token** (the long Bearer token from your TMDB account settings,
starting `eyJ…`) in Settings → Advanced & support (Movie and TV
details), or via
`CIRCLEFLIX_TMDB_API_KEY` / `tmdb_api_key`. The short v3 API key will
not work — searches here use Bearer auth. With no token, TMDB simply
contributes nothing. Settings responses never echo a configured token.

## Download limits

The Downloads page panel controls overall speed (entered in MB/s and stored as KB/s; `0` = unlimited),
concurrent downloads (1–4), and connections per file (1–16). Changes
apply to a running download engine immediately and persist to
`download-limits.json` in the state directory.

## Browser player cache

The built-in browser player streams a file through on-demand HLS
segments generated from the downloaded original (with a converted MP4
fallback where HLS is unsupported), and generates seek-preview
storyboard images lazily while you scrub. Segment and preview caches
are bounded by `stream_cache_max_bytes` and evicted by entry age
(`stream_cache_max_age_seconds`, as well as least-recently-used when
full). Usage and the cap are shown in the Downloads page Library
Storage card.

## Update check

At startup, when enabled, CircleFlix checks GitHub Releases at most
once a week and shows a banner in the app when a newer release exists.
**Check now** (Settings → Updates, or the tray menu) checks on demand.
The check sends no library data; disable it with
`update_check_enabled` / `CIRCLEFLIX_UPDATE_CHECK_ENABLED=0`. Dev
builds never touch the network for this.

## State files

| File (in the state dir unless noted) | Backup? | Notes |
| --- | --- | --- |
| `circleflix.db` | **Yes** | Titles, episodes, watch state, download jobs. Stop the app before copying (see [Backup & restore](../INSTALL.md#backup--restore)). |
| `circleflix.lock` | No | Single-instance lock file. |
| `backups/` | Yes | Automatic pre-upgrade snapshots (five newest kept). |
| `config.json` (config dir) | **Yes** | All settings, including your TMDB token. |
| `download-limits.json` | Optional | Saved Downloads panel limits. |
| `user-prefs.json` | Optional | Synced player preferences. |
| `posters/` | No | Downloaded artwork; re-downloaded on demand. |
| `thumb-cache/`, `stream-cache/` | No | Regenerable caches. |
| `logs/circleflix.log` | No | Rotating log. |
| `update-check.json` | No | Last update-check result. |
| `library-migration.json` | No | Transient state while moving the library folder. |

## Web addresses

View state lives in the URL, so Back/Forward, refresh, and copied
links reproduce the same view:

- **Home library:** `/?q=<search>&kind=tv|movie&filter=unwatched|downloaded&sort=rating_desc|az|year_desc|year_asc` (defaults are omitted from the URL).
- **Title pages:** `/title/<id>?season=<n>&episode=<episodeId>&filter=downloaded|unwatched`. An `episode=` link without a season derives the season from the episode and rewrites the address.
- **Add:** `/add?tab=url&url=<folderUrl>` auto-resolves the folder; `/add?post=<postId>` opens the preview for a search hit.
- **Browse:** `/browse?url=<folderUrl>` restores the exact folder.

Unknown addresses render an in-app "Page not found" page inside the
normal navigation.
