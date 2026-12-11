#!/usr/bin/env bash
set -euo pipefail

cd "$(dirname "$0")/backend"
export PYTHONPATH="$(pwd)${PYTHONPATH:+:$PYTHONPATH}"

for arg in "$@"; do
  case "$arg" in
    --lan)
      export CIRCLEFLIX_LAN=1
      ;;
  esac
done

# Single source of truth: resolve bind host/port from Settings (which
# reads shell env and the project .env), never from shell-only defaults.
BIND_ADDRESS="$(uv run --project .. python -m app.config)"
read -r HOST PORT <<< "$BIND_ADDRESS"

if [ "$HOST" = "0.0.0.0" ]; then
  echo "WARNING: CircleFlix LAN mode enabled: binding 0.0.0.0 - anyone on your network can use this app (no auth in v1)." >&2
fi

exec uv run --project .. uvicorn app.main:app --host "$HOST" --port "$PORT"
