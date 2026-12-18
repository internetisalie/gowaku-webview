#!/usr/bin/env bash
# Milestone 1 automated acceptance check:
# - runs two independent WebView sessions
# - navigates View A independently, loads inline HTML, resizes both views
# - closes View A and verifies View B keeps rendering & navigating
# - verifies zero leftover gowaku-webview-helper processes after exit
set -euo pipefail

ROOT_DIR=$(CDPATH= cd -- "$(dirname "$0")/../.." && pwd)
BIN="${TWO_VIEWS_BIN:-$ROOT_DIR/bin/two-views}"
HELPER="${GOWAKU_WEBVIEW_HELPER:-$ROOT_DIR/bin/cef-runtime/gowaku-webview-helper}"

if [ ! -x "$BIN" ]; then
  echo "missing harness binary: $BIN" >&2
  exit 1
fi
if [ ! -x "$HELPER" ]; then
  echo "missing helper binary: $HELPER" >&2
  exit 1
fi

LOG=$(mktemp)
trap 'rm -f "$LOG"' EXIT

timeout 90 "$BIN" -helper "$HELPER" -auto | tee "$LOG"

grep -q '^ACCEPT viewA-init title="View A Page 1"' "$LOG"
grep -q '^ACCEPT viewB-init title="View B Page 1"' "$LOG"
grep -q '^ACCEPT viewA-nav title="View A Page 2" viewB-title="View B Page 1"' "$LOG"
grep -q '^ACCEPT viewA-html title="View A Inline HTML"' "$LOG"
grep -q '^ACCEPT resized ' "$LOG"
grep -q '^ACCEPT viewA-closed$' "$LOG"
grep -q '^ACCEPT viewB-after-close title="View B Page 2"' "$LOG"
grep -q '^ACCEPT exit code=0$' "$LOG"

sleep 1
if pgrep -f 'gowaku-webview-helper' >/dev/null 2>&1; then
  echo "FAIL: leftover gowaku-webview-helper processes found:" >&2
  pgrep -af 'gowaku-webview-helper' >&2
  exit 1
fi

echo "PASS: Milestone 1 two-views acceptance succeeded with zero leftover helper processes."
