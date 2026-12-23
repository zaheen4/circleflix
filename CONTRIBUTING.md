# Contributing to CircleFlix

Working from a checkout? [README.md](README.md) documents features
and usage, [INSTALL.md](INSTALL.md) covers packaged installs, and the
ground rules below are binding.

## Supported platforms

CircleFlix supports **Windows** and **Linux only**. macOS is
unsupported: no macOS build, CI, or fixes.

## Development setup

Prerequisites on both platforms:

- **Go** — the version pinned in `go.mod`. The backend, tray/shell,
  and packaging helpers are Go; running the app needs no Python
  (portable-zip packaging uses `python3` to create the archive).
- **Node 24** — to build/run the frontend (`frontend/`); CI and
  the frontend lockfile target Node 24.
- **aria2c** — the download engine. The app boots and browses without
  it; downloads are unavailable (`POST /api/downloads` returns `503`)
  until aria2 is installed. Set `CIRCLEFLIX_ARIA2C_PATH` if aria2c is
  not on `PATH`.
  - Linux: `sudo pacman -S aria2` (Arch), `sudo apt install aria2`
    (Debian), or your distribution's equivalent.
  - Windows: packaged builds bundle `aria2c.exe` beside the app and
    find it automatically; for a bare dev binary, install aria2 and
    ensure `aria2c` is on `PATH`, or set `CIRCLEFLIX_ARIA2C_PATH`.

Optional: put a TMDB Read Access Token in the in-app Settings panel
(or the `CIRCLEFLIX_TMDB_API_KEY` environment variable) to enable
TMDB metadata. TVmaze (the primary source) needs no key. Day-to-day
settings (player, library, metadata, updates, download limits) live
in the Settings UI; the rest (port, LAN, tool paths, cache caps,
battery, notifications) are set in `config.json` or the environment —
see [`docs/configuration.md`](docs/configuration.md). Environment
variables override `config.json`, except download limits saved on
the Downloads page.
Never commit tokens or a filled-in config (see `SECURITY.md`).

### Setup (both platforms)

```sh
git clone https://github.com/zaheen4/circleflix.git
cd circleflix
git config core.hooksPath .githooks   # commit-message gate (ground rule 1)
# optional: the first ./run.sh installs frontend deps itself (npm ci)
```

New to the codebase? Start with [`docs/architecture.md`](docs/architecture.md);
every setting is listed in [`docs/configuration.md`](docs/configuration.md).

### Commands

| Task | Command | Details |
| --- | --- | --- |
| Verify (CI mirror) | `./scripts/verify.sh` | [Test and build](#test-and-build) |
| Run (dev) | `./run.sh` | [Run](#run) |
| Frontend dev loop | `cd frontend && npm run dev` | [Run](#run) |
| Focused Go test | `go test -run TestName ./internal/...` | [Test and build](#test-and-build) |
| Format Go | `gofmt -w <files>` (plus `goimports` where imports change) | [Test and build](#test-and-build) |

## Run

`./run.sh` is the dev lifecycle entry point: it stages the built
frontend into the Go embed tree, builds `dist/CircleFlix`, and runs
it in `--console` mode (pass `--lan` to bind `0.0.0.0` via
`CIRCLEFLIX_LAN=1`). Start/stop/restart dev instances only through
`run.sh` or the installed service/tray — never kill by PID or port
(the backend spawns children, e.g. aria2, that would orphan).

```sh
./run.sh            # http://localhost:18765 (Settings defaults)
./run.sh --lan      # LAN bind, with the startup warning
```

Windows: run `./run.sh` from Git Bash, or do the equivalent by hand
after staging the frontend (`bash packaging/stage-frontend.sh`),
then `go build -o dist/CircleFlix.exe ./cmd/circleflix` and run
`dist/CircleFlix.exe --console`.

Frontend development (either platform): `cd frontend && npm run dev`
— the Vite dev server proxies `/api` and `/posters` to the backend.

## Test and build

```sh
./scripts/verify.sh    # gofmt gate, vet, tests (incl. -race), Windows
                       # cross-build+vet, golangci-lint, frontend build+test
```

`scripts/verify.sh` mirrors the CI `go` and `frontend` jobs (its
`e2e` step runs when the suite's dependencies and a browser are
present and skips cleanly otherwise);
run it before pushing. Focused tests while iterating:
`go test -run TestName ./internal/...` (add `-count=1` to bypass the
test cache) and `npm test` in `frontend/`. Tests are offline: fake or
inject aria2, HTTP transports, and metadata clients.

Test tiers, by what each is for: Go tests pin API/DB/worker behavior;
the Vitest suite pins frontend logic (player seek/HLS math, gestures,
keyboards, formatting) in jsdom; the Playwright smoke suite in `e2e/`
drives the built binary in a real browser (page renders without
console errors, navigation, keyboard flow, 390px layout, plain error
surfaces) seeded from the committed upgrade fixture (`testdata/upgrade/v1.db`). Page-level behavior
belongs in `e2e/`, not in jsdom page tests with mocked fetches.

```sh
cd e2e && npm install && npm run build-binary && npx playwright install chromium && npm test
# local shortcut: CIRCLEFLIX_E2E_CHROMIUM=/usr/bin/chromium (system chromium)
```

## Ground rules

These rules are binding for this project.

1. **Repository and history.** `main` is always shippable (suite and
   build green per commit — each commit leaves the tree green).
   Each commit is **one reviewable unit**: a coherent change a
   reviewer can hold in their head. Iterating on one surface (fix,
   polish, re-fix) folds into that surface's commit — squash or
   fixup on the task branch before landing — instead of landing one
   commit per glitch. Conversely, unrelated fixes never share a
   commit, however they were discovered. Messages use conventional
   prefixes (`feat:`, `fix:`, `docs:`, `perf:`, `refactor:`,
   `test:`, `build:`, `ci:`, `chore:`), with a scope naming the area
   (`fix(api):`, `feat(frontend):`) when one applies. Subject is at
   most 72 characters and states the outcome; a commit touching more
   than one file must carry a body saying why, with evidence (tests
   run, measurements) where relevant. A `commit-msg` hook enforces
   this locally (enable once per clone: `git config core.hooksPath
   .githooks`; exceptional commits may add a `commit-check: skip`
   trailer — review will ask about every one). Messages and tree
   alike must avoid internal process codenames (review-phase
   labels, finding codes, milestone tags — ground rule 10); the
   hook rejects them in messages and `scripts/verify.sh` scans
   the tree for them. No rewriting after
   push. Releases are tagged `vX.Y.Z`
   from green `main`; the tag is the single version source — release
   builds stamp it (`-X main.version`, and the Windows version
   resource derives from it at build time), while unstamped dev
   builds report the sentinel `dev`. Never edit version strings to
   prepare a release. Commit messages are factual and
   self-contained (see Ground rule 10).
2. **Versioning and changelog.** Semantic Versioning (the 0.x series
   until 1.0.0 is declared stable; the exact next version is set
   by the release tag at release time).
   `CHANGELOG.md` follows Keep a Changelog, with a standing
   `Unreleased` section updated for every user-facing change.
   Data-format or library-layout changes always ship with a
   migration.

   Writing the changelog:

   - Audience is the end user: describe the visible effect, not the
     implementation. No commit hashes, file paths, or internal
     codenames in entries.
   - Add the entry to `[Unreleased]` in the same commit as the
     user-facing change. Internal refactors, tests, and docs get no
     entry unless a user can see the difference.
   - Use only `Added` / `Changed` / `Deprecated` / `Removed` /
     `Fixed` / `Security`; omit empty categories. One bullet per
     user-visible outcome, roughly 40 words or fewer.
   - `Removed`/`Changed` entries affecting user data or settings
     must say what happens on upgrade and what (if anything) the
     user must do.
   - Security fixes name the user impact only, never exploit detail.
   - At release: move `[Unreleased]` into `## [X.Y.Z] - YYYY-MM-DD`,
     add compare links for the new version and the previous one,
     and leave `[Unreleased]` empty. The release workflow extracts
     the tagged version's section verbatim as the GitHub release
     notes and fails if it is missing.
3. **Code standards.** Go tooling is configured in-repo: `gofmt`/
   `goimports` on every edited `.go` file (never hand-format),
   `go vet`, and `golangci-lint` at the version pinned in CI.
   Wrap errors with `%w`; no bare `panic` in library code;
   `context.Context` is the first parameter of blocking calls.
   Migrations are embedded, versioned SQL files applied fail-closed
   at startup; schema changes never edit released migrations.
   Generated code (sqlc/OpenAPI output) is never hand-edited.
   TypeScript is strict via the build. A new dependency needs stated
   justification and a lockfile pin (`go.mod`/`go.sum` committed
   together via `go mod tidy`, `frontend/package-lock.json`); prefer
   stdlib, then existing dependencies, then new ones.
4. **Testing gates.** `scripts/verify.sh` green before committing.
   CI runs on every push and pull request on Linux and Windows
   (docs-only pushes skip CI; jobs: Go build/vet/test incl. executed
   Windows tests and `-race`, frontend build/test, e2e browser smoke, packaging smoke,
   workflow lint; a weekly dependency audit runs on schedule). Ship tests with features and regression tests
   with fixes; treat flakes as bugs and fix them on sight — never
   skip or retry around a flaky test silently.
5. **Security and secrets.** Nothing secret is committed or logged,
   and settings responses never echo a configured API key.
   `config.json` is written mode `0600` atomically. Dependabot runs
   twice monthly (1st and 15th; see `.github/dependabot.yml`:
   `gomod`, `npm`, `github-actions`), grouped, with a 3-day
   cooldown; never auto-merge without green CI. See `SECURITY.md`.
6. **Performance charter.** Idle cost is near-zero (no polling loops;
   SSE/event-driven only) and CircleFTP politeness (bounded-
   concurrency network fetches capped at 4 in flight, descriptive
   User-Agent, caches, backoff, guarded redirects) are review
   invariants for scheduler, scraper, and downloader changes.
   Local filesystem walks (import scan) are not network fetches and
   may use their own bounded pool (8 workers).
7. **Design and UI.** Follow [`docs/design-system.md`](docs/design-system.md):
   one token system, shared `Button` primitives, 44px targets, no
   decorative gradients or emoji icons. Verify UI work with
   screenshots at desktop (1440px) and phone (390px) widths before
   merge.
8. **Agent collaboration.** Substantial work starts from a written
   plan. Evidence before claims: run it and show the output. Never
   put secrets in the repository, logs, or artifacts. Get explicit
   approval and a throwaway-fixture proof first for destructive or
   irreversible operations. Stop processes only via documented
   lifecycle commands (`./run.sh`, the installed service/tray) —
   never by killing PIDs or ports, which orphans child processes.
   Attach verification evidence to the work product.
9. **Community and support.** This file plus `CODE_OF_CONDUCT.md`
   govern contributions. Supported platforms are Windows and Linux;
   macOS is unsupported. Support is best-effort on the latest release.
10. **No conversational fluff.** Comments explain why, concisely.
    Write commit messages, docs, PRs, and release notes factual and
    self-contained for a reader with zero conversation context: no
    session narration, internal codenames, jargon, or grab-bag
    commits. Treat fluff as a review defect.

## Reporting bugs

Open a GitHub issue with:

- **OS** (and version) and how CircleFlix is run (dev checkout or
  installed).
- **Player used** for playback (VLC / mpv / other / none), if
  the bug involves playback.
- **CircleFlix version** (Settings → About, or the commit for `dev`
  builds).
- **Steps to reproduce**, expected result, and actual result.
- **Logs**: the server log from the `./run.sh` console launch or the
  state-directory log file (see INSTALL.md path tables). Remove
  secrets before posting — never attach `config.json`, tokens, or
  the database.

For security vulnerabilities, do not open a public issue; follow
`SECURITY.md`.
