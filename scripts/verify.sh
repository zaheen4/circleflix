#!/usr/bin/env bash
# Local mirror of the CI go + frontend + e2e-smoke jobs (.github/workflows/ci.yml).
# The e2e step is guarded: it runs only when e2e deps are installed and a
# chromium is available (CIRCLEFLIX_E2E_CHROMIUM or the Playwright cache),
# so verify.sh stays runnable fully offline.
# Run before pushing: if this passes, CI passes for the same code.
set -euo pipefail

cd "$(dirname "$0")/.."

echo "== gofmt (CI gate)"
test -z "$(gofmt -l .)" || { gofmt -l .; exit 1; }

echo "== codename scan (ground rule 10)"
if git grep -n -I -E '\bjudge\b|\bharsh\b|dogfood|(^|[(\[])Phase [0-9]|: Phase [0-9]|\bF-[0-9]{2}\b|(^|[(\[])M[0-9]+([^A-Za-z0-9]|$)' -- '*.go' '*.ts' '*.tsx' '*.md' '*.sh' '*.yml' '*.yaml' ':(exclude)scripts/verify.sh' ':(exclude).githooks/commit-msg'; then
  echo "internal codename(s) found in tree — see CONTRIBUTING ground rule 10" >&2
  exit 1
fi

echo "== commit-message narration scan"
# Local mirror of the commit-msg narration gate: catches history written
# with --no-verify or from clones without the hook installed. CI does not
# scan commit messages; this gate runs locally only.
MSG_RANGE="HEAD~20..HEAD"
if git rev-parse --verify -q origin/main >/dev/null 2>&1; then
  MSG_RANGE="origin/main..HEAD"
fi
if ! msg_count=$(git rev-list --count "$MSG_RANGE" 2>/dev/null); then
  if [ "$(git rev-parse --is-shallow-repository)" = true ]; then
    echo "  shallow clone: $MSG_RANGE unavailable; scanning the 20 newest commits" >&2
    msg_log=$(git --no-pager log --max-count=20 --format=%B HEAD)
  else
    echo "commit-message narration scan: cannot resolve range '$MSG_RANGE'" >&2
    exit 1
  fi
else
  if [ "$msg_count" -eq 0 ]; then
    # Empty range (detached checkout at/behind origin/main): scan the
    # newest commits from HEAD instead of silently passing.
    echo "  range $MSG_RANGE is empty; scanning the 20 newest commits from HEAD" >&2
    msg_log=$(git --no-pager log --max-count=20 --format=%B HEAD)
  else
    echo "  scanning $msg_count commit(s) in $MSG_RANGE"
    msg_log=$(git --no-pager log --format=%B "$MSG_RANGE")
  fi
fi
# Full read (no grep -q) so pipefail cannot turn SIGPIPE into a false pass.
# Keep this pattern in sync with .githooks/commit-msg. A grep exit
# above 1 (e.g. a malformed pattern) fails closed, never reads as clean.
scan_status=0
printf '%s\n' "$msg_log" | grep -Ei '\bjudge\b|\bharsh\b|dogfood|(^|[(\[])[Pp]hase [0-9]|: [Pp]hase [0-9]|\bF-[0-9]{2}\b|(^|[(\[])M[0-9]+([^A-Za-z0-9]|$)|verified live|live-verified|vm-verified|verified on the (windows|linux)|verified (by running|with (the )?tests?|via tests?)|manually verified|hand-tested|smoke[- ]tests? (pass|passed|on)|reproduced live|in this session|this session|subagent|verify\.sh (green|pass|passes|ok)|tested (on|in) (a |the )?(vm|virtual machine)' >/dev/null || scan_status=$?
if [ "$scan_status" -gt 1 ]; then
  echo "commit-message narration scan failed to run (grep exit $scan_status)" >&2
  exit 1
fi
if [ "$scan_status" -eq 0 ]; then
  echo "session/verification narration or internal codename found in commit messages — rewrite the message (see .githooks/commit-msg)" >&2
  exit 1
fi

echo "== go vet"
go vet ./...

echo "== go test"
go test -count=1 ./...

echo "== go test -race"
go test -race -count=1 ./...

echo "== windows cross-build + vet"
GOOS=windows CGO_ENABLED=0 go build ./...
GOOS=windows CGO_ENABLED=0 go vet ./...

echo "== golangci-lint"
command -v golangci-lint >/dev/null || { echo "golangci-lint not on PATH (CI pins v2.16.0)" >&2; exit 1; }
golangci-lint run

echo "== e2e smoke (guarded)"
if [ -d e2e/node_modules ] && { [ -n "${CIRCLEFLIX_E2E_CHROMIUM:-}" ] || [ -d "$HOME/.cache/ms-playwright" ]; }; then
  (cd e2e && bash build-binary.sh && npm test)
else
  echo "SKIP e2e: deps/browser absent (setup: cd e2e && npm install && npx playwright install chromium)"
fi

echo "== frontend build + test"
cd frontend
if [ ! -d node_modules ]; then
  npm ci
fi
npm run build
npm test

echo "verify OK"
