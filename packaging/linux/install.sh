#!/usr/bin/env bash
# Install CircleFlix on Linux: single Go binary + systemd user service +
# desktop entry. Idempotent: safe to re-run (an existing config.json is
# preserved; an unchanged unit is kept; a differing unit is backed up
# first).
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
# Default binary source until the first maintainer-published Go release
# exists; bump the asset name with the release, or pass --binary.
LATEST_BINARY_URL="${CIRCLEFLIX_BINARY_URL:-https://github.com/zaheen4/circleflix/releases/latest/download/CircleFlix-linux-amd64}"

BINARY_ARG=""
LIBRARY_ARG=""
PORT="18765"
NO_AUTOSTART=0
DRY_RUN=0

usage() {
  cat <<'EOF'
Usage: install.sh [--binary <path>] [--library <path>] [--port <n>] [--no-autostart] [--dry-run]

  --binary <path>   local circleflix binary to install (default: latest
                    GitHub release binary URL; inert until a release exists)
  --library <path>  media library folder (default: prompt on a tty, else
                    $HOME/Videos/CircleLibrary)
  --port <n>        loopback port for the service (default 18765)
  --no-autostart    do not enable the service at boot (still smoke-starts it)
  --dry-run         print every action (and file contents) without changes

Honors HOME, XDG_CONFIG_HOME, XDG_DATA_HOME, XDG_STATE_HOME, CIRCLEFLIX_BINARY_URL,
CIRCLEFLIX_CONFIG_DIR (config location) and CIRCLEFLIX_BIN_DIR
(install location for the binary, default ~/.local/bin).
EOF
}

while [ $# -gt 0 ]; do
  case "$1" in
    --binary) BINARY_ARG="${2:?--binary needs a path}"; shift 2 ;;
    --library) LIBRARY_ARG="${2:?--library needs a path}"; shift 2 ;;
    --port) PORT="${2:?--port needs a number}"; shift 2 ;;
    --no-autostart) NO_AUTOSTART=1; shift ;;
    --yes) shift ;; # accepted for compatibility; no bootstrap prompt exists anymore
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
CONFIG_FILE="$CONFIG_DIR/config.json"
BIN_DIR="${CIRCLEFLIX_BIN_DIR:-$HOME/.local/bin}"
ENTRY_POINT="$BIN_DIR/circleflix"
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

if [ -z "$BINARY_ARG" ] && ! command -v curl >/dev/null 2>&1; then
  echo "error: required tool not found: curl (used to download the binary; or pass --binary)" >&2
  exit 1
fi
if [ -z "$BINARY_ARG" ] && ! command -v sha256sum >/dev/null 2>&1; then
  echo "error: required tool not found: sha256sum (used to verify the downloaded binary; or pass --binary)" >&2
  exit 1
fi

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
# players work without them); the binary install does not bundle them.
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

# Port pre-check: probe the loopback port with a bash TCP connect;
# a healthy existing CircleFlix (upgrade path) is fine, anything else
# listening is fatal. A refused connect means the port is free (a
# lingering TIME_WAIT without a listener also refuses, correctly).
port_is_free() {
  ! (exec 3<>"/dev/tcp/127.0.0.1/$PORT") 2>/dev/null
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

run mkdir -p "$LIBRARY_DIR" "$CONFIG_DIR" "$BIN_DIR"

# ----------------------------------------------------------------- binary

if [ -n "$BINARY_ARG" ]; then
  BINARY_SOURCE="$(expand_tilde "$BINARY_ARG")"
  if [ "$DRY_RUN" = "0" ] && [ ! -f "$BINARY_SOURCE" ]; then
    echo "error: binary not found: $BINARY_SOURCE" >&2
    exit 1
  fi
else
  BINARY_SOURCE="$LATEST_BINARY_URL"
fi

if [ -n "$BINARY_ARG" ]; then
  run install -m 755 "$BINARY_SOURCE" "$ENTRY_POINT"
else
  TMP_BINARY="$(mktemp)"
  TMP_SUMS="$(mktemp)"
  trap 'rm -f "$TMP_BINARY" "$TMP_SUMS"' EXIT
  ASSET_NAME="${BINARY_SOURCE##*/}"
  SUMS_URL="${BINARY_SOURCE%/*}/SHA256SUMS.txt"
  if [ "$DRY_RUN" = "1" ]; then
    echo "+ curl -fL --retry 3 -o <tmp> $BINARY_SOURCE && curl -fL --retry 3 -o <sums> $SUMS_URL && verify sha256 && install -m 755 <tmp> $ENTRY_POINT"
  else
    curl -fL --retry 3 -o "$TMP_BINARY" "$BINARY_SOURCE"
    # Fail closed: the release SHA256SUMS entry for this asset must
    # exist and match the download before anything is installed.
    curl -fL --retry 3 -o "$TMP_SUMS" "$SUMS_URL"
    EXPECTED_SHA="$(awk -v n="$ASSET_NAME" '$2 == n {print $1}' "$TMP_SUMS")"
    if [ -z "$EXPECTED_SHA" ]; then
      echo "error: $SUMS_URL has no entry for $ASSET_NAME; refusing to install an unverified binary" >&2
      exit 1
    fi
    ACTUAL_SHA="$(sha256sum "$TMP_BINARY" | cut -d' ' -f1)"
    if [ "$ACTUAL_SHA" != "$EXPECTED_SHA" ]; then
      echo "error: checksum mismatch for $ASSET_NAME (expected $EXPECTED_SHA, got $ACTUAL_SHA); refusing to install" >&2
      exit 1
    fi
    echo "checksum verified: $ASSET_NAME"
    install -m 755 "$TMP_BINARY" "$ENTRY_POINT"
  fi
fi
echo "entry point: $ENTRY_POINT"

# ------------------------------------------------------------------ config

if [ -f "$CONFIG_FILE" ]; then
  # Existing config.json is authoritative: never seed over it. (Legacy
  # .env/settings.json files are ignored by the Go binary and do not
  # block seeding the wizard library choice.)
  echo "keeping existing config in: $CONFIG_DIR"
else
  # The installer never writes config files: the app's own CLI persists
  # the library choice through the same config layer the server uses.
  if [ "$DRY_RUN" = "1" ]; then
    echo "+ $ENTRY_POINT configure --library $LIBRARY_DIR"
  elif "$ENTRY_POINT" configure --library "$LIBRARY_DIR" >/dev/null 2>&1; then
    echo "seeded config: $CONFIG_FILE"
  else
    echo "note: could not seed $CONFIG_FILE; set the library from the app settings page."
  fi
fi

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
  # $1 = template, $2 = dest. Path tokens are systemd-escaped; the port
  # env line is either empty (default port, so in-app changes win) or an
  # Environment= line.
  local src="$1" dest="$2" content
  local esc_entry esc_home port_env
  esc_entry="$(systemd_escape_path "$ENTRY_POINT")"
  esc_home="$(systemd_escape_path "$HOME")"
  if [ "$PORT" = "18765" ]; then
    port_env=""
  else
    port_env="Environment=CIRCLEFLIX_PORT=$PORT"
  fi
  content="$(cat "$src")"
  content="${content//__EXEC_START__/$esc_entry}"
  content="${content//__WORKING_DIR__/$esc_home}"
  content="${content//__PORT_ENV__/$port_env}"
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
  Binary:     $ENTRY_POINT
  Config:     $CONFIG_FILE
  Unit:       $UNIT_PATH
  Logs:       journalctl --user -u circleflix -f
  Status:     systemctl --user status circleflix
  Uninstall:  $SCRIPT_DIR/uninstall.sh
EOF
if [ "$NO_AUTOSTART" = "1" ]; then
  echo "  Autostart is disabled (--no-autostart); enable with: systemctl --user enable circleflix"
fi
