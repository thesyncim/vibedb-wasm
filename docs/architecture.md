# Architecture

`vibedb-wasm` provides a sandboxed, zero-cgo WebAssembly 2.0 execution engine backed by [`wazero`](https://github.com/tetratelabs/wazero). The root module has no dependency on `github.com/thesyncim/vibedb`; database integration lives in the nested [`vibedbdriver`](../vibedbdriver/README.md) submodule.

## Compilation & Sandbox Model

`Compile` configures a fresh `wazero.Runtime` with:

- **Core features:** `api.CoreFeaturesV2` (includes 128-bit `v128` SIMD).
- **Execution backend:** native machine-code JIT on supported `amd64`/`arm64` targets; portable interpreter fallback on unsupported targets or when `Config.ForceInterpreter` is `true`.
- **Linear memory ceiling:** `WithMemoryLimitPages(cfg.MaxMemoryPages)` enforces a hard page cap (`64 KiB` per page, default `64` pages / `4 MiB`, hard ceiling `16384` pages / `1 GiB`). Modules whose exported memory declares `Min() > MaxMemoryPages` fail fast at compile time with `ErrMemoryLimitExceeded`.
- **Cancellation:** `WithCloseOnContextDone(cfg.EnableCancellation)` inserts loop-check preemption when enabled. It defaults to `false` so trusted UDF loops execute at full JIT speed without preemption overhead; enable it for untrusted guest code requiring mid-loop deadline termination.
- **Debug info:** disabled (`WithDebugInfoEnabled(false)`).
- **Export dispatch table:** all exported functions are sorted and mapped to O(1) `FuncHandle` slots (`slot`, `numParams`, `numResult`, `valid`). If a WASI reactor `_initialize() -> ()` export exists, `NewInstance` invokes it once after attaching per-instance WASI state.

## Sandboxed `wasi_snapshot_preview1`

Unless `Config.DisableWASI` is `true`, `Compile` registers a minimal, zero-filesystem-escape `wasi_snapshot_preview1` host module (`wasi.go`). Each `Instance` receives an isolated `wasiInstanceState` stored in an atomic copy-on-write snapshot map (`atomic.Pointer[map[api.Module]*wasiInstanceState]`) for lock-free lookups.

| WASI Import | Behavior |
| --- | --- |
| `fd_write` | Accepts only `fd 1` (stdout) and `fd 2` (stderr); appends into a bounded per-instance `logBuf` capped at `Config.MaxLogBytes` (default `4096`); returns `EBADF` for other descriptors. |
| `fd_read` | Accepts only `fd 0`, writes `nread = 0`, returns `ESUCCESS`. |
| `fd_seek` | Returns `ESPIPE` for `fd 0..2`, `EBADF` otherwise. |
| `fd_fdstat_get` | Reports `character_device` for `fd 0..2`, `EBADF` otherwise. |
| `fd_fdstat_set_flags`, `poll_oneoff` | Return `ENOSYS`. |
| `fd_close`, `fd_prestat_get`, `fd_prestat_dir_name` | Return `EBADF` (no host filesystem preopens exist). |
| `clock_time_get` | Supports `realtime` and `monotonic` clocks, or delegates to `Config.ClockNowNanos` when provided. |
| `clock_res_get` | Reports `1000` ns for `realtime` and `monotonic`. |
| `random_get` | Uses `crypto/rand`, or a deterministic zero-alloc SplitMix64 PRNG when `Config.DeterministicSeed != 0`. |
| `environ_sizes_get`, `args_sizes_get` | Report zero entries (`0, 0`). |
| `environ_get`, `args_get`, `sched_yield` | Return `ESUCCESS`. |
| `proc_exit` | Closes the instance with the guest exit code. |

Pure-computation guests that emit no imports (such as `examples/pii-guard`) can be compiled with `DisableWASI: true` and `DisableHostSIMD: true`.

## Lock-Free `InstancePool` & Trap Quarantine

WebAssembly `Instance` objects are single-threaded and own their linear memory. `InstancePool` (`pool.go`) multiplexes concurrent callers safely across a bounded slice of cache-line-padded `atomic.Pointer[Instance]` slots (`poolSlot` with `cpu.CacheLinePad`):

- **Warm path (`Acquire` / `Release`):** uses a per-M `math/rand/v2` start hint (`poolSlotHint`, zero `unsafe`, zero locks) and atomic `CompareAndSwap` with zero mutex acquisitions and zero heap allocations.
- **Cold path:** acquires `mu`, allocates up to `MaxInstances` (default `16`), or waits on a `sync.Cond` with context cancellation support (`context.AfterFunc`).
- **Prewarming:** `PoolConfig.Prewarm` eagerly instantiates instances during pool construction. `NewBatchRunner` defaults `Prewarm` to `1` and eagerly runs `ensureBatchScratch` on every prewarmed instance so even the first batch call allocates `0 B/op`.
- **Trap quarantine:** any trap or context cancellation returned by `CallWithStack` marks `inst.poisoned = true`. When returned to `Release`, poisoned instances are immediately closed and evicted (`stats.Quarantines++`), freeing linear memory and their pool slot so subsequent callers receive a fresh sandbox.
- **Double-release & foreign-instance safety:** `inst.inPool.CompareAndSwap(false, true)` catches double releases (`stats.DoubleReleases++`), and instances belonging to another pool are ignored.
- **Teardown:** `Close` immediately closes idle instances and unblocks waiters with `ErrPoolClosed`; checked-out instances close on `Release`. `Drain(ctx)` closes the pool and blocks until all live instances finish destroying or `ctx` expires.

## Columnar Batch ABI

`BatchRunner` (`batch_abi.go`) transfers columns directly through a guest-owned static scratch buffer in WASM linear memory using `api.Memory.Read`, avoiding per-call heap allocations.

### Required Scratch Exports

| Export | Signature | Purpose |
| --- | --- | --- |
| `vibedb_scratch_ptr` | `() -> i32` | Base byte offset of the static scratch arena in linear memory |
| `vibedb_scratch_cap` | `() -> i32` | Capacity of the scratch arena in bytes |
| `vibedb_set_scratch_base` *(optional)* | `(i32) -> ()` | Called once per instance with `scratchPtr` if exported |

### Optional Kernel Exports (All 8 Supported Kernels)

| Export | Signature | Layout & Chunking |
| --- | --- | --- |
| `vibedb_eval_i64_batch` | `(inPtr, count, outPtr) -> i32` | `inPtr` and `outPtr` are 16-byte-aligned little-endian `i64` arrays split into equal halves of scratch (chunk size rounded down to a multiple of 2 elements). Returns `count` on success. |
| `vibedb_eval_f64_batch` | `(inPtr, count, outPtr) -> i32` | Same 2-way 16-byte-aligned layout as `i64` for IEEE-754 `f64`. |
| `vibedb_eval_f32_batch` | `(inPtr, count, outPtr) -> i32` | Same 2-way 16-byte-aligned layout for IEEE-754 `f32` (chunk size rounded down to a multiple of 4 elements for `f32x4` SIMD). |
| `vibedb_eval_i64_binary_batch` | `(aPtr, bPtr, count, outPtr) -> i32` | Three 16-byte-aligned `i64` slices (`a`, `b`, `out`) dividing scratch into thirds (chunk size rounded down to a multiple of 2 elements). |
| `vibedb_eval_bytes_batch` | `(inDataPtr, inOffsetsPtr, count, outDataPtr, outOffsetsPtr, outCap) -> i32` | Arrow-style packed variable-length bytes: `inData` (4-byte aligned), `inOffsets` (`count+1` monotonic `u32` offsets normalized relative to `inOffsets[0]`), `outOffsets` (`count+1` `u32`), `outData` (`outCap` bytes). Returns total output byte length `>= 0`, `-2` for `ErrOutputBufferTooSmall`, or `< 0` for `ErrGuestBatchFailure`. |
| `vibedb_eval_f32_dot` | `(aPtr, bPtr, count) -> f32` | Two 16-byte-aligned `f32` vectors in scratch; returns dot product. |
| `vibedb_eval_f32_cosine` | `(aPtr, bPtr, count) -> f32` | Two 16-byte-aligned `f32` vectors in scratch; returns cosine similarity. |
| `vibedb_eval_f32_l2` | `(aPtr, bPtr, count) -> f32` | Two 16-byte-aligned `f32` vectors in scratch; returns squared L2 distance. |

## Host Capabilities (`HostCap`) & SIMD Intrinsics (`vibedb` Module)

Unless both `Config.DisableHostSIMD` is `true` and `Config.HostCaps` is empty, `Compile` registers a host module named `"vibedb"` (`host_simd.go`, `host_caps.go`) exporting:

- `vibedb_simd_dot_f32(aPtr, bPtr, count) -> f32`
- `vibedb_simd_cosine_f32(aPtr, bPtr, count) -> f32`
- `vibedb_simd_l2_f32(aPtr, bPtr, count) -> f32`
- `vibedb_host_call(namePtr, nameLen, reqPtr, reqLen, respPtr, respCap) -> i32` (when `Config.HostCaps` is non-empty)

See [Extension ABI v1 (`VDBX`) Specification](abi.md) for the self-describing multi-operation manifest, 16-byte-aligned batch frames, TVF `RowMap`, parallel aggregate protocol, and structured UTF-8 errors.

Each intrinsic reads guest memory directly via `mod.Memory().Read` and writes NaN if pointer bounds overflow. Architecture dispatch uses Go 1.27 `simd/archsimd` build tags:

- **`host_simd_amd64.go`** (`go1.27 && !go1.28 && goexperiment.simd && amd64`): 256-bit AVX2 (+FMA when available), 4× unrolled (32 `float32` / 128 bytes per loop iteration).
- **`host_simd_arm64.go`** (`go1.27 && !go1.28 && goexperiment.simd && arm64`): NEON, 4× unrolled (16 `float32` / 64 bytes per loop iteration).
- **`host_simd_generic.go`** (all other builds, including `-tags nowasm` excluded): pure Go scalar fallback (`dotF32BytesScalar`, `cosineF32BytesScalar`, `l2F32BytesScalar`).

The same `archsimd` dispatch also accelerates `packI64ToLE`/`unpackLEToI64`, `packF64ToLE`/`unpackLEToF64`, and `packF32ToLE`/`unpackLEToF32`.

## `vibedbdriver` Adapter Seam

`github.com/thesyncim/vibedb-wasm/vibedbdriver` is a nested Go module that bridges `vibedb-wasm` to `github.com/thesyncim/vibedb/sql/driver` without adding any dependency to the root module:

```text
Application
  └─ import _ "github.com/thesyncim/vibedb-wasm/vibedbdriver"
       └─ init() -> Register() -> driver.RegisterWASMRuntime(NewRuntime())
            ├─ *Runtime             implements driver.WASMRuntime
            ├─ *moduleAdapter       implements driver.WASMExtensionModule (+ driver.WASMModule)
            ├─ *opRunnerAdapter     implements driver.WASMOpBatchRunner (+ driver.WASMOpRunner)
            ├─ *batchRunnerAdapter  implements driver.WASMBatchRunner (all 8 classic kernels)
            └─ *scalarRunnerAdapter implements driver.WASMScalarRunner (CallI64/F64/I32/WithStack)
```

`Compile` resolves `mod.ResolveBatchHandles()` once and, for self-describing `VDBX` Extension ABI v1 modules, reads the manifest once so both `HasBatchExport` and `HasExtensionOp`/`ExtensionOp` are lock-free lookups. `RegisterExtension(db, wasmBytes)` registers all scalar ops declared by a `VDBX` module in a single call. Every extension, batch, and scalar runner delegates directly to `*wasmext.Op`, `*wasmext.BatchRunner`, or a pooled `*wasmext.Instance`, keeping warm execution at `0 B/op, 0 allocs/op`.
