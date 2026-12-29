# API Reference

## Root Module: `github.com/thesyncim/vibedb-wasm` (package `wasmext`)

### Extension ABI v1 (`VDBX`)

`LoadExtension(ctx, wasmBytes, cfg, poolCfg) (*Extension, error)` compiles a self-describing WebAssembly module, pre-warms its bounded `InstancePool`, and reads the `VDBX` manifest once:

- `(*Extension).Info() ExtensionInfo`, `Ops() []*Op`, `Op(name string) (*Op, bool)`, `Call(ctx, opName, args...) (Value, error)`, `Close(ctx)`, `Drain(ctx)`
- `(*Op).Call(ctx, args...) (Value, error)` — single-row typed call across all 8 `ColType` values (`ColI64`, `ColF64`, `ColF32`, `ColBool`, `ColText`, `ColBytes`, `ColJSON`, `ColVecF32`), NULLs, and `*GuestError`
- `(*Op).EvalBatch(ctx, in *Batch, out *Batch) error` — universal multi-arg mixed-type batch & TVF execution (`out.RowMap`) with constant-column broadcast and NULL bitsets
- Zero-alloc typed batch fast paths: `EvalI64`, `EvalF64`, `EvalF32`, `EvalI64Binary`, `EvalF64Binary`, `EvalBytes`, `EvalBytesToBool`, `EvalBytesToI64`, `EvalBytesToF64`, `EvalVecPairF32`
- Stateful mergeable aggregates: `(*Op).NewAggregate(ctx) (*AggregateHandle, error)` with `Reset`, `Step`, `Merge`, `Finalize`, and serializable `StateBytes()`
- Safe host capabilities: `Config.HostCaps []HostCap` and `StaticKV(name, entries)`

See [Operations Cookbook](operations.md) and [Extension ABI v1 Spec](abi.md).

### Constants

| Constant | Value | Description |
| --- | --- | --- |
| `PageSize` | `65536` | Bytes per WebAssembly linear memory page (64 KiB) |
| `DefaultMaxMemoryPages` | `64` | Default linear memory limit per instance (4 MiB) |
| `DefaultMaxLogBytes` | `4096` | Default per-instance WASI stdout/stderr buffer cap |
| `DefaultMaxInstances` | `16` | Default `InstancePool` capacity |
| `HardMaxMemoryPages` | `16384` | Absolute ceiling on linear memory pages (1 GiB) |
| `VibeDBHostModuleName` | `"vibedb"` | Host SIMD intrinsics module name |
| `GuestErrInvalidArg` | `-1` | Canonical guest error code for invalid pointer/count arguments |
| `GuestErrOutputTooSmall` | `-2` | Canonical guest error code mapped to `ErrOutputBufferTooSmall` |
| `GuestErrFault` | `-3` | Canonical guest error code for internal guest faults |

ABI export name constants: `ExportScratchPtr`, `ExportScratchCap`, `ExportSetScratchBase`, `ExportEvalI64Batch`, `ExportEvalF64Batch`, `ExportEvalF32Batch`, `ExportEvalI64BinaryBatch`, `ExportEvalBytesBatch`, `ExportEvalF32Dot`, `ExportEvalF32Cosine`, `ExportEvalF32L2`.

### Configuration

#### `Config`

| Field | Type | Default | Description |
| --- | --- | --- | --- |
| `MaxMemoryPages` | `uint32` | `64` (clamped to `16384`) | Hard linear memory ceiling enforced at compile and `memory.grow` |
| `MaxLogBytes` | `int` | `4096` | Per-instance WASI diagnostic buffer capacity |
| `EnableCancellation` | `bool` | `false` | Enables `wazero` loop-check preemption on context cancel/deadline |
| `DisableWASI` | `bool` | `false` | Omits the sandboxed `wasi_snapshot_preview1` host module |
| `DisableHostSIMD` | `bool` | `false` | Omits the `"vibedb"` host SIMD intrinsics module |
| `DeterministicSeed` | `uint64` | `0` | Non-zero enables deterministic SplitMix64 `random_get` |
| `ClockNowNanos` | `func(clockID uint32) uint64` | `nil` | Optional deterministic override for `clock_time_get` |
| `HostImports` | `[]HostImport` | `nil` | Custom typed Go host callbacks (not present under `-tags nowasm`) |
| `ForceInterpreter` | `bool` | `false` | Forces the portable interpreter instead of native JIT |

#### `PoolConfig`

| Field | Type | Default | Description |
| --- | --- | --- | --- |
| `MaxInstances` | `int` | `16` | Maximum concurrent and cached instances |
| `Prewarm` | `int` | `0` (`1` in `NewBatchRunner`) | Instances eagerly instantiated (clamped to `[0, MaxInstances]`) |

### Core Types & Methods

- **`Compile(ctx, wasmBytes, cfg) (*Module, error)`** — Validates and compiles a WebAssembly 2.0 binary into an immutable `Module`.
  - `(*Module).ResolveFunc(name string) (FuncHandle, error)`
  - `(*Module).ResolveBatchHandles() (BatchHandles, error)`
  - `(*Module).ExportNames() []string`
  - `(*Module).NewInstance(ctx) (*Instance, error)`
  - `(*Module).Close(ctx) error`
  - `(*Module).Closed() bool`
- **`FuncHandle`** — Value handle with `Valid() bool`, `NumParams() int`, `NumResults() int`.
- **`Instance`** — Single-threaded sandbox (use `InstancePool` or `BatchRunner` for concurrent access):
  - Lifecycle: `Close(ctx)`, `Poisoned() bool`, `Memory() api.Memory`, `MemoryPages() uint32`, `Logs() []byte`, `ClearLogs()`, `ResolveFunc(name)`.
  - Zero-alloc calls: `CallWithStack`, `Call0`, `CallRetI32`, `CallI32`, `CallI32Void`, `CallI32_2`, `CallI32_3`, `CallI32_4`, `CallI32_6`, `CallF32_3`, `CallI64`, `CallF64`, `CallStart`.
- **`NewInstancePool(ctx, mod, cfg) (*InstancePool, error)`**:
  - `Acquire(ctx) (*Instance, error)`, `Release(inst *Instance)`, `Close()`, `Drain(ctx) error`, `Stats() PoolStats`.
- **`NewBatchRunner(ctx, mod, cfg) (*BatchRunner, error)`**:
  - `EvalI64Batch(ctx, in, dst) error`
  - `EvalF64Batch(ctx, in, dst) error`
  - `EvalF32Batch(ctx, in, dst) error`
  - `EvalI64BinaryBatch(ctx, a, b, dst) error`
  - `EvalBytesBatch(ctx, inData, inOffsets, dstData, dstOffsets) ([]byte, []uint32, error)`
  - `EvalF32Dot(ctx, a, b) (float32, error)`
  - `EvalF32Cosine(ctx, a, b) (float32, error)`
  - `EvalF32L2(ctx, a, b) (float32, error)`
  - `Pool() *InstancePool`, `Handles() BatchHandles`, `Close()`, `Drain(ctx) error`.

### Errors & Trap Semantics

Runtime traps and context cancellations return `*TrapError` (`Code TrapCode`, `ExitCode uint32`, `Message string`, `Cause error`). `TrapError.Is` matches the corresponding sentinel error for `errors.Is`:

| Sentinel | Trigger |
| --- | --- |
| `ErrUnreachable` | `unreachable` instruction |
| `ErrCanceled` | Context canceled or deadline exceeded |
| `ErrOutOfBoundsMemory` | Out-of-bounds linear memory read/write |
| `ErrIntegerDivideByZero` | Integer division or remainder by zero |
| `ErrIntegerOverflow` | Signed integer overflow trap |
| `ErrInvalidConversionToInt` | Invalid float-to-int conversion trap |
| `ErrCallStackOverflow` | Guest call stack exhausted |
| `ErrIndirectCall` | Indirect table call trap |
| `ErrProcExit` | WASI `proc_exit(code)` |
| `ErrMemoryLimitExceeded` | Module min memory or `memory.grow` exceeds `MaxMemoryPages` |
| `ErrModuleClosed`, `ErrInstanceClosed`, `ErrInstancePoisoned`, `ErrPoolClosed` | Lifecycle / quarantine violations |
| `ErrExportNotFound`, `ErrSignatureMismatch` | Missing export or unexpected arity |
| `ErrInvalidBatchLayout`, `ErrOutputBufferTooSmall`, `ErrScratchUnavailable`, `ErrGuestBatchFailure` | Columnar batch ABI validation or guest return errors |

### `-tags nowasm` Build

Building with `-tags nowasm` swaps in `registry_nowasm.go`, omitting `wazero` completely. All public constants, sentinels, `Config`, `PoolConfig`, `FuncHandle`, `BatchHandles`, `Module`, `Instance`, `InstancePool`, and `BatchRunner` symbols remain defined so downstream code compiles without build tags. `Compile`, `NewInstancePool`, `NewBatchRunner`, and execution methods return `ErrDisabled`.

## Adapter Submodule: `github.com/thesyncim/vibedb-wasm/vibedbdriver`

Importing `_ "github.com/thesyncim/vibedb-wasm/vibedbdriver"` calls `Register()` in `init()`, enabling `CREATE FUNCTION ... LANGUAGE wasm` in VibeDB SQL immediately.

| Export | Signature | Description |
| --- | --- | --- |
| `Runtime` | `type Runtime struct{}` | Adapter implementing `driver.WASMRuntime` |
| `NewRuntime` | `func NewRuntime() *Runtime` | Returns the zero-size singleton `*Runtime` (0 allocs) |
| `Register` | `func Register()` | Installs `NewRuntime()` via `driver.RegisterWASMRuntime` |
| `DescribeWASM` | `func DescribeWASM(ctx, wasmBytes) (ExtensionInfo, []OpInfo, error)` | Inspects a `VDBX` manifest without modifying `db` |
| `RegisterSQL` | `func RegisterSQL(db, wasmBytes, specs...) error` | Base64-encodes and registers `CREATE OR REPLACE FUNCTION` bindings cleanly |

`vibedbdriver` compiles cleanly both with and without `-tags nowasm`.
