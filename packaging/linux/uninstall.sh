#!/usr/bin/env bash
# Remove the CircleFlix Linux install (service, uv tool, desktop entry).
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
ENV_FILE="$CONFIG_DIR/.env"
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

library_from_env() {
  if [ -f "$ENV_FILE" ]; then
    local value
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

LIBRARY_DIR="$(library_from_env)"

# Service first so nothing writes state while directories are removed.
run_tolerant systemctl --user disable --now circleflix.service
run rm -f "$UNIT_PATH"
run systemctl --user daemon-reload

if command -v uv >/dev/null 2>&1; then
  run_tolerant uv tool uninstall circleflix
else
  echo "note: uv not found on PATH; skipping tool uninstall (entry point may remain)"
fi

run rm -f "$DESKTOP_PATH" "$ICON_PATH"
if command -v update-desktop-database >/dev/null 2>&1; then
  run update-desktop-database "$DATA_HOME/applications"
fi

cat <<EOF
CircleFlix service, tool entry, and desktop entry removed.
  Preserved config:  $CONFIG_DIR
  Preserved state:   $STATE_DIR
  Preserved library: $LIBRARY_DIR
EOF

if [ "$PURGE" = "1" ]; then
  for target in "$CONFIG_DIR" "$STATE_DIR"; do
    if [ -z "$target" ] || [ "$target" = "/" ]; then
      echo "refusing to purge unsafe path: '${target}'" >&2
      exit 1
    fi
  done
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
