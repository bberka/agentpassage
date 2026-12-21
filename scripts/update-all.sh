#!/usr/bin/env sh
# Global updater for AgentPassage (apx), the ACP registry, and all installed CLIs/adapters.
# Usage:
#   ./scripts/update-all.sh [--check] [--yes] [--force] [--no-apx] [--no-tools] [--no-registry] [--no-restart] [--close-old] [tool...]
set -eu

REPO="${APX_REPO:-bberka/agentpassage}"
BRANCH="${APX_BRANCH:-main}"
INSTALL_DIR="${APX_INSTALL_DIR:-$HOME/.local/bin}"

CHECK=0
YES=0
FORCE=0
NO_APX=0
NO_TOOLS=0
NO_REGISTRY=0
NO_RESTART=0
CLOSE_OLD=0

# Collect optional tool filter arguments (POSIX sh safe).
TOOL_ARGS=""

usage() {
  cat <<'EOF'
Usage: update-all.sh [options] [tool...]

Updates AgentPassage (apx), syncs the official ACP registry, and updates every
installed CLI and ACP adapter (agy, claude, codex, opencode, gemini, cursor,
hermes, and installed ACP registry adapters).

Options:
  --check        Check what would be updated without modifying anything
  -y, --yes      Run without interactive confirmation prompts
  --force        Rebuild and reinstall apx even if already on the latest commit
  --no-apx       Skip updating apx itself
  --no-tools     Skip updating CLIs, ACP adapters, and registry
  --no-registry  Skip syncing the official ACP registry
  --no-restart   Do not restart the apx background service after updating
  --close-old    Close old apx processes after updating
  -h, --help     Show this help message
EOF
}

while [ $# -gt 0 ]; do
  case "$1" in
    --check) CHECK=1 ;;
    -y|--yes) YES=1 ;;
    --force) FORCE=1 ;;
    --no-apx) NO_APX=1 ;;
    --no-tools) NO_TOOLS=1 ;;
    --no-registry) NO_REGISTRY=1 ;;
    --no-restart) NO_RESTART=1 ;;
    --close-old) CLOSE_OLD=1 ;;
    -h|--help) usage; exit 0 ;;
    --) shift; break ;;
    -*)
      echo "Unknown option: $1" >&2
      usage >&2
      exit 2
      ;;
    *)
      if [ -n "$TOOL_ARGS" ]; then
        TOOL_ARGS="$TOOL_ARGS $1"
      else
        TOOL_ARGS="$1"
      fi
      ;;
  esac
  shift
done

while [ $# -gt 0 ]; do
  if [ -n "$TOOL_ARGS" ]; then
    TOOL_ARGS="$TOOL_ARGS $1"
  else
    TOOL_ARGS="$1"
  fi
  shift
done

# Default to non-interactive when stdin is not a TTY (e.g. curl ... | sh or cron).
if [ ! -t 0 ]; then
  YES=1
fi

find_apx() {
  if command -v apx >/dev/null 2>&1; then
    command -v apx
    return 0
  fi
  if [ -x "$INSTALL_DIR/apx" ]; then
    printf '%s\n' "$INSTALL_DIR/apx"
    return 0
  fi
  return 1
}

APX_BIN=""
if APX_BIN="$(find_apx)"; then
  :
else
  APX_BIN=""
fi

FAIL=0

if [ "$NO_APX" -eq 0 ]; then
  echo "==> Updating apx..."
  if [ -n "$APX_BIN" ]; then
    set -- update
    [ "$CHECK" -eq 1 ] && set -- "$@" --check
    [ "$YES" -eq 1 ] && set -- "$@" --yes
    [ "$FORCE" -eq 1 ] && set -- "$@" --force
    [ "$NO_RESTART" -eq 1 ] && set -- "$@" --no-restart
    [ "$CLOSE_OLD" -eq 1 ] && set -- "$@" --close-old
    if ! "$APX_BIN" "$@"; then
      echo "Warning: apx self-update failed; continuing with tool updates." >&2
      FAIL=1
    fi
  elif [ "$CHECK" -eq 1 ]; then
    echo "apx is not installed yet (would install via install.sh)."
  else
    echo "apx not found on PATH; running install.sh..."
    SCRIPT_DIR="$(cd "$(dirname "$0")" 2>/dev/null && pwd || true)"
    if [ -n "$SCRIPT_DIR" ] && [ -f "$SCRIPT_DIR/../install.sh" ]; then
      sh "$SCRIPT_DIR/../install.sh" || FAIL=1
    else
      curl -fsSL "https://raw.githubusercontent.com/${REPO}/${BRANCH}/install.sh" | sh || FAIL=1
    fi
    APX_BIN="$(find_apx || true)"
  fi
fi

if [ "$NO_TOOLS" -eq 0 ]; then
  echo ""
  echo "==> Updating ACP registry, CLIs, and adapters..."
  if [ -z "$APX_BIN" ]; then
    echo "Error: apx binary not found; cannot update CLIs/tools." >&2
    exit 1
  fi
  set -- update tools
  [ "$CHECK" -eq 1 ] && set -- "$@" --check
  [ "$YES" -eq 1 ] && set -- "$@" --yes
  [ "$NO_REGISTRY" -eq 1 ] && set -- "$@" --no-registry
  if [ -n "$TOOL_ARGS" ]; then
    # shellcheck disable=SC2086
    set -- "$@" $TOOL_ARGS
  fi
  if ! "$APX_BIN" "$@"; then
    FAIL=1
  fi
fi

if [ "$FAIL" -ne 0 ]; then
  echo ""
  echo "Global update completed with errors." >&2
  exit 1
fi

echo ""
echo "Global update complete."
