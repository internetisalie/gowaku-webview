#!/usr/bin/env bash
# Download pinned CEF + nanopb (if not cached), generate nanopb C bindings,
# and compile the Linux amd64 native helper binary beside the CEF runtime.
set -euo pipefail

ROOT_DIR=$(CDPATH= cd -- "$(dirname "$0")/.." && pwd)
CACHE_BASE="${XDG_CACHE_HOME:-$HOME/.cache}/gowaku-webview"
mkdir -p "$CACHE_BASE"

CEF_NAME="cef_binary_158.0.7+g8900448+chromium-158.0.8127.108_linux64_minimal"
CEF_SHA256="c3000d1c405d083ecc8607908a1c211a1ea069c208a129de32d1fdf462381085"
CEF_DIR="${CEF_DIST:-$CACHE_BASE/$CEF_NAME}"

if [ ! -f "$CEF_DIR/include/cef_api_hash.h" ]; then
  ARCHIVE="$CACHE_BASE/$CEF_NAME.tar.bz2"
  if [ ! -f "$ARCHIVE" ]; then
    echo "Downloading pinned CEF archive: $CEF_NAME"
    curl -fL --retry 3 "https://cef-builds.spotifycdn.com/$CEF_NAME.tar.bz2" -o "$ARCHIVE"
  fi
  echo "$CEF_SHA256  $ARCHIVE" | sha256sum -c -
  tar xjf "$ARCHIVE" -C "$CACHE_BASE"
fi

NANOPB_VER="0.4.9.1"
NANOPB_NAME="nanopb-${NANOPB_VER}-linux-x86"
NANOPB_DIR="${NANOPB_DIST:-$CACHE_BASE/$NANOPB_NAME}"
if [ ! -f "$NANOPB_DIR/pb_encode.c" ]; then
  NP_ARCHIVE="$CACHE_BASE/$NANOPB_NAME.tar.gz"
  if [ ! -f "$NP_ARCHIVE" ]; then
    echo "Downloading nanopb $NANOPB_VER"
    curl -fL --retry 3 "https://jpa.kapsi.fi/nanopb/download/$NANOPB_NAME.tar.gz" -o "$NP_ARCHIVE"
  fi
  tar xzf "$NP_ARCHIVE" -C "$CACHE_BASE"
fi

GEN_DIR="$ROOT_DIR/helper/cef/gen"
mkdir -p "$GEN_DIR"
"$NANOPB_DIR/generator-bin/nanopb_generator" \
  -I "$ROOT_DIR/proto" \
  -D "$GEN_DIR" \
  "$ROOT_DIR/proto/webview.proto"

OUT_DIR="${HELPER_OUT:-$ROOT_DIR/bin/cef-runtime}"
mkdir -p "$OUT_DIR"
for f in "$CEF_DIR"/Release/* "$CEF_DIR"/Resources/*; do
  base="${f##*/}"
  if [ ! -e "$OUT_DIR/$base" ]; then
    ln -s "$f" "$OUT_DIR/$base"
  fi
done

"${CC:-cc}" -O2 -Wall -Wextra -D_GNU_SOURCE -DPB_ENABLE_MALLOC \
  -I"$CEF_DIR" \
  -I"$NANOPB_DIR" \
  -I"$GEN_DIR" \
  "$ROOT_DIR/helper/cef/main.c" \
  "$GEN_DIR/webview.pb.c" \
  "$NANOPB_DIR/pb_common.c" \
  "$NANOPB_DIR/pb_encode.c" \
  "$NANOPB_DIR/pb_decode.c" \
  -L"$CEF_DIR/Release" -lcef \
  -Wl,-rpath,'$ORIGIN' -Wl,--allow-shlib-undefined \
  -o "$OUT_DIR/gowaku-webview-helper"

echo "Built helper: $OUT_DIR/gowaku-webview-helper"
