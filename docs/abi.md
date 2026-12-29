# Extension ABI v1 (`VDBX`) Specification

This specification defines the binary contract between `github.com/thesyncim/vibedb-wasm` and any guest language (TinyGo, Rust, C, Zig, WAT).

## Required & Optional Exports

| Export | Signature | Required | Purpose |
| --- | --- | --- | --- |
| `vibedb_scratch_ptr` | `() -> i32` | Yes | Linear-memory base address of the guest arena |
| `vibedb_scratch_cap` | `() -> i32` | Yes | Usable batch frame arena size in bytes (excluding any reserved `HostCall` region) |
| `vibedb_set_scratch_base` | `(base i32) -> ()` | Recommended | Host notifies guest of arena base address on init |
| `vibedb_manifest` | `(outPtr i32, outCap i32) -> i32` | Yes | Writes `VDBX` manifest; returns byte length or negative error |
| `vibedb_invoke` | `(opID i32, inPtr i32, inLen i32, outPtr i32, outCap i32) -> i32` | Yes | Invokes scalar or table-valued op `opID` |
| `vibedb_agg` | `(opID i32, action i32, statePtr i32, stateLen i32, inPtr i32, inLen i32, outPtr i32, outCap i32) -> i32` | For aggregates | `action`: `0=Init`, `1=Step`, `2=Merge`, `3=Finalize` |

## Optional Host Imports (Module `"vibedb"`)

| Import | Signature | Purpose |
| --- | --- | --- |
| `vibedb_simd_dot_f32` | `(aPtr i32, bPtr i32, count i32) -> f32` | Host NEON/AVX2 dot product |
| `vibedb_simd_cosine_f32` | `(aPtr i32, bPtr i32, count i32) -> f32` | Host NEON/AVX2 cosine similarity |
| `vibedb_simd_l2_f32` | `(aPtr i32, bPtr i32, count i32) -> f32` | Host NEON/AVX2 squared L2 distance |
| `vibedb_host_call` | `(namePtr i32, nameLen i32, reqPtr i32, reqLen i32, respPtr i32, respCap i32) -> i32` | Safe host capability dispatch |

## Status & Structured Error Convention

Any negative return value indicates failure:

| Code | Name | Meaning |
| --- | --- | --- |
| `-1` | `GuestErrInvalidArg` | Bad pointer, length, op ID, or frame format |
| `-2` | `GuestErrOutputTooSmall` | Output buffer insufficient (`ErrOutputBufferTooSmall`) |
| `-3` | `GuestErrFault` | Domain error; message stored in `outPtr` |

For `-1` and `-3`, when `outCap >= 4`, the callee writes `[uint32 LE msgLen][UTF-8 bytes]` at `outPtr`. The host decodes it into `*wasmext.GuestError`.

## Column Types (`ColType`)

| Value | Name | SQL Type | Encoding |
| --- | --- | --- | --- |
| `1` | `i64` | `BIGINT` | `elemCount * 8` B LE |
| `2` | `f64` | `DOUBLE` | `elemCount * 8` B LE |
| `3` | `f32` | `REAL` | `elemCount * 4` B LE |
| `4` | `bool` | `BOOLEAN` | `elemCount` B (`0` or `1`) |
| `5` | `text` | `TEXT` | `(elemCount+1)*4` B offsets + UTF-8 bytes |
| `6` | `bytes` | `BYTEA` | `(elemCount+1)*4` B offsets + raw bytes |
| `7` | `json` | `JSONB` | `(elemCount+1)*4` B offsets + UTF-8 JSON |
| `8` | `vec_f32` | `VECTOR` | `(elemCount+1)*4` B element offsets + 16 B pad + `totalFloats*4` B LE |

## Manifest Layout (`vibedb_manifest`)

All multi-byte integers are little-endian. Strings are `uint16 len` followed by `len` UTF-8 bytes.

```
[0:4]   "VDBX"
[4:6]   uint16 version = 1
[6:8]   uint16 opCount
[8:12]  uint32 reserved = 0
str     extension.Name
str     extension.Version
str     extension.Doc
for i in 0..opCount-1:
  uint16 op.ID (must equal i)
  uint8  op.Kind (1=scalar, 2=aggregate, 3=table)
  uint8  op.Flags (bit0=strict, bit1=deterministic, bit2=volatile)
  uint32 op.StateBytes (aggregate only)
  str    op.Name
  str    op.Doc
  uint8  paramCount (0..8)
    for j in 0..paramCount-1:  uint8 Type, str Name
  uint8  resultCount (0..8)
    for j in 0..resultCount-1: uint8 Type, str Name
```

## Batch Frame Layout (`vibedb_invoke` & `vibedb_agg`)

Frames begin at a 16-byte-aligned address.

```
[0:4]  uint32 rowCount
[4:6]  uint16 colCount
[6:8]  uint16 flags (output only: bit0 = OutFlagHasRowMap)
```

If `OutFlagHasRowMap` is set, `rowCount * 4` bytes of `uint32` input row indices immediately follow byte 8.

Each column starts at an 8-byte-aligned offset:

```
[0]    uint8  ColType
[1]    uint8  colFlags (bit0 = HasNulls, bit1 = Broadcast)
[2:4]  uint16 reserved = 0
[4:8]  uint32 dataCount
```

- If `Broadcast` is set, `elemCount = 1`; otherwise `elemCount = rowCount`.
- If `HasNulls` is set, `(elemCount + 7) / 8` bytes follow (bit `r` = `1` means row `r` IS NULL).
- Cursor is padded to a **16-byte boundary** relative to frame start before payload bytes.
- For `vec_f32`, cursor is padded to a **16-byte boundary** again between the offset array and the float32 elements so host AVX2/NEON loads stay aligned.

## Classic VibeDB SQL Compatibility

To also bind directly to VibeDB SQL's current `vibedb_eval_*` symbols inside the same `.wasm`, export one-line wrappers delegating to `guest.RunClassicI64`, `guest.RunClassicF64`, `guest.RunClassicF32`, `guest.RunClassicI64Binary`, `guest.RunClassicBytes`, or `guest.RunClassicF32{Dot,Cosine,L2}` — still with **zero `"unsafe"`**.
