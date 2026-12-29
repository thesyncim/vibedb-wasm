# Operations Cookbook

One `.wasm` module using `github.com/thesyncim/vibedb-wasm/guest` can export any combination of the **7 operation archetypes** plus safe **Host Capabilities** — with **zero `"unsafe"`** in either host or guest code and **`0 B/op, 0 allocs/op`** on warm columnar batch paths.

## At a Glance

| # | Archetype | Guest Registrar | Host Fast Method | Example |
| --- | --- | --- | --- | --- |
| 1 | Numeric scalar & vectorized batch | `guest.I64`, `guest.F64`, `guest.F32`, `guest.I64Binary`, `guest.F64Binary` | `op.EvalI64`, `op.EvalF64`, `op.EvalF32`, `op.EvalI64Binary`, `op.EvalF64Binary` | `examples/fraud-pricing` |
| 2 | Text / Bytes / JSON transform | `guest.Text`, `guest.Bytes`, `guest.JSON` | `op.EvalBytes` | `examples/pii-guard` |
| 3 | Text / Bytes → Typed predicate / metric | `guest.TextToBool`, `guest.TextToI64`, `guest.TextToF64` | `op.EvalBytesToBool`, `op.EvalBytesToI64`, `op.EvalBytesToF64` | `examples/pii-guard` (`luhn_valid`) |
| 4 | Multi-arg mixed types (0–8 params, NULLs, broadcast, UTF-8 errors) | `guest.Func` | `op.Call`, `op.EvalBatch` | `examples/event-router` (`enrich_event`) |
| 5 | Zero-copy hardware SIMD vector ops | `guest.VecPairF32` + `guest.SimdDotF32` / `SimdCosineF32` / `SimdL2F32` | `op.EvalVecPairF32`, `op.Call` | `examples/smart-ranker` |
| 6 | Stateful mergeable parallel aggregates | `guest.Aggregate` (`Init` / `Step` / `Merge` / `Finalize`) | `op.NewAggregate` → `Step` / `Merge` / `Finalize` | `examples/fraud-pricing`, `examples/event-router` |
| 7 | Table-valued / set-returning functions (TVFs) | `guest.TableFunc` | `op.EvalBatch` (populates `out.RowMap`) | `examples/pii-guard`, `examples/event-router` |
| + | Safe Host Capabilities (`HostCap`) | `guest.HostCall(name, req, dst)` | `wasmext.Config.HostCaps` / `wasmext.StaticKV` | `examples/event-router` (`authorize_tenant`) |

---

## 1. Numeric Vectorized UDF

**Guest (`guest/main.go`):**
```go
guest.Extension("pricing", "1.0.0", "Tiered fee calculator")
guest.I64("tiered_fee_cents", "Fee in cents", func(amount int64) int64 {
    if amount <= 0 {
        return 0
    }
    return 30 + (amount*290)/10000
})
```

**Host (Go):**
```go
ext, _ := wasmext.LoadExtension(ctx, wasmBytes, wasmext.Config{DisableWASI: true}, wasmext.PoolConfig{Prewarm: 2})
op, _ := ext.Op("tiered_fee_cents")
_ = op.EvalI64(ctx, amounts, fees) // 0 B/op, 0 allocs/op, auto-chunked
```

## 2. Text / Bytes / JSON Transform (Multiple per `.wasm`!)

Write straight into `*guest.BytesWriter` — no scratch arrays, no pointer arithmetic, no heap allocation:

```go
guest.Text("extract_domain", "Lowercase email domain", func(in []byte, out *guest.BytesWriter) error {
    var tmp [256]byte
    n := extractDomain(in, tmp[:])
    return out.Write(tmp[:n])
})
```

You can register as many `guest.Text`, `guest.Bytes`, and `guest.JSON` ops as you want inside the **same** `.wasm` module.

## 3. Typed Predicates & Metrics (`BOOLEAN` / `BIGINT` / `DOUBLE`)

No more returning ASCII `'1'`/`'0'` with `RETURNS TEXT`:

```go
guest.TextToBool("luhn_valid", "True if text contains a Luhn-valid card", containsValidCard)
```

Host call:
```go
dst := make([]bool, len(rows))
_ = luhnOp.EvalBytesToBool(ctx, inData, inOffsets, dst)
```

## 4. Multi-Arg Mixed Types, Broadcast Constants & Structured Errors

```go
guest.Func("enrich_event", guest.Signature{
    Doc: "Annotate JSON event with env tier and SLA budget",
    Params: []guest.ParamSpec{
        {Name: "payload", Type: guest.ColJSON},
        {Name: "env", Type: guest.ColText},
    },
    Result: guest.ParamSpec{Name: "enriched", Type: guest.ColJSON},
}, func(c *guest.Call) error {
    if len(c.ArgBytes(0)) < 2 || c.ArgBytes(0)[0] != '{' {
        return guest.Err("invalid JSON event: expected object {...}")
    }
    // ... write JSON directly via c.ReturnWriter()
    return nil
})
```

Broadcast a constant `env` across an entire column without duplicating bytes:
```go
var in, out wasmext.Batch
in.AddJSON(payloadBytes, payloadOffsets)
in.AddConstText("prod") // 1 value broadcast to all rows
err := enrichOp.EvalBatch(ctx, &in, &out)
```

When a guest returns `guest.Err("...")`, the host returns `*wasmext.GuestError{Code, Op, Message}` preserving the full UTF-8 message cleanly without trapping or poisoning the pooled instance.

## 5. Zero-Copy Hardware SIMD Vector Ops

```go
guest.VecPairF32("cosine_sim", "Host NEON/AVX2 cosine similarity", guest.SimdCosineF32)
```

`guest.F32Vec` passes the 16-byte-aligned linear-memory offset straight to the host's `simd/archsimd` kernel (`NEON` on arm64, `AVX2+FMA` on amd64) with zero copies and zero `unsafe`.

## 6. Stateful Parallel Aggregates

State lives in a caller-owned `[]byte` inside `*wasmext.AggregateHandle`. Instances remain completely stateless and pooled, and partial states can be serialized across shards or merged in any order:

```go
guest.Aggregate("weighted_risk_avg", guest.AggSignature{
    Doc:        "Amount-weighted average risk score (bps)",
    Params:     []guest.ParamSpec{{Name: "risk_bps", Type: guest.ColI64}, {Name: "amount_cents", Type: guest.ColI64}},
    Result:     guest.ParamSpec{Name: "avg_bps", Type: guest.ColF64},
    StateBytes: 16,
}, guest.AggHandlers{
    Init:     func(s []byte) { /* zero state */ },
    Step:     func(s []byte, r *guest.Row) error { /* fold row */ return nil },
    Merge:    func(dst, src []byte) error { /* combine shard states */ return nil },
    Finalize: func(s []byte, out *guest.Call) error { /* write scalar result */ return nil },
})
```

## 7. Table-Valued Functions (TVFs)

Emit `0..K` multi-column rows per input row; the dispatcher automatically builds `out.RowMap` mapping every emitted output row back to its input row index:

```go
guest.TableFunc("explode_tags", guest.TableSignature{
    Doc:     "Expand JSON tags array into (tag, weight) rows",
    Params:  []guest.ParamSpec{{Name: "payload", Type: guest.ColJSON}},
    Results: []guest.ParamSpec{{Name: "tag", Type: guest.ColText}, {Name: "weight", Type: guest.ColF64}},
}, func(r *guest.Row, emit *guest.TableEmitter) error {
    // Call emit.BeginRow(), emit.SetBytes(0, tag), emit.SetF64(1, weight)
    return nil
})
```

## Host Capabilities (`HostCap`)

Expose sandboxed, zero-`unsafe` Go callbacks to guest code without raw `wazero` stack manipulation:

```go
ext, err := wasmext.LoadExtension(ctx, wasmBytes, wasmext.Config{
    DisableWASI: true,
    HostCaps: []wasmext.HostCap{
        wasmext.StaticKV("tenant_policy", map[string]string{
            "key_admin":  "admin",
            "key_ingest": "read,ingest",
        }),
    },
}, wasmext.PoolConfig{Prewarm: 2})
```

Inside the guest, `guest.HostCall` uses a dedicated top 16 KiB arena region so calling back into the host inside a batch loop never disturbs active input or output frames:

```go
var resp [128]byte
n, err := guest.HostCall("tenant_policy", apiKey, resp[:])
```
