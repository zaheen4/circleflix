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

Search CircleFTP or paste a folder link. CircleFlix turns it into
seasons and episodes, fills in artwork and metadata (TVmaze by default,
TMDB optional), downloads with aria2 into a folder layout other media
servers can read as-is, and remembers what you've watched and where you
stopped. Everything runs on your own machine — no accounts, no
telemetry, and near-zero cost when idle.

![CircleFlix demo: browsing the library grid, opening a series page, and viewing downloads](packaging/assets/readme/demo.gif)

![CircleFlix title page](packaging/assets/readme/title.png)

Title page: hero artwork and actions over episode rows with download and watched state.

![CircleFlix downloads page](packaging/assets/readme/downloads.png)

Downloads page: queue and library storage in a two-column layout, with download limits in the rail.

## What it does

- **Browse and add** — search CircleFTP posts in-app or paste a folder URL; everything resolves into seasons and episodes with artwork and metadata.
- **Download your way** — speed/concurrency limits, queue priorities, pause/resume, auto-retry, and keep-next-episode automation.
- **Watch anywhere** — tracked playback in VLC or mpv (resume position and watched state), or the built-in browser player for files your browser can decode.
- **Pick up where you left off** — Continue Watching, per-episode progress, and automatic watched marking.
- **Import what you already have** — scan a local folder and move files into the library, or move the whole library to a new folder when you update its location.
- **Clean up safely** — delete watched or unwatched downloaded files while keeping library entries and watch history.
- **Jellyfin-compatible layout** — files land in `TV/<Show> (<year>)/Season NN/…` naming that Jellyfin and similar servers pick up unchanged.

## Quick start

Linux (verified download, then install):

```sh
tmpdir=$(mktemp -d)
curl -fsSLo "$tmpdir/install.sh" https://github.com/zaheen4/circleflix/releases/latest/download/install.sh
curl -fsSLo "$tmpdir/SHA256SUMS.txt" https://github.com/zaheen4/circleflix/releases/latest/download/SHA256SUMS.txt
(cd "$tmpdir" && grep ' install.sh$' SHA256SUMS.txt | sha256sum -c - && bash install.sh)
rm -rf "$tmpdir"
```

The checksum must pass before the script runs; the installer then
verifies the binary download the same way. Prefer clicking through?
Download the release assets from the
[latest release](https://github.com/zaheen4/circleflix/releases/latest)
and follow [INSTALL.md](INSTALL.md) (Windows installer/portable zip,
Linux script and portable zip).

1. Open CircleFlix in your browser (it starts automatically).
2. First run shows a short setup wizard: pick your library folder,
   see which tools were found, and choose weekly update checks. You
   can skip any step and rerun it from Settings → Advanced.
3. Use **Add title** to search or paste a CircleFTP link, then download and play.

Day-to-day checks from a terminal:

```sh
circleflix doctor   # service, paths, tools, port — start here when something is off
circleflix status   # queue summary
circleflix open     # open the UI
```

Running from source instead: `./run.sh` builds everything and serves
the app at `http://localhost:18765`.

## Requirements at a glance

The app itself needs nothing installed — it's a single binary with the
interface embedded. Downloads need the aria2 download engine (bundled
in the Windows installer and portable zip; install your distribution's
`aria2` package on Linux). The browser player additionally needs
`ffmpeg`/`ffprobe` (bundled in the portable zips and as an optional
Windows installer component; install your distribution's `ffmpeg`
package on Linux). Building from source needs Go 1.27+ and Node 24.
Details: [INSTALL.md](INSTALL.md#requirements).

## Documentation

| Document | What it's for |
| --- | --- |
| [INSTALL.md](INSTALL.md) | Installing, updating, backing up, and troubleshooting on Windows and Linux |
| [User Guide](docs/user-guide.md) | Day-to-day tasks: browsing, adding, downloading, watching, importing, cleanup, settings |
| [Configuration](docs/configuration.md) | Every setting and environment variable, file locations, web addresses |
| [Command line](docs/cli.md) | `circleflix doctor/status/list/search/open/update` reference: formats, exit codes, examples |
| [Architecture](docs/architecture.md) | How it works underneath: components, security model, fetching policy, upgrades, idle cost |
| [Design System](docs/design-system.md) | UI tokens, shared controls, and interface rules (contributors) |
| [CONTRIBUTING.md](CONTRIBUTING.md) | Development setup, test tiers, ground rules |
| [SECURITY.md](SECURITY.md) | Supported versions, scope, and how to report a vulnerability |
| [CHANGELOG.md](CHANGELOG.md) | Release notes by version |

## Privacy and trust

CircleFlix is local-first: no accounts, no telemetry; your library and
database stay on the machine. Network activity is limited to requests
you initiate — CircleFTP fetches, metadata lookups (TVmaze, and TMDB
only with your token), and a weekly check for new releases (disable in
Settings → Updates; it sends no library data). The server binds to
localhost by default; LAN mode has no authentication — see
[SECURITY.md](SECURITY.md) before enabling it.

Releases are unsigned (SmartScreen may warn on first run — see
[INSTALL.md](INSTALL.md#smartscreen)). Each release publishes SHA-256
checksums (`SHA256SUMS.txt`) with GitHub build-provenance attestations.

## Support

- Questions and general discussion:
  [GitHub Discussions](https://github.com/zaheen4/circleflix/discussions).
- Bugs and feature requests:
  [open an issue](https://github.com/zaheen4/circleflix/issues/new/choose)
  — bug reports ask for your version, platform, and relevant log
  excerpts with secrets removed.
- Vulnerabilities: please report privately via
  [GitHub security advisories](https://github.com/zaheen4/circleflix/security/advisories/new)
  (see [SECURITY.md](SECURITY.md)); do not open a public issue.

## License

CircleFlix is released under the MIT License — see [LICENSE](LICENSE).
