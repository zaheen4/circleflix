#!/usr/bin/env bash
# Assemble the portable zip for the Go binary: single executable +
# portable.txt marker + staged licenses (+ bundled mpv/ffmpeg/aria2c when
# staged), zipped as dist/CircleFlix-Portable-<version>-<platform>.zip
# (platform-suffixed so the Windows and Linux release jobs can never
# overwrite each other).
#
# Prerequisites: the Go binary has been built (dist/CircleFlix on Linux,
# dist/CircleFlix.exe on Windows, frontend staged and embedded before the
# build) and packaging/cmd/fetch-components has staged licenses, aria2c
# and ffmpeg (mpv optional, Windows only). The version comes from
# CIRCLEFLIX_VERSION or the git tag/describe.
set -euo pipefail

cd "$(dirname "$0")/../.."

VERSION="${CIRCLEFLIX_VERSION:-$(git describe --tags --always 2>/dev/null || echo 0.0.0)}"

BINARY="${1:-}"
if [ -z "$BINARY" ]; then
  if [ -f dist/CircleFlix.exe ]; then
    BINARY="dist/CircleFlix.exe"
  elif [ -f dist/CircleFlix ]; then
    BINARY="dist/CircleFlix"
  else
    echo "error: Go binary not found at dist/CircleFlix[.exe]" >&2
    echo "build it first: go build -trimpath -o dist/CircleFlix ./cmd/circleflix" >&2
    exit 1
  fi
fi
if [ ! -f "$BINARY" ]; then
  echo "error: binary not found: $BINARY" >&2
  exit 1
fi

# Check the .exe extension rather than the file name: the Linux binary
# has no extension, and under Git Bash on Windows an extensionless test
# could also match CircleFlix.exe.
case "$BINARY" in
  *.exe) EXE_NAME="CircleFlix.exe"; PLATFORM_SUFFIX="windows" ;;
  *) EXE_NAME="CircleFlix"; PLATFORM_SUFFIX="linux" ;;
esac

if [ ! -f packaging/staging/licenses/NOTICE.txt ]; then
  echo "error: packaging/staging/licenses/NOTICE.txt missing; run packaging/cmd/fetch-components first" >&2
  exit 1
fi

STAGE="packaging/portable-stage/CircleFlix-Portable-$VERSION"
rm -rf "$STAGE"
mkdir -p "$STAGE"
cp "$BINARY" "$STAGE/$EXE_NAME"
cp packaging/assets/circleflix.png "$STAGE/"
chmod +x "$STAGE/$EXE_NAME"
# Portable marker: beside the exe, switches config/state to
# <exe_dir>/data[/state] (config.resolveDirs), same layout as Python.
: > "$STAGE/portable.txt"
mkdir -p "$STAGE/licenses"
cp -R packaging/staging/licenses/. "$STAGE/licenses/"

case "$EXE_NAME" in
  *.exe)
    # Bundled mpv ships only in Windows builds (the staged tree holds
    # the Windows mpv.exe).
    if [ -d packaging/staging/mpv ]; then
      mkdir -p "$STAGE/mpv"
      cp -R packaging/staging/mpv/. "$STAGE/mpv/"
    fi
    if [ ! -d packaging/staging/ffmpeg ]; then
      echo "error: packaging/staging/ffmpeg missing; run packaging/cmd/fetch-components first" >&2
      exit 1
    fi
    mkdir -p "$STAGE/ffmpeg"
    cp -R packaging/staging/ffmpeg/. "$STAGE/ffmpeg/"
    if [ -f packaging/staging/aria2c/aria2c.exe ]; then
      cp packaging/staging/aria2c/aria2c.exe "$STAGE/aria2c.exe"
    fi
    ;;
  *)
    if [ ! -d packaging/staging/ffmpeg-linux ]; then
      echo "error: packaging/staging/ffmpeg-linux missing; run packaging/cmd/fetch-components first" >&2
      exit 1
    fi
    mkdir -p "$STAGE/ffmpeg"
    cp -R packaging/staging/ffmpeg-linux/. "$STAGE/ffmpeg/"
    if [ -f packaging/staging/aria2c/aria2c ]; then
      cp packaging/staging/aria2c/aria2c "$STAGE/aria2c"
    fi
    ;;
esac

mkdir -p dist
OUT="dist/CircleFlix-Portable-$VERSION-$PLATFORM_SUFFIX.zip"
rm -f "$OUT"
python3 -m zipfile -c "$OUT" "$STAGE"
echo "wrote $OUT"
unzip -l "$OUT" | head -n 30 || true
