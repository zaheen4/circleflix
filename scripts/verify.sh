#!/usr/bin/env bash
# Local mirror of the CI go + frontend jobs (.github/workflows/ci.yml).
# Run before pushing: if this passes, CI passes for the same code.
set -euo pipefail

cd "$(dirname "$0")/.."

echo "== gofmt (CI gate)"
test -z "$(gofmt -l .)" || { gofmt -l .; exit 1; }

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

echo "== frontend build + test"
cd frontend
if [ ! -d node_modules ]; then
  npm ci
fi
npm run build
npm test

echo "verify OK"
