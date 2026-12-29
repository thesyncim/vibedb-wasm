# event-router

Single-module, zero-`unsafe` TinyGo WebAssembly extension (`event_router.wasm`) showcasing every advanced capability of VibeDB Extension ABI v1 (`VDBX`):

| Operation | Kind | Signature | Demonstrates |
| --- | --- | --- | --- |
| `enrich_event` | `scalar` | `(payload JSON, env TEXT) -> JSON` | Multi-arg mixed types, constant broadcast (`env`), structured UTF-8 errors on malformed JSON |
| `authorize_tenant` | `scalar` | `(api_key TEXT, action TEXT) -> BOOLEAN` | Safe `guest.HostCall` into `wasmext.StaticKV("tenant_policy", ...)` with zero `unsafe` |
| `explode_tags` | `table` | `(payload JSON) -> TABLE(tag TEXT, weight DOUBLE)` | Table-valued function emitting `0..K` rows per input with `RowMap` |
| `sla_compliance_pct` | `aggregate` | `(latency_ms BIGINT, budget_ms BIGINT) -> DOUBLE` | Mergeable parallel aggregate (`Init` / `Step` / `Merge` / `Finalize`) |

## Build & Test

```sh
./build.sh
go test -race -count=1 ./...
go test -bench=. -benchmem ./...
```
