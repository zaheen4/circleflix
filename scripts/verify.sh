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
if git grep -n -I -E '\bjudge\b|\bharsh\b|dogfood|\bPhase [0-9]|\bF-[0-9]{2}\b' -- '*.go' '*.ts' '*.tsx' '*.md' '*.sh' '*.yml' '*.yaml' ':(exclude)scripts/verify.sh' ':(exclude).githooks/commit-msg'; then
  echo "internal codename(s) found in tree — see CONTRIBUTING ground rule 10" >&2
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
