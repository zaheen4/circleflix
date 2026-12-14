# Installing CircleFlix

CircleFlix is a local app: the server, database, and media library all
live on your machine. There is no account system. See
[Security](#security) before enabling any network access.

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
| Operating system | Windows 10/11, or Linux on a systemd-based distribution |
| Download engine (aria2) | Bundled in the Windows installer and portable zip. On Linux, install your distribution's `aria2` package (`sudo apt install aria2`, `sudo pacman -S aria2`, or `sudo dnf install aria2`). Without it the app opens but downloads return `503`. |
| Video player (optional) | Any default player works for untracked playback. VLC, mpv, and MPC-HC/MPC-BE are tracked (resume position + watched state). The Windows installer can bundle mpv. |
| TMDB API key (optional) | Bring your own TMDB Read Access Token if you want TMDB metadata; enter it in the in-app Settings panel. TVmaze works with no key. |
| Disk space | Large. One season of 1080p TV is roughly 40–54 GiB. The storage guardrail rejects a download that needs more known bytes than the library drive has free (`409`, showing needed vs. free), and re-checks before every download starts. |

macOS is unsupported in v1.

## Which install should I choose?

| | Setup.exe | Portable zip | Linux script |
| --- | --- | --- | --- |
| Best for | Everyday Windows use: per-user install with shortcuts and a tray icon. | Trying CircleFlix without installing, or keeping everything in one folder. | Linux desktops: runs as a systemd user service from boot. |
| Defaults | Library `%USERPROFILE%\Videos\CircleLibrary` (chosen in the wizard); start-at-sign-in and desktop shortcut checked; aria2 bundled, mpv an optional component. | Config and state beside the exe under `data\`; nothing registered with Windows; no autostart or shortcuts. | systemd user service with linger (starts at boot); desktop entry; library default `~/Videos/CircleLibrary`. |
| Needs | Windows 10/11; per-user install, no administrator rights needed. | Windows 10/11; unzip anywhere and run `CircleFlix.exe`. | systemd-based Linux; your distribution's `aria2` package. |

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
5. **Select Start Menu Folder** — the Start menu program group
   (default `CircleFlix`).
6. **Select Components** — one optional component:
   *Bundled mpv player (~35 MB download): tracked playback with resume
   via the mpv IPC pipe. Leave unchecked to use your own installed
   VLC/mpv/MPC instead.* It is unchecked by default; check it only if
   you have no suitable player installed.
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

You will see it once per new version. Some PCs with Smart App Control
(SAC) enabled block unsigned apps outright, with no "Run anyway"
override. The portable zip below contains the same unsigned binary
and is likewise blocked under SAC — it is not a bypass. On an SAC
machine the options are to wait for a signed release or to use the
Linux install on a Linux machine; the portable zip remains useful on
non-SAC machines that want no installer.

### Portable zip

`CircleFlix-Portable-<version>-windows.zip` contains the same app with no
installer step:

1. Unzip it anywhere.
2. Run `CircleFlix.exe` beside `portable.txt`.
3. The `portable.txt` marker keeps config and data **beside the exe**
   in a `data\` folder (instead of the usual per-user folders below).

To uninstall a portable install, quit the app and delete the folder.
Nothing is registered with Windows.

### Tray app

The installed app runs as a tray icon (second launch while it is
running just opens the browser). Right-click the tray icon for the
menu below, or launch CircleFlix from its Start menu shortcut. The
tray menu offers:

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
| Config (`.env`, in-app settings) | `%APPDATA%\CircleFlix` |
| State (database, posters, downloaded artwork, logs, update-check record) | `%LOCALAPPDATA%\CircleFlix` (`circleflix.db`, `logs\circleflix.log` inside it) |
| Media library | The folder you chose in Setup (default `%USERPROFILE%\Videos\CircleLibrary`) |

Portable installs keep config and state under `<exe folder>\data\`
instead. An existing in-app library choice is never overwritten by
Setup on upgrade.

### Players

CircleFlix detects your player automatically (explicit setting, then
the Windows default association, then `PATH`, then standard install
locations, then the bundled mpv if you selected it). To override it,
open **Settings → Playback**: choose a
*Player mode* (Auto / VLC / mpv / MPC / None), optionally set a
*Player path*, then use **Test** and **Save player**. The panel shows
what was detected and whether playback will be tracked.

- **VLC** — tracked via its HTTP interface.
- **mpv** — tracked via IPC, including resume from your saved position.
- **MPC-HC/MPC-BE** — tracked via its web interface, but only if you
  enable it in MPC's preferences (Options → Player → Web Interface).
  Without it, MPC falls back to plain untracked launch.
- **Any other player** (PotPlayer, SMPlayer, Windows Media Player, …)
  plays untracked: the file opens in your default player, but
  position/watched tracking stays off. The panel copy says so
  plainly ("Playback starts in your default player without progress
  tracking").

### Updates

Download the new version's Setup and run it over the old install;
your config, state, and library are kept. The app also checks GitHub
Releases at most once a week at startup and notifies you in-app (and
in the tray menu) when a newer release exists — installing it is
always manual. Turn the check off, or check immediately, in
**Settings → Updates** (**Check now**), or via
the tray's **Check for Updates**.

### Uninstall

Uninstall from Windows Settings ("Apps → CircleFlix → Uninstall").
By default this removes the program, shortcuts, and the sign-in task
only — your library, settings, and database are **kept**.

The uninstaller shows one danger option, unchecked by default:
**Delete my CircleFlix library, settings, and database (cannot be
undone)**. Check it only if you want everything permanently deleted.

## Linux

Requires a systemd user session (the normal graphical login). The
installer lives in the repository at `packaging/linux/install.sh`; it
installs the `circleflix` command with `uv tool`, creates a systemd
**user** service plus a desktop entry (the applications-menu entry
opens the app URL on the configured port, default `18765`), and health-checks
`/api/health` before finishing.

```sh
# from a repository checkout, installing a release wheel you downloaded:
bash packaging/linux/install.sh --wheel /path/to/circleflix-<version>-py3-none-any.whl
```

Omit `--wheel` to install the latest GitHub release wheel, or pass
`--wheel` with a local wheel file as above.

Preview everything first with `--dry-run` (prints every action and
file contents, changes nothing):

```sh
bash packaging/linux/install.sh --wheel /path/to/<wheel> --dry-run
```

Options (`bash packaging/linux/install.sh --help`):

| Flag | Effect |
| --- | --- |
| `--wheel <path>` | Local wheel file to install (default: latest GitHub release wheel URL) |
| `--library <path>` | Media library folder (default: prompt on a terminal, else `~/Videos/CircleLibrary`) |
| `--port <n>` | Loopback port in the generated config (default `18765`) |
| `--no-autostart` | Do not enable the service at boot (it is still started once for the health smoke; stop it with `systemctl --user stop circleflix`) |
| `--yes` | Bootstrap `uv` without prompting when `uv` is missing (downloads and runs the official uv installer from astral.sh) |
| `--dry-run` | Print every action and file contents without changes |

If `uv` is missing, the script shows the exact bootstrap command and
asks for confirmation (or uses `--yes`); it never bootstraps silently.
`python3` and `curl` must be present. If `aria2c` is missing, the
script prints an install hint for your distribution (it does not
install it for you) — the app still runs, downloads return `503`
until aria2 is installed.

Re-running the installer is safe (upgrades): an existing config
`~/.config/circleflix/.env` is kept, and an unchanged unit is left
alone.

### Boot autostart and linger

`systemctl --user enable` makes the service start at *login*. To also
start it at *boot, before login*, your user needs lingering enabled,
which requires `sudo` once:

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

Download the new wheel and re-run the installer with `--wheel`; your
config and library are preserved. The weekly in-app update check
(Settings → Updates) will also tell you when a new release
exists.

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
| Config (`.env`, in-app settings) | `~/.config/circleflix` |
| State (database, posters, limits) | `~/.local/state/circleflix` |
| Logs | journald: `journalctl --user -u circleflix -f` (the Linux `serve()` entry point writes no state log file) |
| Service unit | `~/.config/systemd/user/circleflix.service` |
| Desktop entry | `~/.local/share/applications/circleflix.desktop` |
| Media library | Chosen at install (default `~/Videos/CircleLibrary`) |

These locations follow XDG defaults. The app also honors
`XDG_CONFIG_HOME` / `XDG_STATE_HOME`, the `CIRCLEFLIX_CONFIG_DIR` /
`CIRCLEFLIX_STATE_DIR` environment overrides, and portable mode
(`CIRCLEFLIX_PORTABLE=1`, or a `portable.txt` marker beside a frozen
exe), which places config and state under the portable base directory
(`data/` and `data/state/` respectively).

## Security

- **Localhost by default.** The server binds `127.0.0.1:18765` and
  there are no accounts and no authentication. Anyone who can reach
  the running app on this machine can use it.
- **LAN mode is not authenticated.** Binding `0.0.0.0`
  (`CIRCLEFLIX_LAN=1` in the config `.env`, or `--lan` for dev runs)
  makes the app usable by anyone on your network. Do not
  port-forward it, and use the literal IP address in LAN mode.
- **Weekly update check.** At startup, at most once a week, the app
  asks the GitHub Releases API whether a newer release exists.
  Toggle it in **Settings → Updates**, or check
  on demand with **Check now**. No library data leaves the machine.
- **Secrets.** The config `.env` may hold your TMDB token; the Linux
  installer creates it mode `0600`. Treat the CircleFlix config
  folder like a password store: do not commit it, share it, or paste
  its contents into bug reports. See `SECURITY.md` for reporting
  vulnerabilities.

## Troubleshooting

- **Port already in use.** The app fails fast with a clear bind error
  when the configured port (default `18765`) is taken. Pick a free
  port in the config: on Linux set `CIRCLEFLIX_PORT=<n>` in
  `~/.config/circleflix/.env`, then run
  `systemctl --user restart circleflix`; on Windows set
  `CIRCLEFLIX_PORT` in `%APPDATA%\CircleFlix\.env` and restart the
  app. (The Linux installer's `--port` flag only seeds a newly
  created `.env`; re-running the installer does not rewrite an
  existing one.) A second launch of the Windows tray app while
  CircleFlix is running simply opens the browser.
- **No player detected.** Open **Settings → Playback**: set
  *Player mode* and, if needed, the exact *Player path*,
  then **Test** to verify it, then **Save player**. On Windows you can
  also re-run Setup and check the bundled-mpv component. For MPC
  tracking, enable the web interface in MPC's preferences first
  (above).
- **Where are the logs?** Windows installed:
  `%LOCALAPPDATA%\CircleFlix\logs\circleflix.log` (or tray → View
  Log). Windows portable:
  `<exe folder>\data\state\logs\circleflix.log`. Linux:
  `journalctl --user -u circleflix -f`.
- **Debug launch (Windows).** From the install folder, run the app in
  the foreground without the tray:

  ```powershell
  .\CircleFlix.exe --console
  ```

  The installed build is a windowed exe with no attached console, so
  console output may not be visible there. The reliable diagnostic
  path is the log file, written in every mode: tray → **View Log**,
  or `%LOCALAPPDATA%\CircleFlix\logs\circleflix.log` (portable:
  `<exe folder>\data\state\logs\circleflix.log`).

- **Downloads return `503`.** aria2c is not installed or not found.
  Install your distribution's `aria2` package on Linux (the Windows
  installer/portable bundle it), or set `CIRCLEFLIX_ARIA2C_PATH` to
  its full path in the config `.env`.

## Support

- Questions and general discussion:
  [GitHub Discussions](https://github.com/zaheen4/circleflix/discussions).
- Bugs:
  [open an issue with the bug report template](https://github.com/zaheen4/circleflix/issues/new?template=bug_report.yml)
  — it asks for your version, platform, and logs with secrets removed.
- Vulnerabilities: please report privately via
  [GitHub security advisories](https://github.com/zaheen4/circleflix/security/advisories/new)
  (see [SECURITY.md](SECURITY.md)); do not open a public issue.
- Contributions: see [CONTRIBUTING.md](CONTRIBUTING.md) for the
  development setup and the project's ground rules.
