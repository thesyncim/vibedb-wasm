#!/usr/bin/env bash
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
TINYGO="${TINYGO:-/opt/homebrew/bin/tinygo}"

if ! command -v "$TINYGO" >/dev/null 2>&1; then
  echo "error: tinygo not found at '$TINYGO' (set TINYGO env var)" >&2
  exit 1
fi

# TinyGo 0.41.x supports Go 1.19 through 1.26; select a compatible toolchain
# automatically when the ambient go binary is Go 1.27+.
if command -v go >/dev/null 2>&1; then
  GOVERS="$(go env GOVERSION 2>/dev/null || true)"
  case "$GOVERS" in
    go1.19*|go1.20*|go1.21*|go1.22*|go1.23*|go1.24*|go1.25*|go1.26*)
      ;;
    *)
      if [[ -z "${GOROOT:-}" ]]; then
        for cand in "${HOME}"/sdk/go1.26*/bin; do
          if [[ -x "${cand}/go" ]]; then
            export PATH="${cand}:${PATH}"
            export GOROOT="$(cd "${cand}/.." && pwd)"
            break
          fi
        done
      fi
      if [[ -z "${GOROOT:-}" ]]; then
        export GOTOOLCHAIN="${GOTOOLCHAIN:-go1.26.0}"
      fi
      ;;
  esac
fi

OUT="${SCRIPT_DIR}/smart_ranker.wasm"
FLAGS=(
  -target=wasi
  -scheduler=none
  -gc=leaking
  -no-debug
  -opt=2
)

HAVE_WASMOPT=0
if [[ -n "${WASMOPT:-}" && -x "${WASMOPT}" ]]; then
  HAVE_WASMOPT=1
elif command -v wasm-opt >/dev/null 2>&1; then
  HAVE_WASMOPT=1
fi

if [[ "$HAVE_WASMOPT" -eq 1 ]]; then
  (
    cd "${SCRIPT_DIR}/guest"
    "$TINYGO" build -o "$OUT" "${FLAGS[@]}" .
  )
else
  # TinyGo 0.41.x runs wasm-ld (--lto-O2 --strip-debug) before optionally
  # calling wasm-opt; when binaryen/wasm-opt is absent, extract the linked
  # module directly from the -work directory.
  BUILD_LOG="$(mktemp)"
  WORK_DIR=""
  cleanup() {
    rm -f "$BUILD_LOG"
    if [[ -n "$WORK_DIR" && -d "$WORK_DIR" ]]; then
      rm -rf "$WORK_DIR"
    fi
  }
  trap cleanup EXIT

  set +e
  (
    cd "${SCRIPT_DIR}/guest"
    "$TINYGO" build -work -o "$OUT" "${FLAGS[@]}" .
  ) >"$BUILD_LOG" 2>&1
  STATUS=$?
  set -e

  WORK_DIR="$(sed -n 's/^WORK=//p' "$BUILD_LOG" | head -n 1)"
  if [[ "$STATUS" -ne 0 ]]; then
    if [[ -n "$WORK_DIR" && -f "$WORK_DIR/main" ]] && grep -q "could not find wasm-opt" "$BUILD_LOG"; then
      cp "$WORK_DIR/main" "$OUT"
      echo "note: wasm-opt not found; using wasm-ld --lto-O2 --strip-debug output directly" >&2
    else
      cat "$BUILD_LOG" >&2
      exit "$STATUS"
    fi
  fi
fi

# Sanity-check WebAssembly binary magic (\0asm).
MAGIC="$(od -An -tx1 -N4 "$OUT" | tr -d ' \n')"
if [[ "$MAGIC" != "0061736d" ]]; then
  echo "error: invalid wasm magic header: $MAGIC" >&2
  exit 1
fi

BYTES="$(wc -c < "$OUT" | tr -d ' ')"
echo "built $OUT ($BYTES bytes)"
