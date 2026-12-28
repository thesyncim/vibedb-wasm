# Authoring TinyGo Extensions

This guide captures the build, ABI, and SQL conventions verified across the three checked-in extensions (`examples/fraud-pricing`, `examples/smart-ranker`, and `examples/pii-guard`).

## 1. Go Version & Guest `go.mod`

TinyGo `0.41.1` supports Go language versions `1.19` through `1.26` and rejects modules declaring `go 1.27`.

Keep host applications on `go 1.27` and place guest source in a subdirectory (`guest/`) with its own dependency-free `go.mod`:

```go
module my-extension-guest

go 1.26
```

If compiling with an ambient Go `1.27` toolchain and your guest uses packages sensitive to the ambient `go` binary, select a Go `1.26` toolchain (`GOROOT`/`GOTOOLCHAIN=go1.26.0`), as demonstrated in [`examples/smart-ranker/build.sh`](../examples/smart-ranker/build.sh).

## 2. Recommended TinyGo Flags

For pure computation UDFs (no goroutines, no WASI filesystem/clock/random needs), compile freestanding WebAssembly:

```sh
tinygo build \
  -target=wasm-unknown \
  -opt=2 \
  -no-debug \
  -gc=leaking \
  -scheduler=none \
  -panic=trap \
  -o my_udf.wasm .
```

Key flags:

- **`-target=wasm-unknown`**: omits WASI runtime imports and shrinks trivial modules from ~15–20 KiB (`wasip1`) down to **~1.8–2.5 KiB** (`examples/fraud-pricing`: `2,408 B`, `examples/pii-guard/wasm/luhn_valid.wasm`: `1,798 B`).
- **`-target=wasi`** (without `-buildmode=c-shared`): use when linking against `wasi` libc/math functions (as in `examples/smart-ranker`). Avoid `-target=wasip1 -buildmode=c-shared -scheduler=none`, which fails in TinyGo `0.41.1` with `attempted to start a goroutine without a scheduler`.
- **`-gc=leaking -scheduler=none`**: removes GC pause overhead and cooperative scheduler state for stateless UDFs. Never allocate on the guest heap inside hot loops.
- **`-panic=trap`**: converts Go panics into deterministic WASM traps quarantined by `InstancePool` rather than printing via WASI.

### Handling Missing `wasm-opt`

TinyGo `-opt=2` invokes `wasm-opt` (from Binaryen). If `wasm-opt` is not on `PATH`:

1. Set `WASMOPT` explicitly (on macOS with Homebrew Dart, `wasm-opt` ships at `/opt/homebrew/Cellar/dart/*/libexec/bin/utils/wasm-opt`).
2. Or fall back to `-opt=1` (as in [`examples/pii-guard/guest/build.sh`](../examples/pii-guard/guest/build.sh)).
3. Or pass `-work` and extract the `wasm-ld --lto-O2 --strip-debug` output directly (as in [`examples/smart-ranker/build.sh`](../examples/smart-ranker/build.sh)).

## 3. Static Scratch Arena Exports

All columnar batch kernels read and write through a static linear-memory scratch buffer (aligned to 16 bytes for `f32x4` / `i64x2` SIMD and host AVX2/NEON):

```go
var scratch [64 * 1024]byte // 1 WASM page (64 KiB)

//export vibedb_scratch_ptr
func vibedb_scratch_ptr() uint32 {
	return uint32(uintptr(unsafe.Pointer(&scratch[0])))
}

//export vibedb_scratch_cap
func vibedb_scratch_cap() uint32 {
	return uint32(len(scratch))
}
```

Choose a scratch size that stays comfortably below `DefaultMaxMemoryPages` (`64` pages = `4 MiB`). Always validate `(ptr, byteLen)` against `[scratchPtr, scratchPtr+scratchCap]` using 64-bit arithmetic before constructing `unsafe.Slice`, returning `-1` (`GuestErrInvalidArg`) on invalid arguments instead of trapping.

## 4. Choosing Numeric vs. `bytes` Batch ABI

- **Numeric batch (`i64`, `f64`, `f32`, `i64_binary`)**: VibeDB's `sql/driver` automatically uses a batch-backed export for **both** vectorized column scans and 1-row scalar SQL calls. Prefer exporting `vibedb_eval_i64_batch` / `vibedb_eval_i64_binary_batch` / `vibedb_eval_f64_batch` / `vibedb_eval_f32_batch` over direct scalar exports whenever scanning tables.
- **Packed `bytes` batch (`vibedb_eval_bytes_batch`)**: required for `TEXT` and `BYTEA` columns (direct scalar exports accept numeric/bool types only).
  - Return `outLen >= 0` on success, `-2` (`GuestErrOutputTooSmall`) when output exceeds `outCap`, and `-1` (`GuestErrInvalidArg`) on malformed inputs/offsets.
  - **Use `RETURNS TEXT` for `bytes` kernels:** VibeDB emits `TypeString` cells for `vibedb_eval_bytes_batch` projections. Returning ASCII `'1'`/`'0'` with `RETURNS TEXT` (as in `luhn_valid`) keeps vectorized projections and scalar `WHERE` predicates consistent.
- **Host SIMD vector kernels (`f32_dot`, `f32_cosine`, `f32_l2`)**: import `vibedb_simd_*_f32` from module `"vibedb"` inside the guest to execute NEON/AVX2 directly over guest linear memory with zero copies.

## 5. One Export Symbol per SQL Function

Because VibeDB binds each SQL function to a single `SYMBOL` export (and there is one `vibedb_eval_bytes_batch` name per module), package distinct `bytes` functions as separate small `.wasm` files (see `examples/pii-guard/wasm/`). By contrast, a single module can expose multiple distinct scalar exports alongside one batch export per ABI kind (see `examples/fraud-pricing` and `examples/smart-ranker`).

## 6. Zero-Downtime Policy Hot-Swap

Use `CREATE OR REPLACE FUNCTION` to swap compiled WebAssembly modules live without restarting VibeDB or dropping tables:

```sql
CREATE OR REPLACE FUNCTION risk_score_bps(amount_cents BIGINT, velocity_24h BIGINT)
RETURNS BIGINT LANGUAGE wasm AS '<base64-v2>' SYMBOL 'vibedb_eval_i64_binary_batch';
```

See [`examples/fraud-pricing/main.go`](../examples/fraud-pricing/main.go) for a complete end-to-end v1 → v2 hot-swap demonstrating live decision and fee deltas.

## 7. Host Wiring & Embedding

Check compiled `.wasm` files into the example/app repository and embed them with `//go:embed` so downstream users do not need TinyGo installed. Enable SQL execution with one blank import:

```go
import _ "github.com/thesyncim/vibedb-wasm/vibedbdriver"
```
