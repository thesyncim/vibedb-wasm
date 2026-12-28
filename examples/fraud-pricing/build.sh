#!/usr/bin/env bash
set -euo pipefail

cd "$(dirname "$0")"
TINYGO="${TINYGO:-/opt/homebrew/bin/tinygo}"

if [[ -z "${WASMOPT:-}" ]]; then
  if command -v wasm-opt >/dev/null 2>&1; then
    WASMOPT="$(command -v wasm-opt)"
  else
    for candidate in /opt/homebrew/Cellar/dart/*/libexec/bin/utils/wasm-opt; do
      if [[ -x "$candidate" ]]; then
        WASMOPT="$candidate"
        break
      fi
    done
  fi
fi
export WASMOPT="${WASMOPT:-}"

# Build policy v1 and v2 as compact freestanding WebAssembly modules
# (zero WASI/scheduler overhead, zero-alloc columnar batch + scalar exports).
(cd guest && "$TINYGO" build -target=wasm-unknown -opt=2 -no-debug -gc=leaking -scheduler=none -o ../fraud_pricing_v1.wasm .)
(cd guest && "$TINYGO" build -target=wasm-unknown -opt=2 -no-debug -gc=leaking -scheduler=none -tags v2 -o ../fraud_pricing_v2.wasm .)

ls -lh fraud_pricing_v1.wasm fraud_pricing_v2.wasm
