#!/usr/bin/env sh
# Safely imports and validates a Bilibili cookie file (either Netscape format or
# semicolon-delimited HTTP Cookie header key=value; ... format such as cookie.txt)
# without printing sensitive cookie values to stdout/stderr.
#
# Usage:
#   import-cookie.sh <cookie-file> [target-cookie-dir] [--proxy URL] [-k]
set -eu

if [ "$#" -lt 1 ]; then
  echo "usage: $0 <cookie-file> [target-cookie-dir] [extra-bili-dl-flags...]" >&2
  exit 2
fi

SRC_FILE=$1
shift

if [ ! -f "$SRC_FILE" ] || [ ! -s "$SRC_FILE" ]; then
  echo "error: cookie source file does not exist or is empty: $SRC_FILE" >&2
  exit 1
fi

TARGET_DIR=""
if [ "$#" -ge 1 ]; then
  case "$1" in
    -*) ;;
    *)
      TARGET_DIR=$1
      shift
      ;;
  esac
fi

if [ -z "$TARGET_DIR" ]; then
  case "$(uname -s)" in
    Darwin)
      TARGET_DIR="$HOME/Library/Application Support/bili-dl"
      ;;
    MINGW*|MSYS*|CYGWIN*)
      TARGET_DIR="${APPDATA:-$HOME/AppData/Roaming}/bili-dl"
      ;;
    *)
      TARGET_DIR="${XDG_CONFIG_HOME:-$HOME/.config}/bili-dl"
      ;;
  esac
fi

SCRIPT_DIR=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
TMP_STAGE=$(mktemp -d)
chmod 700 "$TMP_STAGE"
trap 'rm -rf "$TMP_STAGE"' EXIT INT TERM

cp "$SRC_FILE" "$TMP_STAGE/cookie.txt"
chmod 600 "$TMP_STAGE/cookie.txt"
printf "# cookie validation probe\n" > "$TMP_STAGE/empty_batch.txt"

"$SCRIPT_DIR/bili-dl-run.sh" --cookie-dir "$TMP_STAGE" --batch-file "$TMP_STAGE/empty_batch.txt" "$@"

if [ ! -s "$TMP_STAGE/cookies_bilibili.txt" ]; then
  echo "error: cookies_bilibili.txt was not generated" >&2
  exit 1
fi

mkdir -p "$TARGET_DIR"
DEST="$TARGET_DIR/cookies_bilibili.txt"
if [ -f "$DEST" ]; then
  BAK="${DEST}.bak_$(date +%Y%m%d_%H%M%S)"
  cp "$DEST" "$BAK"
  chmod 600 "$BAK"
fi

cp "$TMP_STAGE/cookies_bilibili.txt" "$DEST"
chmod 600 "$DEST"
echo "[OK] Installed verified Bilibili cookie -> $DEST" >&2
