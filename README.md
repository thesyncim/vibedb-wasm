# vibedb-wasm

Optional [wazero](https://github.com/tetratelabs/wazero)-backed WebAssembly 2.0 UDF runtime extracted from VibeDB core (`internal/wasmext`).

Zero cgo, zero dependencies on `github.com/thesyncim/vibedb`, and optional `-tags nowasm` stub support.

## Features

- WebAssembly 2.0 compilation with 128-bit SIMD via `wazero` (`Compile`, `Module`).
- Bounded, lock-free warm-path `InstancePool` with trap quarantine and deterministic teardown (`Close`, `Drain`).
- Sandboxed `wasi_snapshot_preview1` environment with no host filesystem access and bounded diagnostic stdout/stderr buffers.
- Optional `vibedb` host SIMD module (`vibedb_simd_dot_f32`, `vibedb_simd_cosine_f32`, `vibedb_simd_l2_f32`) with Go 1.27 `simd/archsimd` acceleration on amd64/arm64 when built with `GOEXPERIMENT=simd`, and portable scalar fallbacks elsewhere.
- Zero-allocation columnar batch execution (`BatchRunner`) for `i64`, `f64`, `f32`, `i64_binary`, `bytes`, `f32_dot`, `f32_cosine`, and `f32_l2` kernels.

## Installation

```sh
go get github.com/thesyncim/vibedb-wasm@v0.2.0
```

## One-Line VibeDB Integration

The root module (`github.com/thesyncim/vibedb-wasm`) stays completely free of `github.com/thesyncim/vibedb`. To enable `CREATE FUNCTION ... LANGUAGE wasm` in any VibeDB binary, add the [`vibedbdriver`](vibedbdriver) submodule with a single blank import:

```go
package main

import (
	"database/sql"

	_ "github.com/thesyncim/vibedb-wasm/vibedbdriver"
)

func main() {
	db, err := sql.Open("vibedb", "app.db")
	// CREATE FUNCTION ... LANGUAGE wasm is now enabled.
	_ = db
	_ = err
}
```

For explicit wiring or tests, call `vibedbdriver.Register()` or pass `vibedbdriver.NewRuntime()` to `driver.RegisterWASMRuntime(...)`.

## Examples (TinyGo WebAssembly Extensions)

All three examples use only `import _ "github.com/thesyncim/vibedb-wasm/vibedbdriver"` and ship prebuilt `.wasm` binaries (zero heap allocations on warm WASM calls, benchmarked on `darwin/arm64` Apple M4 Max with `GOEXPERIMENT=simd`):

| Example | `.wasm` Size | ABI Paths | Verified Speedup & Allocs |
| --- | ---: | --- | --- |
| [`examples/fraud-pricing`](examples/fraud-pricing) | `2,408 B` (`v1`) + `2,410 B` (`v2`) | `i64_binary`, `i64`, `f64` batch + scalar + live `CREATE OR REPLACE` hot-swap | `risk_score_bps`: **4.17×** (`122.8 µs` vs `511.5 µs` / 1,024 rows), `tiered_fee_cents`: **2.80×** (`82.4 µs` vs `230.9 µs`), `0 B/op, 0 allocs/op` |
| [`examples/smart-ranker`](examples/smart-ranker) | `15,309 B` | host SIMD (`f32_cosine`, `f32_dot`, `f32_l2`), `f64` / `f32` batch, `CallWithStack` scalar | `recency_decay`: **7.6×** (`68.7 µs` vs `521.8 µs` / 1,024 rows), `cosine_sim` 1536-dim: `11.4 µs` (`7.4 ns/dim`), `0 B/op, 0 allocs/op` |
| [`examples/pii-guard`](examples/pii-guard) | `11,599 B` (`7,303` + `2,498` + `1,798 B`) | `bytes` batch (zero WASI / host imports) | `redact_pii`: **1.62×** (`361.5 µs` vs `586.4 µs` / 64 rows, `13.4 MB/s`), `luhn_valid`: **1.72×** (`150.5 µs` vs `259.0 µs`, `32.2 MB/s`), `0 B/op, 0 allocs/op` |

## Documentation

- [Documentation Index](docs/README.md)
- [Architecture](docs/architecture.md) — sandbox, `wasi_snapshot_preview1`, `InstancePool`, columnar batch ABI, host SIMD, and `vibedbdriver` seam
- [API Reference](docs/api.md) — exported types, limits, error semantics, and `-tags nowasm`
- [Authoring TinyGo Extensions](docs/authoring-tinygo-extensions.md) — TinyGo `0.41.1` flags, scratch buffers, `bytes` vs. numeric ABIs, and live hot-swap
- [Testing & Benchmarks](docs/testing.md) — `-race`, `-tags nowasm`, `GOEXPERIMENT=simd`, fuzz smoke, and rebuilding `.wasm` artifacts

## Testing

```sh
go vet ./...
go test -race -count=1 ./...
go test -tags nowasm -count=1 ./...
GOEXPERIMENT=simd go test -race -count=1 ./...
```

Run the nested submodules (`vibedbdriver`, `examples/fraud-pricing`, `examples/smart-ranker`, `examples/pii-guard`) with:

```sh
for d in vibedbdriver examples/fraud-pricing examples/smart-ranker examples/pii-guard; do
  (cd "$d" && go vet ./... && GOEXPERIMENT=simd go test -race -count=1 ./...)
done
```
