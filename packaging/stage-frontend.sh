#!/usr/bin/env bash
# Build the frontend and stage it into frontend/embed for the Go build.
#
# The committed placeholder index.html and assets/.gitkeep are replaced
# in the working tree (never committed; CI runs this right before
# `go build`). The staged tree is what `//go:embed all:index.html
# all:assets all:favicon.ico` picks up.
set -euo pipefail

cd "$(dirname "$0")/.."

if [ ! -d frontend/node_modules ]; then
  (cd frontend && npm ci)
fi
(cd frontend && npm run build)

rm -rf frontend/embed/assets
cp -R frontend/dist/. frontend/embed/
echo "staged frontend/dist into frontend/embed"
