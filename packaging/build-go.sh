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

# Stamp the app version (release tag in CI, git describe locally)
# so Settings/update-check report the shipped build, not the
# in-source default. Mirrors build-portable.sh's version source.
VERSION="${CIRCLEFLIX_VERSION:-$(git describe --tags --always 2>/dev/null || echo 0.2.0)}"

LDFLAGS="-s -w -X main.version=$VERSION"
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
