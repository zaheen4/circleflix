#!/usr/bin/env bash
# Dev lifecycle entry point: stage the frontend, build the Go
# binary (unstamped dev build — reports the "dev" sentinel version),
# and run it in the foreground. Stop/restart dev instances only
# through here or the installed service/tray, never by PID/port:
# the backend spawns children (aria2) that would orphan.
set -euo pipefail

cd "$(dirname "$0")"

ARGS=()
for arg in "$@"; do
  case "$arg" in
    --lan) export CIRCLEFLIX_LAN=1 ;;
    *) ARGS+=("$arg") ;;
  esac
done

bash packaging/stage-frontend.sh

mkdir -p dist
OUT="dist/CircleFlix"
LDFLAGS=""
case "$(go env GOOS)" in
  windows)
    OUT="dist/CircleFlix.exe"
    LDFLAGS="-H=windowsgui"
    ;;
esac

# shellcheck disable=SC2086
go build -trimpath -ldflags "$LDFLAGS" -o "$OUT" ./cmd/circleflix

# Restore the committed placeholder embed tree (staging is build
# output; the binary above already captured the real frontend).
git checkout -- frontend/embed >/dev/null 2>&1 || true
git clean -fd frontend/embed >/dev/null 2>&1 || true

HAS_MODE=0
for arg in "${ARGS[@]}"; do
  case "$arg" in
    --console|--background) HAS_MODE=1 ;;
  esac
done
if [ "$HAS_MODE" -eq 0 ]; then
  ARGS+=(--console)
fi

exec "$OUT" "${ARGS[@]}"
