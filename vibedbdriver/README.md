# vibedbdriver

One-line plug-in submodule that registers [`github.com/thesyncim/vibedb-wasm`](..) as VibeDB's process-wide WebAssembly UDF runtime so `CREATE FUNCTION ... LANGUAGE wasm` works immediately.

Zero cgo. Zero core edits required.

## Usage

Add a single blank import to your application startup:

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

To register every scalar operation declared by a self-describing `VDBX` Extension ABI v1 `.wasm` module in one call:

```go
if err := vibedbdriver.RegisterExtension(db, wasmBytes); err != nil {
	return err
}
```

## Supported ABIs & Kernels

- **Extension ABI v1 (`VDBX`)** via `driver.WASMExtensionModule`, `driver.WASMOpRunner`, and `driver.WASMOpBatchRunner`:
  - Auto-discovers self-describing manifest ops (`HasExtensionOp`, `ExtensionOp`, `NewOpRunner`)
  - Zero-alloc warm columnar batch paths: `EvalI64`, `EvalF64`, `EvalF32`, `EvalI64Binary`, `EvalBytes`, `EvalBytesToBool`
  - Single-row `Call` fast paths over pooled scratch arenas (including `TEXT`/`BYTEA`/`JSONB` transforms, `BOOLEAN` predicates, multi-arg scalar ops, `VECTOR` pairs, and structured UTF-8 guest errors)
  - Convenience helpers: `DescribeWASM(ctx, wasmBytes)`, `RegisterExtension(db, wasmBytes)`, and `RegisterSQL(db, wasmBytes, specs...)`
- **Columnar Batch ABI** (zero-alloc warm path via pooled `BatchRunner`):
  - `vibedb_eval_i64_batch` (`i64`)
  - `vibedb_eval_f64_batch` (`f64`)
  - `vibedb_eval_f32_batch` (`f32`)
  - `vibedb_eval_i64_binary_batch` (`i64_binary`)
  - `vibedb_eval_bytes_batch` (`bytes`)
  - `vibedb_eval_f32_dot` (`f32_dot`)
  - `vibedb_eval_f32_cosine` (`f32_cosine`)
  - `vibedb_eval_f32_l2` (`f32_l2`)
- **Direct Scalar Exports** (zero-alloc warm path via pooled `InstancePool`):
  - `CallI64`, `CallF64`, `CallI32`, and arbitrary-arity `CallWithStack`

## Build & Test

```sh
go vet ./...
GOEXPERIMENT=simd go test -race -v -count=1 ./...
go test -tags nowasm -count=1 ./...
```
