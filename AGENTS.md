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
- **Secrets stay out.** Config files are local-only: never commit
  them or print configured secret values. Settings responses must
  never echo a configured API key.

## Commands

- Dev run: `./run.sh` (stages the frontend, builds the Go binary,
  runs `--console`; `--lan` binds `0.0.0.0`). Frontend-only dev:
  `npm run dev` in `frontend/` (Vite proxies `/api` and `/posters`
  to the backend).
- Verify: `./scripts/verify.sh` (mirrors CI: gofmt gate → vet →
  test → race → Windows cross-build/vet → golangci-lint → frontend
  build + test). After editing Go, run `gofmt -w`/`goimports` on
  the touched files first or the format gate fails.
- Focused test: `go test -run TestName ./internal/...` (add
  `-count=1` to bypass cache). Suites are fully offline (transports
  faked). Frontend: `npm test` in `frontend/`.
- Docs-only pushes skip CI (`paths-ignore: **.md` in
  `.github/workflows/ci.yml`) — missing checks on a docs commit
  are expected.

## Command efficiency (local + VM)

- **Batch independent calls** in one block; one shell invocation per
  question, not per probe. Prefer `timeout <n> <cmd>` inside the
  command over tool-level waits, and never start a server in the
  same invocation that screenshots/tests it — start it detached
  with its own timeout, then act in the next call.
- **Verify:** use `cfv` (≈ `verify.sh` with
  `CIRCLEFLIX_E2E_PORT=18801` + system Chromium) to dodge the
  occupied 18799 test port and the missing Playwright download;
  `cfq` is the quick gate (gofmt + vet + Go/frontend tests, no
  race/e2e) for iteration. One-shot probes: `cfvm` (VM container +
  guest + app status in a single call).
- **Windows VM:** one staged `.ps1` per task via `cfssh run`
  (never many single-line round trips), dot-sourcing
  `~/Windows/cf-lib.ps1` (progress-to-share-log, bounded waits,
  hash-cached local Setup copy — UNC execution hangs). Template:
  `~/Windows/cf-guest-template.ps1`. Run `cfclean` periodically to
  archive stale share scripts; archived campaigns live in
  `~/Windows/archive/2026-12-campaigns/`.
- **Screenshots:** drive system Chromium through Playwright
  (`e2e/node_modules/playwright`, `executablePath:
  /usr/bin/chromium`); the chromium CLI screenshot hangs on pages
  holding SSE connections.
- **Linux container tests:** rootful Docker, `--privileged
  --cgroupns=host --network host --entrypoint /sbin/init` on
  `archlinux` (rootless Podman cannot create user-manager cgroups
  and its proxy breaks egress); install `python` in-container for
  the staged release server, start the test user's manager via
  `runuser … systemd --user` + `XDG_RUNTIME_DIR` socket.

## Gotchas

- Two gitignored generated frontend trees: `frontend/dist/`
  (build output) and `frontend/embed/` (staged by
  `packaging/stage-frontend.sh` before `go build`; restore it
  afterwards with `git checkout -- frontend/embed`). Stale UI
  usually means a stale dist/staging, not a backend bug.
- Settings precedence, highest first: OS environment >
  `config.json` > defaults. Directory locations resolve from
  platform config/state directories in `internal/config`
  (`CIRCLEFLIX_CONFIG_DIR` / `CIRCLEFLIX_STATE_DIR` override).
- aria2 is optional at runtime: the app boots and browses
  without it; downloads return 503 until it is installed.
- Idle cost is an invariant: no polling loops; live updates
  ride SSE. Upstream fetches stay sequential and descriptively
  identified (CONTRIBUTING.md ground rule 6).
- Parallel instances need separate config/state directories
  and ports via `CIRCLEFLIX_*` env vars; a second instance on
  the same port fails fast by design. Dev/test instances use
  ports 18790+; never use 18788 (maintainer instance).

## Workflow conventions

Short-lived task branches, fast-forward merges only, `main`
always green. Commits are one reviewable unit (CONTRIBUTING
ground rule 1): subject ≤72 chars with conventional prefix, body
required for multi-file commits, task-branch iteration squashed
before landing; the `.githooks/commit-msg` gate and the
verify.sh codename and narration scans enforce this
(`git config core.hooksPath .githooks` once per clone). The
`commit-check: skip` trailer relaxes length/shape checks only (never
codenames or narration); long body lines warn rather than fail. UI changes are
verified with screenshots at 1440px and 390px widths before
merge. Comments, commits, and docs stay factual with no session
narration or internal codenames. Commit messages state the change
and why — never how it was tested, verified, or discussed (the
`.githooks/commit-msg` narration gate enforces this mechanically;
never bypass it with `--no-verify`, rewrite the message instead).
Search the tree for personal
paths, hostnames, or credentials before committing docs or
config. Design constraints (one token system, shared `Button`
primitives, no decorative gradients or emoji icons, 44px
targets) are in CONTRIBUTING.md ground rule 7 — don't restate
or bypass them.

## Entry points

- `cmd/circleflix/main.go` — `serve()` (console script/tray;
  binds exactly as `run.sh` resolves Settings)
- `internal/config/` — settings resolution, platform
  directories
- `internal/api/` — HTTP API (settings, downloads, playback,
  library); `internal/downloads/` — aria2 client, queue worker,
  SSE snapshots; `internal/playback/` — player discovery and
  tracked-playback transports; `internal/db/` + `migrations/` —
  SQLite store and embedded schema migrations
- `packaging/` — Windows installer/portable, Linux scripts;
  releases build only from `v*` tags
  (`.github/workflows/release.yml`)
- `cmd/circleflix/cli*.go` — script/agent CLI verbs;
  `internal/updateinstall/` — shared verify+swap+restart update path

## CLI contract (agent surface)

Verbs (thin loopback-API clients unless noted): `doctor`, `status`,
`list`, `search`, `open`, `update`, `version`, plus installer-facing
`configure`. `circleflix --help` and `--version` exit 0; per-verb
`--help`/`help <verb>` print that verb's usage, and `--help --json`
(anywhere) prints the machine-readable schema (verbs, flags with
types/enums, exit codes, env vars) for agent discovery instead of
parsing prose. `--fields` names are validated against the payload:
unknown names exit 2 listing the valid fields. `doctor` prefers
paths reported by the service (`/api/settings`) over its own local
config resolution when the service is up.

- **Format:** `--format auto|text|json` with `--json` alias; `auto`
  is JSON when stdout is piped, text on a terminal. Explicit wins.
  Data goes to stdout only; diagnostics to stderr.
- **Envelopes:** collections are `{"items":[...],"total":N}` plus
  `"truncated":true` when `--limit` caps output; `--fields` names
  mirror API JSON fields exactly; single records are bare objects.
  Empty results are success (`total: 0`), never an error code.
- **Exit codes:** 0 success · 1 general · 2 usage/validation ·
  4 not-found · 5 conflict · 6 confirmation-required ·
  7 service-down/upstream. JSON-mode errors end stderr with
  `{"error":{"kind","message","hint","retryable"}}`; text mode
  prints `error:`/`hint:` lines. Bad enum values list the valid ones.
- **Safety:** never prompt — flags/env/stdin only. Mutations require
  `--yes` when stdin is not a TTY (else exit 6) and support
  `--dry-run`. `configure` keeps its legacy `key=value` stdout
  (installers parse the first line); do not change its format.
- **Recipes:** `circleflix doctor` first when something is off
  (exits 7 with the report still printed when the service is down);
  `circleflix list --kind tv --fields id,name,year --limit 20`;
  `circleflix search "<words>"`; `circleflix update` to check,
  `circleflix update --install --yes` to install on Linux.

New verbs must follow this contract from day one; add the verb to
`cliVerbs` in `main.go`, register help text, and pin exit codes in
`cli_test.go`.

## Go rules

- `gofmt`/`goimports` on every edited `.go` file; never
  hand-format. `go mod tidy` after dependency changes; commit
  `go.mod`/`go.sum` together.
- Wrap errors with `%w`; no bare `panic` in library code;
  `context.Context` is the first parameter of blocking calls.
- Table-driven tests. Do not edit generated files (sqlc/OpenAPI
  output).
- Migrations are embedded, versioned SQL files applied
  fail-closed at startup; released migrations are never edited.
