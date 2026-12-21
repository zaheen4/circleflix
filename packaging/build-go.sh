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
# in-source sentinel default. Mirrors build-portable.sh's version source.
VERSION="${CIRCLEFLIX_VERSION:-}"
if [ -z "$VERSION" ]; then
  DESCRIBE="$(git describe --tags --always 2>/dev/null || true)"
  case "$DESCRIBE" in
    v[0-9]*.[0-9]*.[0-9]*) VERSION="$DESCRIBE" ;;
    *) VERSION="dev" ;;
  esac
fi

LDFLAGS="-s -w -X main.version=$VERSION"
case "${GOOS:-$(go env GOOS)}" in
  windows)
    # GUI subsystem: no console window when launched from shortcuts,
    # autostart, or the tray. --console still logs to the state-dir file.
    LDFLAGS="$LDFLAGS -H=windowsgui"
    # Embed icon + FileVersion/ProductVersion resources from the
    # stamped version (leading X.Y.Z; anything else stamps 0.0.0).
    VER="${VERSION#v}"
    case "$VER" in *[!0-9A-Za-z.+-]*) VER="dev" ;; esac
    MAJOR="${VER%%.*}"; REST="${VER#*.}"
    MINOR="${REST%%.*}"
    case "$REST" in
      *.*) PATCH="${REST#*.}"; PATCH="${PATCH%%-*}"; PATCH="${PATCH%%.*}" ;;
      *) PATCH=0 ;;
    esac
    case "$MAJOR" in *[!0-9]*|"") MAJOR=0 ;; esac
    case "$MINOR" in *[!0-9]*|"") MINOR=0 ;; esac
    case "$PATCH" in *[!0-9]*|"") PATCH=0 ;; esac
    if [ "$MAJOR" -gt 65535 ]; then MAJOR=65535; fi
    if [ "$MINOR" -gt 65535 ]; then MINOR=65535; fi
    if [ "$PATCH" -gt 65535 ]; then PATCH=65535; fi
    VERJSON="$(mktemp)"
    trap 'rm -f cmd/circleflix/resource.syso "$VERJSON"' EXIT
    cat > "$VERJSON" <<EOF
{
  "FixedFileInfo": {
    "FileVersion": {"Major": $MAJOR, "Minor": $MINOR, "Patch": $PATCH, "Build": 0},
    "ProductVersion": {"Major": $MAJOR, "Minor": $MINOR, "Patch": $PATCH, "Build": 0},
    "FileFlagsMask": "3f",
    "FileFlags": "00",
    "FileOS": "040004",
    "FileType": "01",
    "FileSubType": "00"
  },
  "StringFileInfo": {
    "Comments": "",
    "CompanyName": "",
    "FileDescription": "CircleFlix local media library",
    "FileVersion": "$VER",
    "InternalName": "CircleFlix",
    "LegalCopyright": "",
    "LegalTrademarks": "",
    "OriginalFilename": "CircleFlix.exe",
    "PrivateBuild": "",
    "ProductName": "CircleFlix",
    "ProductVersion": "$VER",
    "SpecialBuild": ""
  },
  "VarFileInfo": {
    "Translation": {"LangID": "0409", "CharsetID": "04B0"}
  }
}
EOF
    go tool goversioninfo -64 \
      -icon=packaging/assets/circleflix.ico \
      -o cmd/circleflix/resource.syso \
      "$VERJSON"
    ;;
esac

# shellcheck disable=SC2086
go build -trimpath -ldflags "$LDFLAGS" -o "$OUT" "$@" ./cmd/circleflix
echo "wrote $OUT"
