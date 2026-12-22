#!/usr/bin/env bash
# Build the Go binary (with the real frontend embedded) into e2e/bin/
# for the Playwright smoke suite. Mirrors run.sh's staging dance and
# restores the committed placeholder embed tree afterwards.
set -euo pipefail

cd "$(dirname "$0")/.."

bash packaging/stage-frontend.sh

mkdir -p e2e/bin
go build -o e2e/bin/circleflix ./cmd/circleflix

git checkout -- frontend/embed >/dev/null 2>&1 || true
git clean -fd frontend/embed >/dev/null 2>&1 || true
