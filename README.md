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
go get github.com/thesyncim/vibedb-wasm@v0.1.0
```

## Wiring into VibeDB `sql/driver`

VibeDB core omits `wazero` by default. Register a `driver.WASMRuntime` adapter in your application startup to enable `CREATE FUNCTION ... LANGUAGE wasm`:

```go
package main

import (
	"context"

	wasmext "github.com/thesyncim/vibedb-wasm"
	"github.com/thesyncim/vibedb/sql/driver"
)

type runtimeAdapter struct{}

func (runtimeAdapter) Compile(ctx context.Context, wasmBytes []byte, cfg driver.WASMRuntimeConfig) (driver.WASMModule, error) {
	mod, err := wasmext.Compile(ctx, wasmBytes, wasmext.Config{
		MaxMemoryPages: cfg.MaxMemoryPages,
	})
	if err != nil {
		return nil, err
	}
	return &moduleAdapter{mod: mod}, nil
}

// Implement driver.WASMModule, driver.WASMBatchRunner, and driver.WASMScalarRunner
// by delegating to *wasmext.Module, *wasmext.BatchRunner, and *wasmext.InstancePool.

func init() {
	driver.RegisterWASMRuntime(runtimeAdapter{})
}
```

## Testing

```sh
go vet ./...
go test -race -count=1 ./...
go test -tags nowasm -count=1 ./...
GOEXPERIMENT=simd go test -race -count=1 ./...
```
