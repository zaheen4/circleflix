#!/usr/bin/env bash
# Install CircleFlix on Linux: uv tool entry + systemd user service +
# desktop entry. Idempotent: safe to re-run (existing config .env and an
# unchanged unit are preserved; a differing unit is backed up first).
#
# Smoke semantics: the service is started/restarted for the health smoke
# regardless of --no-autostart; that flag only controls `enable` (boot
# autostart), so a --no-autostart install still leaves a running service
# that `systemctl --user stop circleflix` stops.
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "$SCRIPT_DIR/../.." && pwd)"
SERVICE_TEMPLATE="$SCRIPT_DIR/circleflix.service"
DESKTOP_TEMPLATE="$SCRIPT_DIR/circleflix.desktop"
ICON_SOURCE="$REPO_ROOT/packaging/assets/circleflix.png"
# Default wheel source until the first maintainer-published release
# exists; bump the asset name with the pyproject version, or pass --wheel.
LATEST_WHEEL_URL="https://github.com/zaheen4/circleflix/releases/latest/download/circleflix-0.1.0-py3-none-any.whl"

WHEEL_ARG=""
LIBRARY_ARG=""
PORT="18765"
NO_AUTOSTART=0
DRY_RUN=0
ASSUME_YES=0

usage() {
  cat <<'EOF'
Usage: install.sh [--wheel <path>] [--library <path>] [--port <n>] [--no-autostart] [--yes] [--dry-run]

  --wheel <path>    local wheel file to install (default: latest GitHub
                    release wheel URL; inert until a release is published)
  --library <path>  media library folder (default: prompt on a tty, else
                    $HOME/Videos/CircleLibrary)
  --port <n>        loopback port in the generated config (default 18765)
  --no-autostart    do not enable the service at boot (still smoke-starts it)
  --yes             bootstrap uv without prompting when uv is missing
  --dry-run         print every action (and file contents) without changes

Honors HOME, XDG_CONFIG_HOME, XDG_DATA_HOME, CIRCLEFLIX_CONFIG_DIR
(config location), and UV_TOOL_BIN_DIR from the environment;
UV_TOOL_DIR is honored through uv itself.
EOF
}

while [ $# -gt 0 ]; do
  case "$1" in
    --wheel) WHEEL_ARG="${2:?--wheel needs a path}"; shift 2 ;;
    --library) LIBRARY_ARG="${2:?--library needs a path}"; shift 2 ;;
    --port) PORT="${2:?--port needs a number}"; shift 2 ;;
    --no-autostart) NO_AUTOSTART=1; shift ;;
    --yes) ASSUME_YES=1; shift ;;
    --dry-run) DRY_RUN=1; shift ;;
    -h|--help) usage; exit 0 ;;
    *) echo "install.sh: unknown argument: $1" >&2; usage >&2; exit 2 ;;
  esac
done

case "$PORT" in
  ''|*[!0-9]*) echo "install.sh: --port must be a number, got: $PORT" >&2; exit 2 ;;
esac
if [ "$PORT" -lt 1 ] || [ "$PORT" -gt 65535 ]; then
  echo "install.sh: --port must be between 1 and 65535, got: $PORT" >&2
  exit 2
fi

if [ -z "${HOME:-}" ]; then
  echo "install.sh: HOME is not set; cannot resolve install locations" >&2
  exit 1
fi
CURRENT_USER="${USER:-$(id -un)}"

CONFIG_HOME="${XDG_CONFIG_HOME:-$HOME/.config}"
DATA_HOME="${XDG_DATA_HOME:-$HOME/.local/share}"
CONFIG_DIR="${CIRCLEFLIX_CONFIG_DIR:-$CONFIG_HOME/circleflix}"
ENV_FILE="$CONFIG_DIR/.env"
UNIT_DIR="$CONFIG_HOME/systemd/user"
UNIT_PATH="$UNIT_DIR/circleflix.service"
DESKTOP_DIR="$DATA_HOME/applications"
DESKTOP_PATH="$DESKTOP_DIR/circleflix.desktop"
ICON_DEST="$DATA_HOME/icons/hicolor/256x256/apps/circleflix.png"

run() {
  printf '+ %s\n' "$*"
  if [ "$DRY_RUN" = "0" ]; then
    "$@"
  fi
}

expand_tilde() {
  case "$1" in
    "~") printf '%s\n' "$HOME" ;;
    "~/"*) printf '%s/%s\n' "$HOME" "${1#~/}" ;;
    *) printf '%s\n' "$1" ;;
  esac
}

# --------------------------------------------------------------- preflight

if [ "$DRY_RUN" = "0" ]; then
  if ! systemctl --user show-environment >/dev/null 2>&1; then
    echo "error: no systemd user session reachable (systemctl --user failed)." >&2
    echo "Run this installer from a normal login session, not over a bare SSH/sudo context." >&2
    exit 1
  fi
fi

if ! command -v uv >/dev/null 2>&1; then
  # Bootstrapping downloads and executes a shell script: never do that
  # without explicit consent (tty prompt, or --yes). Without a tty there
  # is no way to ask, so fail with manual-install instructions.
  echo "uv not found. Bootstrap command:"
  echo "  curl -LsSf https://astral.sh/uv/install.sh | sh"
  echo "This downloads the official uv installer script from astral.sh and"
  echo "executes it with sh to install uv (into \$HOME/.local/bin by default)."
  BOOTSTRAP_OK=0
  if [ "$DRY_RUN" = "1" ]; then
    echo "+ curl -LsSf https://astral.sh/uv/install.sh | sh  (would require confirmation or --yes)"
  elif [ "$ASSUME_YES" = "1" ]; then
    BOOTSTRAP_OK=1
  elif [ -t 0 ]; then
    read -r -p "Install uv now with the command above? [y/N] " BOOTSTRAP_REPLY
    case "$BOOTSTRAP_REPLY" in
      y|Y|yes|YES) BOOTSTRAP_OK=1 ;;
      *)
        echo "error: uv bootstrap declined. Install uv manually (https://docs.astral.sh/uv/getting-started/installation/) and re-run, or re-run with --yes to bootstrap it automatically." >&2
        exit 1
        ;;
    esac
  else
    echo "error: uv is missing and stdin is not a tty, so bootstrap cannot be confirmed." >&2
    echo "Install uv manually (https://docs.astral.sh/uv/getting-started/installation/)," >&2
    echo "or re-run with --yes to bootstrap it automatically." >&2
    exit 1
  fi
  if [ "$BOOTSTRAP_OK" = "1" ]; then
    if ! curl -LsSf https://astral.sh/uv/install.sh | sh; then
      echo "error: uv bootstrap failed. Install uv manually (https://docs.astral.sh/uv/getting-started/installation/) and re-run." >&2
      exit 1
    fi
    hash -r
    export PATH="$HOME/.local/bin:$PATH"
  fi
fi
if [ "$DRY_RUN" = "0" ] && ! command -v uv >/dev/null 2>&1; then
  echo "error: uv still not on PATH after bootstrap. Install it manually (https://docs.astral.sh/uv/getting-started/installation/) and re-run." >&2
  exit 1
fi

for tool in python3 curl; do
  if ! command -v "$tool" >/dev/null 2>&1; then
    echo "error: required tool not found: $tool" >&2
    exit 1
  fi
done

if ! command -v aria2c >/dev/null 2>&1; then
  DISTRO_ID=""
  if [ -r /etc/os-release ]; then
    DISTRO_ID="$(sed -n 's/^ID=//p' /etc/os-release | head -n 1 | tr -d '"')"
  fi
  echo "note: aria2c not found on PATH; downloads will return 503 until it is installed."
  case "$DISTRO_ID" in
    debian|ubuntu|linuxmint|pop) echo "  sudo apt install aria2" ;;
    arch|endeavouros|manjaro) echo "  sudo pacman -S aria2" ;;
    fedora|rhel|centos) echo "  sudo dnf install aria2" ;;
    *) echo "  install the aria2 package (Debian/Ubuntu: sudo apt install aria2; Arch: sudo pacman -S aria2; Fedora: sudo dnf install aria2)" ;;
  esac
fi

# ffmpeg/ffprobe serve only the built-in browser player (external
# players work without them); the wheel install does not bundle them.
if ! command -v ffmpeg >/dev/null 2>&1 || ! command -v ffprobe >/dev/null 2>&1; then
  DISTRO_ID=""
  if [ -r /etc/os-release ]; then
    DISTRO_ID="$(sed -n 's/^ID=//p' /etc/os-release | head -n 1 | tr -d '"')"
  fi
  echo "note: ffmpeg/ffprobe not found on PATH; the built-in browser player will be unavailable until they are installed (external players are unaffected)."
  case "$DISTRO_ID" in
    debian|ubuntu|linuxmint|pop) echo "  sudo apt install ffmpeg" ;;
    arch|endeavouros|manjaro) echo "  sudo pacman -S ffmpeg" ;;
    fedora|rhel|centos) echo "  sudo dnf install ffmpeg" ;;
    *) echo "  install the ffmpeg package (Debian/Ubuntu: sudo apt install ffmpeg; Arch: sudo pacman -S ffmpeg; Fedora: sudo dnf install ffmpeg)" ;;
  esac
fi

# Port pre-check: bind-test the loopback port; a healthy existing
# CircleFlix (upgrade path) is fine, anything else busy is fatal.
port_is_free() {
  python3 - "$PORT" <<'PY'
import socket
import sys

with socket.socket() as sock:
    # SO_REUSEADDR mirrors the server listener: a just-closed listener's
    # TIME_WAIT must not read as busy, an active listener still fails.
    sock.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
    try:
        sock.bind(("127.0.0.1", int(sys.argv[1])))
    except OSError:
        sys.exit(1)
PY
}

health_answers_ok() {
  curl -fsS --max-time 2 "http://127.0.0.1:$PORT/api/health" 2>/dev/null \
    | grep -q '"status": *"ok"'
}

if port_is_free; then
  echo "port $PORT is free"
elif health_answers_ok; then
  echo "port $PORT already serves a healthy CircleFlix (upgrade); continuing"
else
  echo "error: port $PORT on 127.0.0.1 is already in use by another application." >&2
  echo "Find it with: ss -ltnp 'sport = :$PORT' — or pick another port with --port." >&2
  exit 1
fi

# ---------------------------------------------------------------- library

if [ -n "$LIBRARY_ARG" ]; then
  LIBRARY_DIR="$(expand_tilde "$LIBRARY_ARG")"
elif [ -t 0 ]; then
  read -r -p "Media library folder [$HOME/Videos/CircleLibrary]: " LIBRARY_INPUT
  LIBRARY_DIR="$(expand_tilde "${LIBRARY_INPUT:-$HOME/Videos/CircleLibrary}")"
else
  LIBRARY_DIR="$HOME/Videos/CircleLibrary"
fi

run mkdir -p "$LIBRARY_DIR" "$CONFIG_DIR"

# ------------------------------------------------------------------ config

if [ -f "$ENV_FILE" ]; then
  echo "keeping existing config: $ENV_FILE"
else
  if [ "$PORT" != "18765" ]; then
    PORT_LINE="CIRCLEFLIX_PORT=$PORT"
  else
    PORT_LINE="# CIRCLEFLIX_PORT=18765 (default; uncomment to change)"
  fi
  ENV_CONTENT="# CircleFlix configuration. Generated by install.sh on $(date +%F); this installer never overwrites this file.
# Full key list: .env.example in the repo. See README.md for details.
CIRCLEFLIX_LIBRARY=$LIBRARY_DIR
$PORT_LINE"
  if [ "$DRY_RUN" = "1" ]; then
    echo "+ write $ENV_FILE with contents:"
    printf '%s\n' "$ENV_CONTENT"
  else
    # Create 0600 from the start (secret-holder file; keys added later
    # stay protected). The umask subshell never touches an existing .env.
    (umask 077; printf '%s\n' "$ENV_CONTENT" > "$ENV_FILE")
    echo "wrote config: $ENV_FILE"
  fi
fi

# ------------------------------------------------------------------- wheel

if [ -n "$WHEEL_ARG" ]; then
  WHEEL_SOURCE="$(expand_tilde "$WHEEL_ARG")"
  if [ "$DRY_RUN" = "0" ] && [ ! -f "$WHEEL_SOURCE" ]; then
    echo "error: wheel not found: $WHEEL_SOURCE" >&2
    exit 1
  fi
else
  WHEEL_SOURCE="$LATEST_WHEEL_URL"
fi

run uv tool install --force "$WHEEL_SOURCE"

ENTRY_POINT=""
if [ "$DRY_RUN" = "1" ]; then
  ENTRY_POINT="<uv-tool-bin>/circleflix"
else
  TOOL_DIR="$(uv tool dir 2>/dev/null || true)"
  for candidate in \
    "${UV_TOOL_BIN_DIR:-$HOME/.local/bin}/circleflix" \
    "${TOOL_DIR:+$TOOL_DIR/../bin/circleflix}" \
    "$HOME/.local/bin/circleflix"; do
    if [ -n "$candidate" ] && [ -x "$candidate" ]; then
      ENTRY_POINT="$candidate"
      break
    fi
  done
  if [ -z "$ENTRY_POINT" ]; then
    echo "error: uv tool install reported success but no circleflix entry point was found in the uv bin dir(s)." >&2
    exit 1
  fi
fi
echo "entry point: $ENTRY_POINT"

# -------------------------------------------------------------------- unit

systemd_escape_path() {
  # Escape a path value for a systemd unit line: literal % -> %% (systemd
  # specifier escaping), and backslash/double-quote escaped per systemd
  # quoting rules. Wrap in double quotes when the value needs it (space,
  # quote, backslash, or %, which after escaping contains % sequences
  # systemd would otherwise read as specifiers); plain paths stay bare
  # and byte-identical to the unquoted rendering.
  local value="$1" escaped
  escaped="${value//\\/\\\\}"
  escaped="${escaped//\"/\\\"}"
  escaped="${escaped//%/%%}"
  case "$value" in
    *[[:space:]\"\\%]* ) printf '"%s"\n' "$escaped" ;;
    *) printf '%s\n' "$escaped" ;;
  esac
}

render_template() {
  # $1 = template, $2 = dest. Path tokens are systemd-escaped; __PORT__
  # is the validated numeric port.
  local src="$1" dest="$2" content
  local esc_entry esc_env esc_home
  esc_entry="$(systemd_escape_path "$ENTRY_POINT")"
  esc_env="$(systemd_escape_path "$ENV_FILE")"
  esc_home="$(systemd_escape_path "$HOME")"
  content="$(cat "$src")"
  content="${content//__EXEC_START__/$esc_entry}"
  content="${content//__ENV_FILE__/$esc_env}"
  content="${content//__WORKING_DIR__/$esc_home}"
  content="${content//__PORT__/$PORT}"
  printf '%s\n' "$content" > "$dest"
}

TMP_UNIT="$(mktemp)"
render_template "$SERVICE_TEMPLATE" "$TMP_UNIT"

run mkdir -p "$UNIT_DIR"
if [ "$DRY_RUN" = "1" ]; then
  echo "+ install unit $UNIT_PATH with contents:"
  cat "$TMP_UNIT"
else
  if [ -f "$UNIT_PATH" ] && cmp -s "$TMP_UNIT" "$UNIT_PATH"; then
    echo "unit unchanged: $UNIT_PATH"
  else
    if [ -f "$UNIT_PATH" ]; then
      BACKUP_PATH="$UNIT_PATH.bak.$(date +%Y%m%d%H%M%S)"
      cp "$UNIT_PATH" "$BACKUP_PATH"
      echo "backed up existing unit to $BACKUP_PATH"
    fi
    cp "$TMP_UNIT" "$UNIT_PATH"
    echo "installed unit: $UNIT_PATH"
  fi
fi
rm -f "$TMP_UNIT"

run systemctl --user daemon-reload
if [ "$NO_AUTOSTART" = "0" ]; then
  run systemctl --user enable circleflix.service
else
  echo "autostart disabled (--no-autostart); service will be started once for the smoke only"
fi
run systemctl --user restart circleflix.service

# ------------------------------------------------------------------ linger

if [ "$DRY_RUN" = "1" ]; then
  echo "+ check linger: loginctl show-user $CURRENT_USER --property=Linger --value"
  echo "  (if linger is 'no', enable boot start with: sudo loginctl enable-linger $CURRENT_USER)"
elif command -v loginctl >/dev/null 2>&1; then
  LINGER_VALUE="$(loginctl show-user "$CURRENT_USER" --property=Linger --value 2>/dev/null || true)"
  case "$LINGER_VALUE" in
    yes) echo "linger enabled: CircleFlix starts at boot" ;;
    no)
      echo "note: linger is off, so the service will not start at boot before login."
      echo "  enable it with: sudo loginctl enable-linger $CURRENT_USER"
      ;;
    *)
      echo "note: could not read linger state ('${LINGER_VALUE:-empty}')."
      echo "  enable boot start with: sudo loginctl enable-linger $CURRENT_USER"
      ;;
  esac
fi

# ------------------------------------------------------------- desktop/icon

run mkdir -p "$DESKTOP_DIR" "$(dirname "$ICON_DEST")"
TMP_DESKTOP="$(mktemp)"
render_template "$DESKTOP_TEMPLATE" "$TMP_DESKTOP"
if [ "$DRY_RUN" = "1" ]; then
  echo "+ install desktop entry $DESKTOP_PATH with contents:"
  cat "$TMP_DESKTOP"
  echo "+ copy icon $ICON_SOURCE -> $ICON_DEST"
else
  cp "$TMP_DESKTOP" "$DESKTOP_PATH"
  if [ -f "$ICON_SOURCE" ]; then
    cp "$ICON_SOURCE" "$ICON_DEST"
  else
    echo "note: icon source missing ($ICON_SOURCE); desktop entry installed without its icon" >&2
  fi
  echo "installed desktop entry: $DESKTOP_PATH"
fi
rm -f "$TMP_DESKTOP"

if command -v update-desktop-database >/dev/null 2>&1; then
  if [ "$DRY_RUN" = "1" ]; then
    echo "+ update-desktop-database $DESKTOP_DIR"
  else
    update-desktop-database "$DESKTOP_DIR" >/dev/null 2>&1 || echo "note: update-desktop-database failed (non-fatal)"
  fi
fi

# ------------------------------------------------------------------- smoke

if [ "$DRY_RUN" = "0" ]; then
  SMOKE_OK=0
  for _ in $(seq 1 30); do
    if health_answers_ok; then
      SMOKE_OK=1
      break
    fi
    sleep 1
  done
  if [ "$SMOKE_OK" != "1" ]; then
    echo "error: health smoke failed: http://127.0.0.1:$PORT/api/health did not answer ok." >&2
    echo "Inspect logs with: journalctl --user -u circleflix -n 50" >&2
    exit 1
  fi
  echo "smoke ok: http://127.0.0.1:$PORT/api/health"
fi

# ----------------------------------------------------------------- summary

cat <<EOF
CircleFlix installed.
  URL:        http://127.0.0.1:$PORT/
  Library:    $LIBRARY_DIR
  Config:     $ENV_FILE
  Unit:       $UNIT_PATH
  Logs:       journalctl --user -u circleflix -f
  Status:     systemctl --user status circleflix
  Uninstall:  $SCRIPT_DIR/uninstall.sh
EOF
if [ "$NO_AUTOSTART" = "1" ]; then
  echo "  Autostart is disabled (--no-autostart); enable with: systemctl --user enable circleflix"
fi
