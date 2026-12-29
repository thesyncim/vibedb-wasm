# vibedb-wasm

A **zero-`unsafe`**, zero-cgo WebAssembly 2.0 extension runtime and TinyGo guest SDK backed by [`wazero`](https://github.com/tetratelabs/wazero).

One `.wasm` module built with [`github.com/thesyncim/vibedb-wasm/guest`](guest) declares its own schema (`VDBX` manifest), bundles any number of operations, calls host hardware SIMD (NEON / AVX2) and safe Go callbacks (`HostCap`), and executes at **`0 B/op, 0 allocs/op`** on warm columnar batches — with **`0` `"unsafe"` imports** across the entire repository (enforced mechanically by `TestZeroUnsafeAnywhere`).

## 7 Operations You Can Build in Safe Go

| # | Operation Archetype | Guest Registrar | Host Method | Example |
| --- | --- | --- | --- | --- |
| 1 | Numeric scalar & vectorized batch | `guest.I64`, `guest.F64`, `guest.F32`, `guest.I64Binary`, `guest.F64Binary` | `op.EvalI64`, `op.EvalF64`, `op.EvalF32`, `op.EvalI64Binary`, `op.EvalF64Binary` | [`examples/fraud-pricing`](examples/fraud-pricing) |
| 2 | Text / Bytes / JSON transforms (multiple per `.wasm`) | `guest.Text`, `guest.Bytes`, `guest.JSON` | `op.EvalBytes` | [`examples/pii-guard`](examples/pii-guard) |
| 3 | Text / Bytes → typed predicates & metrics | `guest.TextToBool`, `guest.TextToI64`, `guest.TextToF64` | `op.EvalBytesToBool`, `op.EvalBytesToI64`, `op.EvalBytesToF64` | [`examples/pii-guard`](examples/pii-guard) (`luhn_valid`) |
| 4 | Multi-arg mixed types (NULLs, broadcast, UTF-8 errors) | `guest.Func` | `op.Call`, `op.EvalBatch` | [`examples/event-router`](examples/event-router) |
| 5 | Zero-copy hardware SIMD vector kernels | `guest.VecPairF32` + `guest.SimdCosineF32` / `SimdDotF32` / `SimdL2F32` | `op.EvalVecPairF32` | [`examples/smart-ranker`](examples/smart-ranker) |
| 6 | Stateful mergeable parallel aggregates | `guest.Aggregate` (`Init` / `Step` / `Merge` / `Finalize`) | `op.NewAggregate` → `Step` / `Merge` / `Finalize` | [`examples/fraud-pricing`](examples/fraud-pricing), [`examples/event-router`](examples/event-router) |
| 7 | Table-valued / set-returning functions (TVFs) | `guest.TableFunc` | `op.EvalBatch` (`out.RowMap`) | [`examples/pii-guard`](examples/pii-guard), [`examples/event-router`](examples/event-router) |
| + | Safe typed Host Capabilities (`HostCap`) | `guest.HostCall(name, req, dst)` | `Config.HostCaps` / `StaticKV` | [`examples/event-router`](examples/event-router) |

## Quickstart

**1. Guest extension (pure safe Go — zero `"unsafe"`, zero dependencies):**

```go
package main

import "github.com/thesyncim/vibedb-wasm/guest"

func init() {
	guest.Extension("my-ext", "1.0.0", "Multi-op extension")
	guest.I64("fee_cents", "Tiered fee", func(cents int64) int64 { return 30 + (cents*290)/10000 })
	guest.TextToBool("is_vip", "VIP prefix check", func(in []byte) bool {
		return len(in) >= 4 && guest.EqualBytes(in[:4], []byte("VIP:"))
	})
}

func main() {}
```

**2. Load & execute from Go:**

```go
ext, err := wasmext.LoadExtension(ctx, wasmBytes, wasmext.Config{
	DisableWASI: true,
	HostCaps:    []wasmext.HostCap{wasmext.StaticKV("policy", map[string]string{"k1": "allow"})},
}, wasmext.PoolConfig{MaxInstances: 4, Prewarm: 2})
defer ext.Close(ctx)

feeOp, _ := ext.Op("fee_cents")
err = feeOp.EvalI64(ctx, amounts, fees) // 0 B/op, 0 allocs/op
```

**3. Enable `CREATE FUNCTION ... LANGUAGE wasm` in VibeDB SQL:**

```go
import (
	"database/sql"

	"github.com/thesyncim/vibedb-wasm/vibedbdriver"
)

func setup(db *sql.DB, wasmBytes []byte) error {
	return vibedbdriver.RegisterSQL(db, wasmBytes, vibedbdriver.SQLFuncSpec{
		Name: "redact_pii", ParamTypes: []string{"TEXT"}, ReturnType: "TEXT", Symbol: "vibedb_eval_bytes_batch",
	})
}
```

## Installation

```sh
go get github.com/thesyncim/vibedb-wasm@v0.3.0
go get github.com/thesyncim/vibedb-wasm/guest@v0.3.0         # TinyGo guest SDK (zero deps)
go get github.com/thesyncim/vibedb-wasm/vibedbdriver@v0.3.1  # VibeDB SQL adapter (VDBX Extension ABI v1)
```

## Measured Benchmarks (Apple M4 Max, `darwin/arm64`, Go 1.27.0, TinyGo 0.41.1, `GOEXPERIMENT=simd`)

All four examples are freestanding (`-target=wasm-unknown -buildmode=c-shared -gc=leaking -scheduler=none -panic=trap`), ship prebuilt `.wasm` binaries, and execute with **`0` `"unsafe"` imports** and **`0 B/op, 0 allocs/op`**:

| Example / Benchmark | `.wasm` Size | Latency / Throughput | Allocs |
| --- | ---: | --- | ---: |
| `InstancePoolAcquireReleaseParallel-16` | — | **60.17 ns/op** | `0 B/op, 0 allocs/op` |
| [`examples/fraud-pricing`](examples/fraud-pricing) — `risk_score_bps` (1,024 rows) | `21 KiB` | **64.1 µs** vs `162.8 µs` scalar (**2.54×**) | `0 B/op, 0 allocs/op` |
| [`examples/fraud-pricing`](examples/fraud-pricing) — `tiered_fee_cents` (1,024 rows) | `21 KiB` | **43.3 µs** vs `197.9 µs` scalar (**4.57×**) | `0 B/op, 0 allocs/op` |
| [`examples/smart-ranker`](examples/smart-ranker) — `recency_decay` (1,024 rows) | `24 KiB` | **59.0 µs** vs `201.6 µs` scalar (**3.42×**) | `0 B/op, 0 allocs/op` |
| [`examples/smart-ranker`](examples/smart-ranker) — `cosine_sim` (1536-dim NEON SIMD) | `24 KiB` | **10.17 µs** (`6.62 ns/dim`) | `0 B/op, 0 allocs/op` |
| [`examples/pii-guard`](examples/pii-guard) — single module (5 ops incl. `BOOLEAN` + TVF) | `29 KiB` | `redact_pii`: **274.4 µs** (`17.68 MB/s`), `luhn_valid`: **68.6 µs** (`70.74 MB/s`) | `0 B/op, 0 allocs/op` |
| [`examples/event-router`](examples/event-router) — `enrich_event` (64 JSON + broadcast) | `23 KiB` | **53.0 µs** (`56.73 MB/s`) | `0 B/op, 0 allocs/op` |
| [`examples/event-router`](examples/event-router) — `authorize_tenant` (`HostCap` round-trip) | `23 KiB` | **2.02 µs/op** (1,000,000 ops, 0 heap leak) | `0 B/op, 0 allocs/op` |

## Documentation

- [Operations Cookbook](docs/operations.md) — all 7 archetypes + `HostCap` with Guest, Host Go, and SQL snippets
- [Extension ABI v1 (`VDBX`) Specification](docs/abi.md) — binary wire format for TinyGo, Rust, C, Zig, and WAT
- [Authoring TinyGo Extensions](docs/authoring-tinygo-extensions.md) — flags, `guest.EqualBytes`, zero-alloc rules, and SQL binding
- [API Reference](docs/api.md) — `LoadExtension`, `Op`, `Batch`, `HostCap`, `StaticKV`, `BatchRunner`, errors, and `-tags nowasm`
- [Architecture](docs/architecture.md) — sandbox, `wasi_snapshot_preview1`, lock-free `InstancePool`, host SIMD, and `vibedbdriver`
- [Testing & Benchmarks](docs/testing.md) — `TestZeroUnsafeAnywhere`, `-race`, `GOEXPERIMENT=simd`, `-tags nowasm`, fuzzing, and rebuilding `.wasm`

## Testing

```sh
go vet ./...
go test -race -count=1 ./...       # includes TestZeroUnsafeAnywhere
go test -tags nowasm -count=1 ./...
GOEXPERIMENT=simd go test -race -count=1 ./...
```

```sh
(cd guest && go vet ./... && go test -race -count=1 ./...)
(cd vibedbdriver && go vet ./... && GOEXPERIMENT=simd go test -race -count=1 ./... && go test -tags nowasm -count=1 ./...)
for d in examples/fraud-pricing examples/smart-ranker examples/pii-guard examples/event-router; do
  (cd "$d" && go vet ./... && GOEXPERIMENT=simd go test -race -count=1 ./...)
done
```
