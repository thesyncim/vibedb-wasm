# Authoring TinyGo Extensions

Extensions built with `github.com/thesyncim/vibedb-wasm/guest` require **zero `"unsafe"` imports**, **zero external dependencies**, and **zero manual pointer or scratch-buffer plumbing**.

## 1. Guest Module Setup

TinyGo `0.41.1` supports Go `1.19` through `1.26` (it rejects `go 1.27`). Keep your host app on `go 1.27` and place guest code in `guest/` with its own `go.mod`:

```go
module my-extension-guest

go 1.26

require github.com/thesyncim/vibedb-wasm/guest v0.3.0
```

## 2. Declare Your Extension in `init()`

```go
package main

import "github.com/thesyncim/vibedb-wasm/guest"

func init() {
    guest.Extension("my-ext", "1.0.0", "Example multi-op extension")
    guest.I64("double_it", "Multiply input by 2", func(x int64) int64 { return x * 2 })
    guest.TextToBool("is_vip", "True if text starts with VIP:", func(in []byte) bool {
        return len(in) >= 4 && string(in[:4]) == "VIP:"
    })
}

func main() {}
```

See the [Operations Cookbook](operations.md) for `Text`, `Bytes`, `JSON`, `Func` (multi-arg, NULLs, broadcast, structured UTF-8 errors), `VecPairF32` (host SIMD), `Aggregate`, `TableFunc`, and `HostCall`.

## 3. Build Flags

```sh
tinygo build \
  -target=wasm-unknown \
  -buildmode=c-shared \
  -opt=2 \
  -no-debug \
  -gc=leaking \
  -scheduler=none \
  -panic=trap \
  -o my_ext.wasm .
```

- **`-target=wasm-unknown`**: freestanding WebAssembly with zero WASI imports.
- **`-buildmode=c-shared`**: emits WASI reactor `_initialize` so package `init()` registers all operations before the first call.
- **`-gc=leaking -scheduler=none -panic=trap`**: eliminates GC pauses and scheduler overhead; panics become deterministic traps quarantined by `InstancePool`.
- Avoid importing `fmt` or `reflect` in guest code to keep `.wasm` binaries compact (20–30 KiB for full multi-op modules). Use `guest.Err("message")` and `BytesWriter.WriteInt64` / `WriteF64Fixed`.
- Avoid `bytes.Equal` in TinyGo `0.41.x` hot paths (it lowers `string(a) == string(b)` through `runtime.alloc`, leaking under `-gc=leaking`). Use `guest.EqualBytes(a, b)` instead.

### Missing `wasm-opt`

If `wasm-opt` is not on `PATH`, set `WASMOPT` (on macOS with Homebrew Dart it lives under `/opt/homebrew/Cellar/dart/*/libexec/bin/utils/wasm-opt`) or fall back to `-opt=1` (as in each example's `build.sh`).

## 4. Classic VibeDB SQL Binding

If you also want to bind an extension directly to VibeDB SQL's `vibedb_eval_*` symbols inside the same `.wasm`, export 1-line zero-`unsafe` wrappers:

```go
//export vibedb_eval_bytes_batch
func exportRedact(inDataPtr, inOffsetsPtr, count, outDataPtr, outOffsetsPtr, outCap int32) int32 {
    return guest.RunClassicBytes("redact_pii", inDataPtr, inOffsetsPtr, count, outDataPtr, outOffsetsPtr, outCap)
}
```

And register from Go without manual base64 encoding using `vibedbdriver.RegisterSQL(db, wasmBytes, ...)`.
