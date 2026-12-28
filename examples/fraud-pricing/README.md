# Fraud Risk & Dynamic Pricing Engine

Real TinyGo WebAssembly smart extension running inside VibeDB via the one-line [`vibedbdriver`](../../vibedbdriver) plug-in:

```go
import _ "github.com/thesyncim/vibedb-wasm/vibedbdriver"
```

## Exported Guest Functions

| Function | Signature | ABI | Purpose |
|---|---|---|---|
| `risk_score_bps` | `(amount_cents BIGINT, velocity_24h BIGINT) -> BIGINT` | scalar + `vibedb_eval_i64_binary_batch` | Deterministic fraud score in basis points (`0..10000`) using integer `log2` amount tiers, velocity spike penalties, and overflow-safe clamping |
| `tiered_fee_cents` | `(amount_cents BIGINT) -> BIGINT` | scalar + `vibedb_eval_i64_batch` | Progressive interchange schedule + fixed fee + hard cap (returns `0` for `<= 0` amounts, overflow-safe on huge values) |
| `ewma_anomaly_score` | `(value DOUBLE, mean DOUBLE, stddev DOUBLE) -> DOUBLE` | direct scalar | Clamped z-score (`[-10, 10]`) with safe `stddev <= 0` and non-finite input handling |
| `amount_anomaly_z` | `(amount_dollars DOUBLE) -> DOUBLE` | `vibedb_eval_f64_batch` | Unary columnar batch z-score against policy baseline |

## Policy Hot-Swap (v1 -> v2)

`build.sh` compiles two TinyGo WASI reactor modules from the same guest source:

- `fraud_pricing_v1.wasm` — standard risk & interchange schedule
- `fraud_pricing_v2.wasm` — tightened peak-traffic risk controls & revised fee cap (`-tags v2`)

`main.go` loads realistic payment rows, runs SQL risk triage (`APPROVE` / `REVIEW` / `BLOCK`) and fee revenue aggregation under v1, swaps to v2 live with `CREATE OR REPLACE FUNCTION`, and prints the exact decision and revenue delta.

## Build, Run & Test

```sh
./build.sh
go vet ./...
GOEXPERIMENT=simd go test -race -v -count=1 ./...
GOEXPERIMENT=simd go test -bench=. -benchmem -run=^$ ./...
GOEXPERIMENT=simd go run .
```
