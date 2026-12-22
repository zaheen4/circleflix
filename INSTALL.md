# Installing CircleFlix

CircleFlix is local: server, database, and media library live on
your machine, with no account system. See [Security](#security)
before enabling any network access.

**Contents**

- [Requirements](#requirements)
- [Which install should I choose?](#which-install-should-i-choose)
- [Windows](#windows)
- [Linux](#linux)
- [Security](#security)
- [Troubleshooting](#troubleshooting)
- [Support](#support)

## Requirements

| Requirement | Details |
| --- | --- |
| Operating system | Windows 10/11; Linux — the script install needs a systemd user session, the portable zip runs on any Linux desktop |
| Download engine (aria2) | Bundled in the Windows installer and portable zip. On Linux, install your distribution's `aria2` package (`sudo apt install aria2`, `sudo pacman -S aria2`, or `sudo dnf install aria2`). Without it the app opens but downloads return `503`. |
| Video player (optional) | Any default player works for untracked playback. VLC, mpv, and MPC-HC/MPC-BE are tracked (resume position + watched state). The Windows installer can bundle mpv. The built-in browser player (episode row **More → Play in browser**) additionally needs `ffmpeg`/`ffprobe`: bundled as an optional Windows installer component and in the portable zips; on Linux script installs, install your distribution's `ffmpeg` package. Without them, external players are unaffected. |
| TMDB API key (optional) | For TMDB metadata, enter your own TMDB Read Access Token in the in-app Settings panel. TVmaze needs no key. |
| Disk space | Large. One season of 1080p TV is roughly 40–54 GiB. The storage guardrail rejects a download that needs more known bytes than the library drive has free (`409`, showing needed vs. free), and re-checks before every download starts. |

macOS is not supported.

## Which install should I choose?

| Install | Best for | Defaults | Needs |
| --- | --- | --- | --- |
| Setup.exe (Windows) | Everyday Windows use: per-user install with shortcuts and a tray icon. | Library `%USERPROFILE%\Videos\CircleLibrary` (chosen in the wizard); start-at-sign-in and desktop shortcut checked; aria2 bundled, mpv and ffmpeg tools optional components. | Windows 10/11; per-user install, no administrator rights needed. |
| Portable zip (Windows) | Trying CircleFlix without installing, or keeping everything in one folder. | Config and state beside the exe under `data\`; nothing registered with Windows; no autostart or shortcuts. | Windows 10/11; unzip anywhere and run `CircleFlix.exe`. |
| Linux script | Linux desktops: runs as a systemd user service. | systemd user service (linger reminder at install; see below); desktop entry; library default `~/Videos/CircleLibrary`. | systemd-based Linux; your distribution's `aria2` package for downloads (the app runs without it; downloads return `503`). |
| Linux portable zip | Try CircleFlix without the script install. | Single binary; portable mode keeps config/state under `data/` beside it. | Any Linux desktop; `ffmpeg`/`ffprobe` included for the browser player; `aria2` is **not** bundled — install your distribution's package. |

## Windows

### Installer

Download `CircleFlix-Setup-<version>.exe` from the GitHub release and
run it. Installation is per-user (no administrator rights needed).
The wizard pages, in order:

1. **Welcome** — introduction to the CircleFlix Setup wizard.
2. **License** — the MIT license text.
3. **Select Destination Location** — the install folder (default
   `%LOCALAPPDATA%\Programs\CircleFlix`).
4. **Library folder** — where downloaded series and movies are stored.
   Defaults to `%USERPROFILE%\Videos\CircleLibrary`; the page shows
   the free space on that drive. Pick a drive with room (see
   Requirements).
5. **Select Components** — two optional components, both unchecked by
   default:
   *Bundled mpv player (~35 MB download): tracked playback with resume
   via the mpv IPC pipe.* Check it only if you have no suitable
   VLC/mpv/MPC installed. *Bundled FFmpeg tools (~120 MB download):
   enables the built-in browser player (file probing and remuxing).*
   Check it only if you want to play in the browser and don't
   already have ffmpeg installed.
6. **Select Start Menu Folder** — the Start menu program group
   (default `CircleFlix`).
7. **Select Additional Tasks** — under *Additional shortcuts:*, both
   *Start CircleFlix at sign-in (background tray)* and *Create a
   desktop shortcut* are checked by default; uncheck either to skip it.
8. **Ready to Install** — review the settings, then click Install.
9. **Installing** — progress page (a running CircleFlix instance is
   closed first, see below).
10. **Finished** — *Launch CircleFlix* is checked, so finishing the
    wizard starts the app.

If a CircleFlix instance is already running, Setup closes it gracefully
before overwriting files (the same path is used for upgrades).

#### SmartScreen

Releases are currently unsigned, so Windows SmartScreen shows a
"Windows protected your PC" screen the first time you run a new
version's Setup. This is expected for unsigned software, not a virus
warning:

1. Click **More info**.
2. Click **Run anyway**.

You see it once per new version. Some PCs with Smart App Control
(SAC) enabled block unsigned apps outright, with no "Run anyway"
override — including the portable zip below, which carries the same
unsigned binary and is not a bypass. On an SAC machine, wait for a
signed release or use the Linux install on a Linux machine. On
non-SAC machines, the portable zip remains useful if you want no
installer.

### Portable zip

`CircleFlix-Portable-<version>-windows.zip` contains the same app with no
installer step:

1. Unzip it anywhere.
2. Run `CircleFlix.exe` beside `portable.txt`.
3. The `portable.txt` marker keeps config and data **beside the exe**
   in `data\`, instead of the usual per-user folders below.

Uninstall a portable install by quitting the app and deleting the
folder; nothing is registered with Windows.

### Tray app

The installed app runs as a tray icon; launching it again while
running just opens the browser. Right-click the tray icon for the
menu below, or launch CircleFlix from its Start menu shortcut:

- **Open CircleFlix** — open the app in your browser.
- **Open Library Folder** — open your library folder in Explorer.
- **View Log** — open the log file (see Troubleshooting).
- **Check for Updates** — check GitHub Releases now.
- **Restart** — stop and relaunch the app.
- **Quit** — stop the app (downloads keep their queue state and resume
  on the next start).

Finished downloads also raise a desktop notification on Windows
(disable all notifications with `CIRCLEFLIX_NOTIFICATIONS=0`).

### Where files live

| What | Location |
| --- | --- |
| Program | `%LOCALAPPDATA%\Programs\CircleFlix` |
| Config (`config.json`, in-app settings) | `%APPDATA%\CircleFlix` |
| State (database, posters, caches, logs, backups) | `%LOCALAPPDATA%\CircleFlix` — full file list in [Configuration](docs/configuration.md#state-files) |
| Media library | The folder you chose in Setup (default `%USERPROFILE%\Videos\CircleLibrary`) |

Portable installs keep config and state under `<exe folder>\data\`
instead. An existing in-app library choice is never overwritten by
Setup on upgrade.

### Players

CircleFlix detects your player automatically, in this order:
explicit setting, Windows default association, `PATH`, standard
install locations, then bundled mpv if you selected it. To override:
open **Settings → Playback**, choose a *Player mode* (Auto / VLC /
mpv / MPC / None), optionally set a *Player path*, then **Test** and
**Save player**. The panel shows the detected player and whether
playback will be tracked.

- **VLC** — tracked via its HTTP interface.
- **mpv** — tracked via IPC, including resume from your saved position.
- **MPC-HC/MPC-BE** — tracked via its web interface, but only if you
  enable it in MPC's preferences (Options → Player → Web Interface).
  Without it, MPC falls back to plain untracked launch.
- **Any other player** (PotPlayer, SMPlayer, Windows Media Player, …)
  plays untracked: the file opens in your default player, with
  position/watched tracking off. The panel says so plainly
  ("Playback starts in your default player without progress
  tracking").

### Updates

Download the new Setup and run it over the old install; config,
state, and library are kept. At startup, the app checks GitHub
Releases at most once a week (when enabled in Settings → Updates)
and shows a banner in the app when a newer release exists; the
tray's **Check for Updates** item checks on demand. Installing
stays manual. Turn the
check off or check immediately in **Settings → Updates** (**Check
now**) or via the tray's **Check for Updates**.

### Uninstall

Uninstall from Windows Settings ("Apps → CircleFlix → Uninstall").
By default this removes the program, shortcuts, and the sign-in task
only — your library, settings, and database are **kept**.

The uninstaller asks: *"Uninstall CircleFlix? By default your
library, settings, and database are kept. Delete them permanently as
well? This cannot be undone."* The default answer is **No**; answer
**Yes** only if you want everything permanently deleted. Silent
uninstalls always keep your data.

## Linux

Requires a systemd user session (the normal graphical login). The
installer at `packaging/linux/install.sh` installs the single-file
`circleflix` binary to `~/.local/bin`, creates a systemd **user**
service plus a desktop entry (the applications-menu entry launches
CircleFlix and opens your browser at the configured port, default
`18765`), seeds the library
path through the binary's own `configure` command, and health-checks
`/api/health` before finishing.

```sh
# from a repository checkout, installing a release binary you downloaded:
bash packaging/linux/install.sh --binary /path/to/CircleFlix-linux-amd64
```

Omit `--binary` to download the latest GitHub release binary
(`CircleFlix-linux-amd64`).

Preview everything first with `--dry-run` (prints every action and
file contents, changes nothing):

```sh
bash packaging/linux/install.sh --binary /path/to/CircleFlix-linux-amd64 --dry-run
```

Options (`bash packaging/linux/install.sh --help`):

| Flag | Effect |
| --- | --- |
| `--binary <path>` | Local binary to install (default: latest GitHub release binary URL) |
| `--library <path>` | Media library folder (default: prompt on a terminal, else `~/Videos/CircleLibrary`) |
| `--port <n>` | Loopback port for the service (default `18765`) |
| `--no-autostart` | Do not enable the service at boot (it is still started once for the health smoke; stop it with `systemctl --user stop circleflix`) |
| `--dry-run` | Print every action and file contents without changes |

`curl` and `sha256sum` are required only when downloading the
release binary: the download is verified against the release SHA-256
checksums and refused on mismatch (pass `--binary` to skip both). If `aria2c` is missing, the script prints a distribution
install hint (it does not install aria2 for you); the app still runs,
and downloads return `503` until aria2 is installed. The built-in
browser player additionally needs `ffmpeg`/`ffprobe` from your
distribution (`sudo apt install ffmpeg`, `sudo pacman -S ffmpeg`, or
`sudo dnf install ffmpeg`); external players work without them.

Re-running the installer is safe (it upgrades the binary): existing
config and library choices are preserved, and an unchanged unit is
left alone.

### Boot autostart and linger

`systemctl --user enable` starts the service at *login*. For start
at *boot, before login*, enable lingering once with `sudo`:

```sh
sudo loginctl enable-linger $USER
```

The installer checks linger state and prints this command when it is
off. Without linger the service still starts at login; with it, it
starts at boot and keeps running after logout.

### Day-to-day service commands

```sh
systemctl --user status circleflix      # state + recent log lines
systemctl --user restart circleflix     # restart (queue state preserved)
systemctl --user stop circleflix        # stop
journalctl --user -u circleflix -f      # live logs
```

Finished downloads raise a desktop notification via `notify-send`
where available (disable with `CIRCLEFLIX_NOTIFICATIONS=0`).

### Update

Download the new binary and re-run the installer (with `--binary`,
or omit it to fetch the latest release); config and library are
preserved. The weekly in-app update check (Settings → Updates) also
tells you when a new release exists.

### Uninstall

```sh
bash packaging/linux/uninstall.sh            # remove service, tool entry, desktop entry; keep config, state, and library
bash packaging/linux/uninstall.sh --purge    # additionally delete the config and state directories
bash packaging/linux/uninstall.sh --dry-run  # preview only
```

`--purge` deletes `~/.config/circleflix` and
`~/.local/state/circleflix` only. **The media library is never
deleted by the uninstaller**; it prints the retained library path.

### Where files live (Linux)

| What | Location |
| --- | --- |
| Config (`config.json`, in-app settings) | `~/.config/circleflix` |
| State (database, posters, caches, logs, backups) | `~/.local/state/circleflix` — full file list in [Configuration](docs/configuration.md#state-files) |
| Logs | `<state>/logs/circleflix.log`, plus journald for the service: `journalctl --user -u circleflix -f` |
| Service unit | `~/.config/systemd/user/circleflix.service` |
| Desktop entry | `~/.local/share/applications/circleflix.desktop` |
| Media library | Chosen at install (default `~/Videos/CircleLibrary`) |

Locations follow XDG defaults. The app also honors
`XDG_CONFIG_HOME`/`XDG_STATE_HOME`, the `CIRCLEFLIX_CONFIG_DIR`/
`CIRCLEFLIX_STATE_DIR` overrides, and portable mode
(`CIRCLEFLIX_PORTABLE=1`, or a `portable.txt` marker beside a frozen
exe) — config and state then live under the portable base directory
(`data/` and `data/state/`, respectively).

## Backup & restore

Stop CircleFlix first (systemd service, tray Quit, or close the console
run) — never copy database files while it is running. Then copy:

- the database (`circleflix.db`) from the state directory, plus
  `download-limits.json` and `posters/` beside it;
- `config.json` from the config directory (it holds your settings and
  TMDB token).

Caches (`thumb-cache/`, `stream-cache/`) and logs are regenerable and
can be skipped. The full file list is in
[Configuration](docs/configuration.md#state-files).

Before a schema upgrade, CircleFlix automatically writes a consistent
database snapshot to `<state dir>/backups/pre-migration-<timestamp>-v<N>.db`
(the five newest are kept). If an upgrade goes wrong, or you want to
return to the previous release:

1. Stop CircleFlix (above).
2. Copy the newest `pre-migration-*.db` from the backups folder over
   `circleflix.db` in the state directory, and delete any
   `circleflix.db-wal` / `circleflix.db-shm` beside it.
3. Re-install the previous release binary (Linux: re-run the
   installer with `--binary <previous binary>`; Windows: run the
   previous `CircleFlix-Setup-<version>.exe`).
4. Start CircleFlix again. Your library files were never touched;
   only the database reverted.

Opening a newer database with an older binary is safe: the app opens
read-only (browsing works, changes are refused with an explanation)
instead of risking the data. Update to the newer release to regain
write access.

## Security

CircleFlix binds to localhost by default and has no accounts or
authentication. LAN mode exposes the full app to your network — read
[SECURITY.md](SECURITY.md) before enabling it.

## Troubleshooting

- **Port already in use.** The app fails fast with a clear bind error
  when the configured port (default `18765`) is taken. Pick a free
  port: set `"port": <n>` in `config.json` (Linux:
  `~/.config/circleflix/config.json`, then
  `systemctl --user restart circleflix`; Windows:
  `%APPDATA%\CircleFlix\config.json`, then restart the app) — an
  OS-level `CIRCLEFLIX_PORT` environment variable overrides
  `config.json`, which is what the Linux installer's `--port <n>`
  writes into the service unit (`Environment=CIRCLEFLIX_PORT=<n>`)
  when you install with a non-default port.
  Launching the Windows tray app again while it runs simply opens the
  browser.
- **No player detected.** Open **Settings → Playback** and set
  *Player mode* and, if needed, the exact *Player path*; **Test** to
  verify, then **Save player**. On Windows, you can also re-run Setup
  and check the bundled-mpv component. For MPC tracking, first
  enable the web interface in MPC's preferences (above).
- **Where are the logs?** Windows installed:
  `%LOCALAPPDATA%\CircleFlix\logs\circleflix.log` (or tray → View
  Log). Windows portable:
  `<exe folder>\data\state\logs\circleflix.log`. Linux: the same
  state-directory log file, plus `journalctl --user -u circleflix -f`
  for the systemd service.
- **Debug launch (Windows).** From the install folder, run
  `.\CircleFlix.exe --console` to run in the foreground. The same log
  file is written in every mode (tray → **View Log**).

- **Downloads return `503`.** aria2c is not installed or not found.
  Install your distribution's `aria2` package on Linux (the Windows
  installer/portable bundle it), or set `CIRCLEFLIX_ARIA2C_PATH` in
  the environment / `aria2c_path` in `config.json` to its full path.

## Support

Support: see the Support section in [README.md](README.md#support).
