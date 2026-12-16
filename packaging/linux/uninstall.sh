#!/usr/bin/env bash
# Remove the CircleFlix Linux install (service, binary, desktop entry).
#
# Default: preserves the config directory, state directory, and media
# library. --purge additionally deletes the config and state directories
# (never the library) and prints the retained library path loudly.
# Idempotent: missing pieces are fine. --dry-run prints every action.
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"

PURGE=0
DRY_RUN=0

usage() {
  cat <<'EOF'
Usage: uninstall.sh [--purge] [--dry-run]

  --purge    also delete the config and state directories (the media
             library is never deleted)
  --dry-run  print every action without changing anything
EOF
}

while [ $# -gt 0 ]; do
  case "$1" in
    --purge) PURGE=1; shift ;;
    --dry-run) DRY_RUN=1; shift ;;
    -h|--help) usage; exit 0 ;;
    *) echo "uninstall.sh: unknown argument: $1" >&2; usage >&2; exit 2 ;;
  esac
done

if [ -z "${HOME:-}" ]; then
  echo "uninstall.sh: HOME is not set; cannot resolve install locations" >&2
  exit 1
fi

CONFIG_HOME="${XDG_CONFIG_HOME:-$HOME/.config}"
DATA_HOME="${XDG_DATA_HOME:-$HOME/.local/share}"
STATE_DIR="${CIRCLEFLIX_STATE_DIR:-${XDG_STATE_HOME:-$HOME/.local/state}/circleflix}"
CONFIG_DIR="${CIRCLEFLIX_CONFIG_DIR:-$CONFIG_HOME/circleflix}"
ENV_FILE="$CONFIG_DIR/.env" # legacy installs only; read as a fallback
ENTRY_POINT="${CIRCLEFLIX_BIN_DIR:-$HOME/.local/bin}/circleflix"
UNIT_PATH="$CONFIG_HOME/systemd/user/circleflix.service"
DESKTOP_PATH="$DATA_HOME/applications/circleflix.desktop"
ICON_PATH="$DATA_HOME/icons/hicolor/256x256/apps/circleflix.png"

run() {
  printf '+ %s\n' "$*"
  if [ "$DRY_RUN" = "0" ]; then
    "$@"
  fi
}

run_tolerant() {
  printf '+ %s\n' "$*"
  if [ "$DRY_RUN" = "0" ]; then
    "$@" || echo "note: command failed (tolerated, uninstall continues): $*"
  fi
}

library_from_config() {
  # The binary's own CLI is the source of truth (same config layer as
  # the server). Fall back to the legacy .env for pre-Go installs, then
  # to the app default.
  local value
  if [ -x "$ENTRY_POINT" ]; then
    value="$("$ENTRY_POINT" configure --print-library 2>/dev/null | head -n 1 || true)"
    if [ -n "$value" ]; then
      printf '%s\n' "$value"
      return
    fi
  fi
  if [ -f "$ENV_FILE" ]; then
    value="$(sed -n 's/^CIRCLEFLIX_LIBRARY=//p' "$ENV_FILE" | head -n 1)"
    if [ -n "$value" ]; then
      case "$value" in
        "~") printf '%s\n' "$HOME" ;;
        "~/"*) printf '%s/%s\n' "$HOME" "${value#~/}" ;;
        *) printf '%s\n' "$value" ;;
      esac
      return
    fi
  fi
  printf '%s\n' "$HOME/Videos/CircleLibrary"
}

resolve_path() {
  # Canonicalize without requiring the target to exist (readlink -m when
  # available, python3 realpath as fallback, lexical otherwise).
  local target="$1"
  case "$target" in
    "~") target="$HOME" ;;
    "~/"*) target="$HOME/${target#~/}" ;;
  esac
  if command -v readlink >/dev/null 2>&1; then
    readlink -m -- "$target" 2>/dev/null || printf '%s\n' "$target"
  elif command -v python3 >/dev/null 2>&1; then
    python3 -c 'import os, sys; print(os.path.realpath(os.path.expanduser(sys.argv[1])))' "$target"
  else
    printf '%s\n' "$target"
  fi
}

assert_purge_safe() {
  # $1 = label (config|state), $2 = raw target. Refuses empty, /, $HOME,
  # any direct child of / or $HOME (too shallow to be a leaf app dir), and
  # anything equal to or containing the library path.
  local label="$1" raw="$2" resolved home_resolved library_resolved parent
  resolved="$(resolve_path "$raw")"
  home_resolved="$(resolve_path "$HOME")"
  library_resolved="$(resolve_path "$LIBRARY_DIR")"
  if [ -z "$raw" ] || [ -z "$resolved" ]; then
    echo "refusing to purge $label directory: empty path" >&2
    return 1
  fi
  if [ "$resolved" = "/" ]; then
    echo "refusing to purge $label directory: '$raw' resolves to /" >&2
    return 1
  fi
  if [ "$resolved" = "$home_resolved" ]; then
    echo "refusing to purge $label directory: '$raw' resolves to \$HOME ($resolved)" >&2
    return 1
  fi
  parent="$(dirname -- "$resolved")"
  if [ "$parent" = "/" ] || [ "$parent" = "$home_resolved" ]; then
    echo "refusing to purge $label directory: '$raw' resolves to $resolved, a direct child of ${parent} (too shallow)" >&2
    return 1
  fi
  if [ "$resolved" = "$library_resolved" ]; then
    echo "refusing to purge $label directory: '$raw' resolves to the library path ($resolved)" >&2
    return 1
  fi
  case "$library_resolved" in
    "$resolved"/*)
      echo "refusing to purge $label directory: '$raw' resolves to $resolved, which contains the library path ($library_resolved)" >&2
      return 1
      ;;
  esac
  return 0
}

LIBRARY_DIR="$(library_from_config)"

# Service first so nothing writes state while directories are removed.
run_tolerant systemctl --user disable --now circleflix.service
run rm -f "$UNIT_PATH"
for backup in "$UNIT_PATH".bak.*; do
  if [ -e "$backup" ]; then
    run rm -f "$backup"
  fi
done
run_tolerant systemctl --user daemon-reload

run rm -f "$ENTRY_POINT"

run rm -f "$DESKTOP_PATH" "$ICON_PATH"
if command -v update-desktop-database >/dev/null 2>&1; then
  run_tolerant update-desktop-database "$DATA_HOME/applications"
fi

cat <<EOF
CircleFlix service, binary, and desktop entry removed.
  Preserved config:  $CONFIG_DIR
  Preserved state:   $STATE_DIR
  Preserved library: $LIBRARY_DIR
EOF

if [ "$PURGE" = "1" ]; then
  # Validate both targets before deleting anything.
  assert_purge_safe "config" "$CONFIG_DIR" || exit 1
  assert_purge_safe "state" "$STATE_DIR" || exit 1
  run rm -rf "$CONFIG_DIR" "$STATE_DIR"
  cat <<EOF
Purged config and state directories:
  deleted: $CONFIG_DIR
  deleted: $STATE_DIR
Retain everything else. Your media library was NOT deleted:
  library kept at: $LIBRARY_DIR
EOF
else
  echo "To also delete config and state (library is always kept), re-run with --purge."
fi
