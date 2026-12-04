#!/usr/bin/env sh
# Launcher for the bili-dl skill: runs an up-to-date local build from the
# repository (rebuilding automatically when Go/WebUI sources change) or falls
# back to bili-dl on PATH.
set -eu

# Resolve script directory (following symlinks if invoked via a shim).
TARGET_FILE=$0
while [ -L "$TARGET_FILE" ]; do
  TARGET_DIR=$(CDPATH= cd -- "$(dirname -- "$TARGET_FILE")" && pwd)
  TARGET_FILE=$(readlink "$TARGET_FILE")
  case "$TARGET_FILE" in
    /*) ;;
    *) TARGET_FILE="$TARGET_DIR/$TARGET_FILE" ;;
  esac
done
SCRIPT_DIR=$(CDPATH= cd -- "$(dirname -- "$TARGET_FILE")" && pwd)

if [ -n "${BILI_DL_BIN:-}" ] && [ -x "${BILI_DL_BIN}" ]; then
  exec "${BILI_DL_BIN}" "$@"
fi

REPO_ROOT="${BILI_DL_REPO:-}"
if [ -z "$REPO_ROOT" ] && [ -f "$SCRIPT_DIR/../../../../go.mod" ]; then
  REPO_ROOT=$(CDPATH= cd -- "$SCRIPT_DIR/../../../.." && pwd)
fi

if [ -n "$REPO_ROOT" ] && [ -f "$REPO_ROOT/go.mod" ]; then
  BIN="$REPO_ROOT/bili-dl"
  if command -v go >/dev/null 2>&1; then
    NEEDS_BUILD=0
    if [ ! -x "$BIN" ]; then
      NEEDS_BUILD=1
    elif [ -n "$(find "$REPO_ROOT/cmd" "$REPO_ROOT/internal" -type f -newer "$BIN" -print -quit 2>/dev/null)" ]; then
      NEEDS_BUILD=1
    fi
    if [ "$NEEDS_BUILD" -eq 1 ]; then
      (cd "$REPO_ROOT" && go build -trimpath -ldflags="-s -w" -o "$BIN" ./cmd/bili-dl)
    fi
  fi
  if [ -x "$BIN" ]; then
    exec "$BIN" "$@"
  fi
fi

if command -v bili-dl >/dev/null 2>&1; then
  exec bili-dl "$@"
fi

echo "error: bili-dl binary not found and Go toolchain unavailable to build from source." >&2
exit 1
