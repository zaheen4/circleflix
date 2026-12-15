#!/usr/bin/env bash
# Assemble the portable zip: PyInstaller onedir output + portable.txt
# marker + staged licenses (+ bundled mpv/ffmpeg when staged), zipped as
# dist/CircleFlix-Portable-<version>-windows.zip or
# dist/CircleFlix-Portable-<version>-linux.zip (platform-suffixed so the
# Windows and Linux release jobs can never overwrite each other).
#
# Prerequisites: the PyInstaller build has run (dist/CircleFlix exists;
# on Windows that tree already contains aria2c beside the exe) and
# packaging/download_components.py has staged licenses + ffmpeg tools
# (both required) and optionally mpv. The version is read from
# pyproject.toml.
set -euo pipefail

cd "$(dirname "$0")/../.."

VERSION="$(python3 -c "import tomllib; print(tomllib.load(open('pyproject.toml', 'rb'))['project']['version'])")"
ONEDIR="${1:-dist/CircleFlix}"
# Check the .exe name FIRST: under Git Bash on Windows, testing for the
# extensionless name also matches CircleFlix.exe, which previously
# misclassified Windows builds as linux (wrong zip suffix, no mpv).
if [ -f "$ONEDIR/CircleFlix.exe" ]; then
  EXE_NAME="CircleFlix.exe"
  PLATFORM_SUFFIX="windows"
elif [ -f "$ONEDIR/CircleFlix" ]; then
  EXE_NAME="CircleFlix"
  PLATFORM_SUFFIX="linux"
else
  EXE_NAME="CircleFlix.exe"
  PLATFORM_SUFFIX="windows"
fi

if [ ! -f "$ONEDIR/$EXE_NAME" ]; then
  echo "error: onedir build not found at $ONEDIR/$EXE_NAME" >&2
  echo "build it first: uv run --with pyinstaller pyinstaller packaging/windows/circleflix.spec" >&2
  exit 1
fi
if [ ! -f packaging/staging/licenses/NOTICE.txt ]; then
  echo "error: packaging/staging/licenses/NOTICE.txt missing; run packaging/download_components.py first" >&2
  exit 1
fi

STAGE="packaging/portable-stage/CircleFlix-Portable-$VERSION"
rm -rf "$STAGE"
mkdir -p "$STAGE"
cp -R "$ONEDIR"/* "$STAGE"/
# Portable marker: beside the exe, switches config/state to <exe_dir>/data.
: > "$STAGE/portable.txt"
mkdir -p "$STAGE/licenses"
cp -R packaging/staging/licenses/. "$STAGE/licenses"/
# Bundled mpv ships only in Windows builds: the staged tree holds the
# Windows mpv.exe, which is dead weight in the Linux zip.
case "$EXE_NAME" in
  *.exe)
    if [ -d packaging/staging/mpv ]; then
      mkdir -p "$STAGE/mpv"
      cp -R packaging/staging/mpv/. "$STAGE/mpv"/
    fi
    ;;
esac
# Bundled ffmpeg/ffprobe ship as ffmpeg/ beside the exe when staged
# (Windows pair on Windows builds, Linux pair otherwise) so the
# built-in player works with no system ffmpeg on PATH.
case "$EXE_NAME" in
  *.exe)
    if [ ! -d packaging/staging/ffmpeg ]; then
      echo "error: packaging/staging/ffmpeg missing; run packaging/download_components.py first" >&2
      exit 1
    fi
    mkdir -p "$STAGE/ffmpeg"
    cp -R packaging/staging/ffmpeg/. "$STAGE/ffmpeg/"
    ;;
  *)
    if [ ! -d packaging/staging/ffmpeg-linux ]; then
      echo "error: packaging/staging/ffmpeg-linux missing; run packaging/download_components.py first" >&2
      exit 1
    fi
    mkdir -p "$STAGE/ffmpeg"
    cp -R packaging/staging/ffmpeg-linux/. "$STAGE/ffmpeg/"
    ;;
esac
# aria2c beside the exe: the onedir build already places it there on
# Windows; copy from staging when the onedir tree does not have it yet.
case "$EXE_NAME" in
  *.exe)
    if [ -f packaging/staging/aria2c/aria2c.exe ] && [ ! -f "$STAGE/aria2c.exe" ]; then
      cp packaging/staging/aria2c/aria2c.exe "$STAGE/aria2c.exe"
    fi
    ;;
  *)
    if [ -f packaging/staging/aria2c/aria2c ] && [ ! -f "$STAGE/aria2c" ]; then
      cp packaging/staging/aria2c/aria2c "$STAGE/aria2c"
    fi
    ;;
esac

case "$EXE_NAME" in
  *.exe) PLATFORM_SUFFIX="windows" ;;
  *) PLATFORM_SUFFIX="linux" ;;
esac
mkdir -p dist
OUT="dist/CircleFlix-Portable-$VERSION-$PLATFORM_SUFFIX.zip"
rm -f "$OUT"
python3 -m zipfile -c "$OUT" "$STAGE"
echo "wrote $OUT"
unzip -l "$OUT" | head -n 30 || true
