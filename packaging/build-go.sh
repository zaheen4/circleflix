#!/usr/bin/env bash
# Build the CircleFlix Go binary for packaging.
#
# Usage: packaging/build-go.sh [output] [extra `go build` args]
#
# The frontend must already be staged into frontend/embed
# (packaging/stage-frontend.sh); this script only compiles.
# GOOS/GOARCH/CGO_ENABLED are honored by go build.
set -euo pipefail

cd "$(dirname "$0")/.."

OUT="${1:-dist/CircleFlix}"
if [ $# -gt 0 ]; then
  shift
fi
mkdir -p "$(dirname "$OUT")"

LDFLAGS="-s -w"
case "${GOOS:-$(go env GOOS)}" in
  windows)
    # GUI subsystem: no console window when launched from shortcuts,
    # autostart, or the tray. --console still logs to the state-dir file.
    LDFLAGS="$LDFLAGS -H=windowsgui"
    ;;
esac

# shellcheck disable=SC2086
go build -trimpath -ldflags "$LDFLAGS" -o "$OUT" "$@" ./cmd/circleflix
echo "wrote $OUT"
