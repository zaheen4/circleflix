# Contributing to CircleFlix

For contributors working from a checkout: [README.md](README.md)
documents features and usage, [INSTALL.md](INSTALL.md) covers packaged
installs, and the ground rules below are binding.

## Supported platforms

CircleFlix supports **Windows** and **Linux**. macOS is unsupported
(dropped entirely: no macOS build, CI, or fixes).

## Development setup

Prerequisites on both platforms:

- **uv** — the only Python toolchain needed. `uv run …` creates and
  uses the project venv (Python ≥ 3.12) automatically.
- **Python ≥ 3.12** — provided by `uv` (see `pyproject.toml`
  `requires-python`); no separate install needed.
- **Node** — only to build/run the frontend (`frontend/`). The
  README pins Node 24 for the frontend build.
- **aria2c** — the download engine. The app boots and browses without
  it, but downloads are unavailable (`POST /api/downloads` returns
  `503` until aria2 is installed). Set `CIRCLEFLIX_ARIA2C_PATH` if
  aria2c is not on `PATH`.
  - Linux: `sudo pacman -S aria2` (Arch), `sudo apt install aria2`
    (Debian), or your distribution's equivalent.
  - Windows: install aria2 and ensure `aria2c` is on `PATH`, or set
    `CIRCLEFLIX_ARIA2C_PATH` to its full path.

Optional: a TMDB Read Access Token in `.env` as `TMDB_API_KEY=…`
enables TMDB metadata. TVmaze (the primary source) needs no key.
Copy `.env.example` to `.env` to override port, library, limits, or
key. Never commit `.env` or any token (see `SECURITY.md`).

### Setup (both platforms)

```sh
git clone <this repository>
cd circleflix
cp .env.example .env        # optional; edit port/library/TMDB key as needed
```

```powershell
git clone <this repository>
cd circleflix
Copy-Item .env.example .env  # optional; edit port/library/TMDB key as needed
```

### Commands

| Task | Command | Details |
| --- | --- | --- |
| Setup | `cp .env.example .env` (optional) | [Development setup](#development-setup) |
| Run (dev) | `./run.sh` after one frontend build | [Run](#run) |
| Frontend dev loop | `cd frontend && npm run dev` | [Run](#run) |
| Backend tests | `uv run pytest -q` | [Test and build](#test-and-build) |
| Frontend build | `cd frontend && npm run build` | [Test and build](#test-and-build) |
| Format Python | `uv run ruff format <files>` | [Test and build](#test-and-build) |

## Run

Build the frontend once first (`./run.sh` serves the built frontend;
it does not build it):

```sh
cd frontend && npm install && npm run build && cd ..
```

Linux:

```sh
./run.sh            # http://localhost:18765
```

Windows (PowerShell, from the repository root — `127.0.0.1:18765`
are the Settings defaults; custom `.env` values such as
`CIRCLEFLIX_PORT` / `CIRCLEFLIX_LAN` require resolving the bind
address from Settings, as `run.sh` does via
`python -m app.config`):

```powershell
if ([string]::IsNullOrEmpty($env:PYTHONPATH)) { $env:PYTHONPATH = "backend" } else { $env:PYTHONPATH = "backend;$env:PYTHONPATH" }
$bindHost, $bindPort = (uv run python -m app.config) -split ' '
uv run uvicorn app.main:app --host $bindHost --port $bindPort
```

Frontend development (either platform): `cd frontend && npm run dev`
— the Vite dev server proxies `/api` to `:18765`.

## Test and build

```sh
uv run pytest -q                                # backend suite (offline)
cd frontend && npm install && npm run build     # frontend production build
```

The backend suite is green only if both `uv run pytest -q` and
`npm run build` pass. Tests are offline: aria2, HTTP transports, and
metadata clients are faked or injected.

## Commit conventions

- Small, focused commits with a conventional prefix: `feat:`,
  `fix:`, `docs:`, `build:`, `refactor:`, `test:`, `chore:`.
- Each commit leaves the tree green (suite + frontend build pass).
- `main` always stays shippable. Do not rewrite history after pushing.
- Releases use `vX.Y.Z` tags. The version is single-sourced in
  `pyproject.toml` (`project.version`) — bump it there only.
- Messages are factual and self-contained (see Ground rule 10).

## Testing expectations

- Tests ship with features; fixes ship with a regression test.
- Suite + frontend build green before every commit.
- A flaky test is a bug: fix it on sight, do not skip or retry around
  it silently.
- UI changes are verified at desktop (1440) and mobile (390) widths
  with screenshots before merge.

## Ground rules

These rules are binding for this project.

1. **Repository and history.** `main` is always shippable (suite and
   build green per commit). Commits are small, focused, and use
   conventional prefixes. No rewriting after push. Releases are
   tagged `vX.Y.Z`; the version is single-sourced in
   `pyproject.toml`.
2. **Versioning and changelog.** Semantic Versioning (the 0.x series
   until 1.0.0 is declared stable; the current release is 0.1.0).
   `CHANGELOG.md` follows
   Keep a Changelog, with a standing `Unreleased` section updated for
   every user-facing change. Data-format or library-layout changes
   always ship with a migration.
3. **Code standards.** All Python tooling is configured in
   `pyproject.toml`: Ruff lint + format are enforced in CI (pyright
   runs non-blocking against a known baseline that must not grow).
   TypeScript
   is strict via the build. A new dependency needs stated
   justification and a lockfile pin; prefer stdlib, then existing
   dependencies, then new ones.
4. **Testing gates.** Suite + frontend build green before commit. CI
   runs on every push and pull request on Linux and Windows
   (docs-only pushes skip CI; backend
   suite, lint, format, frontend build); the same checks run locally
   with the documented commands before committing. Tests ship with
   features, regression tests
   with fixes; flakes are bugs fixed on sight.
5. **Security and secrets.** Nothing secret is committed or logged.
   `uv.lock` is committed and installs use `--frozen`. Dependabot runs
   twice monthly (1st and 15th; see `.github/dependabot.yml`), grouped,
   with a 3-day cooldown and no auto-merge without green CI. See
   `SECURITY.md`.
6. **Performance charter.** Idle cost is near-zero (no polling loops;
   SSE/event-driven only) and CircleFTP politeness (sequential
   fetches, descriptive User-Agent, caches, backoff, guarded
   redirects) are review invariants for scheduler, scraper, and
   downloader changes.
7. **Design and UI.** One token system; no gradients or emoji icons;
   44px touch targets; shared `Button` primitives only. UI work is
   verified at 1440 and 390 widths with screenshots.
8. **Agent collaboration.** Substantial work starts from a written
   plan. Evidence before claims: run it and show the output. Secrets
   never appear in the repository, logs, or artifacts.
   Destructive or irreversible operations need explicit approval and
   a throwaway-fixture proof first. Stop processes only via the
   project's documented lifecycle commands (for example, stopping
   the `./run.sh` / `uvicorn` launcher) — never by killing PIDs or
   ports in a way that orphans child processes. Verification
   evidence is attached to the work product.
9. **Community and support.** This file plus `CODE_OF_CONDUCT.md`
   govern contributions. Supported platforms are Windows and Linux;
   macOS is unsupported. Support is best-effort on the latest release.
10. **No conversational fluff.** Comments explain why, concisely.
    Commit messages, docs, PRs, and release notes are factual and
    self-contained for a reader with zero conversation context: no
    session narration, no internal codenames or jargon, no grab-bag
    commits. Fluff is a review defect.

## Reporting bugs

Open a GitHub issue with:

- **OS** (and version) and how CircleFlix is run (dev checkout).
- **Player used** for playback (VLC / mpv / other / none), if
  the bug involves playback.
- **CircleFlix version** (`pyproject.toml` `version`, or the commit).
- **Steps to reproduce**, expected result, and actual result.
- **Logs**: the server console output from the `./run.sh` /
  `uvicorn` launch that produced the bug. Remove secrets before
  posting — never attach `.env`, tokens, or the database.

For security vulnerabilities, do not open a public issue; follow
`SECURITY.md`.
