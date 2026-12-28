#!/usr/bin/env bash
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
TINYGO_BIN="${TINYGO:-/opt/homebrew/bin/tinygo}"

if ! command -v "$TINYGO_BIN" >/dev/null 2>&1; then
  echo "error: tinygo not found at $TINYGO_BIN (set TINYGO env var)" >&2
  exit 1
fi

if [[ -z "${WASMOPT:-}" ]] && ! command -v wasm-opt >/dev/null 2>&1; then
  for candidate in /opt/homebrew/Cellar/dart/*/libexec/bin/utils/wasm-opt; do
    if [[ -x "$candidate" ]]; then
      export WASMOPT="$candidate"
      break
    fi
  done
fi

OUT_DIR="$SCRIPT_DIR/../wasm"
mkdir -p "$OUT_DIR"

cd "$SCRIPT_DIR"

OPT_LEVEL="${OPT_LEVEL:-2}"
if [[ -z "${WASMOPT:-}" ]] && ! command -v wasm-opt >/dev/null 2>&1; then
  echo "note: wasm-opt not found; falling back to -opt=1" >&2
  OPT_LEVEL=1
fi

for fn in redact_pii extract_domain luhn_valid; do
  out="$OUT_DIR/${fn}.wasm"
  "$TINYGO_BIN" build \
    -target=wasm-unknown \
    -buildmode=c-shared \
    -opt="$OPT_LEVEL" \
    -no-debug \
    -scheduler=none \
    -gc=leaking \
    -panic=trap \
    -o "$out" \
    "./${fn}"
  size=$(wc -c < "$out" | tr -d ' ')
  echo "built wasm/${fn}.wasm (${size} bytes)"
done
