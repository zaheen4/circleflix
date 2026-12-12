#!/usr/bin/env bash
# Build the distributable wheel (and sdist) with the frontend bundled.
#
# Steps: install frontend deps if needed, build the frontend into
# frontend/dist, copy that build into backend/app/_static (the packaged
# location app.main serves when no dev frontend/dist exists), then uv build.
# backend/app/_static is a generated artifact: gitignored, never committed.
set -euo pipefail

cd "$(dirname "$0")/.."

if [ ! -d frontend/node_modules ]; then
  (cd frontend && npm install)
fi

(cd frontend && npm run build)

rm -rf backend/app/_static
cp -R frontend/dist backend/app/_static

uv build
