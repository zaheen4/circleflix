# AGENTS.md

Operational deltas for AI coding agents in this repository.
Binding rules live in [CONTRIBUTING.md](CONTRIBUTING.md)
(ground rules 1–10); if this file and CONTRIBUTING.md disagree,
CONTRIBUTING.md wins.

## Hard rules

- **Ask before pushing.** Local commits/merges are fine; pushing
  any branch or tag to a remote always needs the maintainer's
  explicit approval in the current conversation.
- **Lifecycle only.** Start/stop/restart via `./run.sh` (dev) or
  the installed service/tray (see [INSTALL.md](INSTALL.md)).
  Never kill by PID or port — the backend spawns children
  (download engine) that would orphan.
- **Secrets stay out.** `.env` is local-only: never commit it or
  print configured secret values. Settings responses must never
  echo a configured API key.

## Commands

- Dev run: build the frontend once (`cd frontend && npm install
  && npm run build` — `run.sh` serves the built frontend and
  does not build it), then `./run.sh`. Frontend-only dev:
  `npm run dev` in `frontend/` (Vite proxies `/api` and
  `/posters` to the backend).
- Verify in CI order: `uv run ruff check backend/` →
  `uv run ruff format --check backend/` →
  `uv run pytest -q` → `npm run build` (in `frontend/`).
  After editing Python, run `uv run ruff format <files>` first
  or the format gate fails (Ruff hooks: `.pre-commit-config.yaml`).
- Focused test: `uv run pytest -q backend/tests/<file>::<test>`.
  The suite is fully offline (transports faked); the idle smoke
  test additionally requires `RUN_IDLE_TEST=1`.
- Pyright has a pre-existing, non-blocking CI baseline: add no new
  errors, and do not mass-fix the baseline in feature commits.
- Docs-only pushes skip CI (`paths-ignore: **.md` in
  `.github/workflows/ci.yml`) — missing checks on a docs commit
  are expected.

## Gotchas

- Two gitignored generated frontend trees: `frontend/dist/`
  (dev) and `backend/app/_static/` (packaged `circleflix`
  command, staged by `packaging/build-wheel.sh`). Stale UI
  usually means a stale dist/staging, not a backend bug.
- Settings precedence, highest first: init kwargs > OS
  environment > `.env` > `settings.json` > defaults. File
  locations resolve from platform config/state directories in
  `backend/app/config.py`.
- aria2 is optional at runtime: the app boots and browses
  without it; downloads return 503 until it is installed.
- Idle cost is an invariant: no polling loops; live updates
  ride SSE. Upstream fetches stay sequential and descriptively
  identified (CONTRIBUTING.md ground rule 6).
- Parallel instances need separate config/state directories
  and ports via `CIRCLEFLIX_*` env vars; a second instance on
  the same port fails fast by design.

## Workflow conventions

Short-lived task branches, fast-forward merges only, `main`
always green, conventional commit prefixes. UI changes are
verified with screenshots at 1440px and 390px widths before
merge. Comments, commits, and docs stay factual with no session
narration or internal codenames; search the tree for personal
paths, hostnames, or credentials before committing docs or
config. Design constraints (one token system, shared `Button`
primitives, no decorative gradients or emoji icons, 44px
targets) are in CONTRIBUTING.md ground rule 7 — don't restate
or bypass them.

## Entry points

- `backend/app/main.py` — `create_app()` plus `serve()` (the
  `circleflix` console script; binds exactly as `run.sh`
  resolves Settings)
- `backend/app/config.py` — settings resolution, platform
  directories, legacy-data migration
- `backend/app/downloads/` — aria2 client, queue worker, SSE
  snapshots; `backend/app/playback.py` — player discovery and
  tracked-playback transports
- `packaging/` — Windows installer/portable, Linux scripts;
  releases build only from `v*` tags
  (`.github/workflows/release.yml`)

## Go rewrite (`experiment/go-rewrite` branch only)

This branch rewrites the backend in Go (see
`~/.opencode/plan/2026-12-15-circleflix-go-switch-plan.md`).
The Python sections above remain the parity reference until cutover.

- Verify with: `go build ./...`, `go vet ./...`, `go test ./...`,
  `golangci-lint run`. Run the touched package's tests before claiming done.
- `gofmt`/`goimports` on every edited `.go` file; never hand-format.
  `go mod tidy` after dependency changes; commit `go.mod`/`go.sum` together.
- Wrap errors with `%w`; no bare `panic` in library code;
  `context.Context` is the first parameter of blocking calls.
- Table-driven tests. Do not edit generated files (sqlc/OpenAPI output).
- Schema stays byte-identical through the port; migrations are embedded,
  versioned SQL files applied fail-closed at startup.
- Ports: Go dev instances use 18790+. Never touch 18788 (maintainer viewing
  instance), the spike seed DBs, or the Python branches/worktrees
  (`experiment/builtin-player`, `main`) — they belong to the original
  session. Python parity bugs go back via the maintainer, not patched here.
