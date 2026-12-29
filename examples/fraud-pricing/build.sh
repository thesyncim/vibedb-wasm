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

OPT_LEVEL="${OPT_LEVEL:-2}"
if [[ -z "${WASMOPT}" ]]; then
  OPT_LEVEL=1
fi

(cd guest && "$TINYGO" build -target=wasm-unknown -buildmode=c-shared -opt="$OPT_LEVEL" -no-debug -gc=leaking -scheduler=none -panic=trap -o ../fraud_pricing_v1.wasm .)
(cd guest && "$TINYGO" build -target=wasm-unknown -buildmode=c-shared -opt="$OPT_LEVEL" -no-debug -gc=leaking -scheduler=none -panic=trap -tags v2 -o ../fraud_pricing_v2.wasm .)

ls -lh fraud_pricing_v1.wasm fraud_pricing_v2.wasm
