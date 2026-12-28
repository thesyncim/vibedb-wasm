# pii-guard

Sandboxed PII redactor, Luhn card validator, and email domain extractor built as three TinyGo WebAssembly modules running end-to-end inside VibeDB SQL via `CREATE FUNCTION ... LANGUAGE wasm`.

All guest logic is pure ASCII byte scanning (`guest/piiguard`) with no `regexp` package, no heap allocations on warm calls, and zero WASI or host imports (`-target=wasm-unknown`).

## Compiled Modules

| Module | SQL Signature | Binary Size | Purpose |
| --- | --- | ---: | --- |
| `wasm/redact_pii.wasm` | `redact_pii(s TEXT) RETURNS TEXT` | 7,303 B | Redacts emails, Luhn-valid cards, US SSNs, `Bearer <token>`, and `sk_<secret>` keys while leaving non-Luhn numbers and UTF-8 text intact |
| `wasm/extract_domain.wasm` | `extract_domain(s TEXT) RETURNS TEXT` | 2,498 B | Extracts the lowercase domain from the first valid email address, or `""` |
| `wasm/luhn_valid.wasm` | `luhn_valid(s TEXT) RETURNS TEXT` | 1,798 B | Returns `'1'` if the input contains a Luhn-valid 13–19 digit number (optional single space/dash separators, non-all-zero), else `'0'` |

Total compiled WebAssembly size: **11,599 bytes** (~11.3 KiB).

Each module exports VibeDB's canonical columnar bytes batch ABI (`vibedb_scratch_ptr`, `vibedb_scratch_cap`, `vibedb_eval_bytes_batch`) backed by a static 256 KiB scratch buffer. Because VibeDB registers one export symbol per SQL function, each function ships as its own single-purpose `.wasm` module.

> **ABI note (`luhn_valid` return type):** At VibeDB commit `4a2e9dfd2`, `query/ext_eval_batch.go` always emits `TypeString` cells for `vibedb_eval_bytes_batch` projections and `sql/driver/wasm_func.go` does not translate `bytes` batch outputs into `ext.KindInt64`. Returning ASCII `'1'`/`'0'` with `RETURNS TEXT` keeps both vectorized projections (`SELECT luhn_valid(body) ...`) and scalar predicates (`WHERE luhn_valid(body) = '1'`) consistent.

## Redaction Rules

- **Emails:** `john.doe@acme.com` -> `j***@acme.com` (preserves trailing sentence periods)
- **Credit cards (Luhn-valid, 13–19 digits):** `4532-0151-1283-0366` -> `****-****-****-0366`, `3782 822463 10005` -> `**** ****** *0005` (non-Luhn numbers such as `4532-0151-1283-0367` and `9999-8888-7777-6666`, plus all-zero strings and 20+ digit runs, are left untouched)
- **US SSNs:** `123-45-6789` -> `***-**-6789` (boundary-checked so longer hyphenated IDs are untouched)
- **Bearer tokens:** `Bearer eyJhbGci...` -> `Bearer [REDACTED]` (case-insensitive keyword at word boundary)
- **API keys:** `sk_live_51Nx9...` -> `sk_[REDACTED]` (word boundary, at least 4 key chars after `sk_`)

## SQL Usage

```sql
CREATE OR REPLACE FUNCTION redact_pii(s TEXT)
RETURNS TEXT LANGUAGE wasm AS '<base64>' SYMBOL 'vibedb_eval_bytes_batch';

CREATE OR REPLACE FUNCTION extract_domain(s TEXT)
RETURNS TEXT LANGUAGE wasm AS '<base64>' SYMBOL 'vibedb_eval_bytes_batch';

CREATE OR REPLACE FUNCTION luhn_valid(s TEXT)
RETURNS TEXT LANGUAGE wasm AS '<base64>' SYMBOL 'vibedb_eval_bytes_batch';

SELECT id, extract_domain(contact), body, redact_pii(body)
FROM support_tickets
ORDER BY id;

SELECT id, extract_domain(contact), redact_pii(body)
FROM support_tickets
WHERE luhn_valid(body) = '1'
ORDER BY id;
```

## Running

The compiled `.wasm` binaries are checked into `wasm/`, so TinyGo is not required to run or test this example:

```sh
cd examples/pii-guard
GOEXPERIMENT=simd go run .
```

Sample output:

```text
Loaded WASM modules: redact_pii=7303 B, extract_domain=2498 B, luhn_valid=1798 B

=== Redacted Support Tickets ===
[#1] domain=acme.com
  BEFORE: Charge failed on Visa 4532-0151-1283-0366; receipt sent to john.doe@acme.com.
  AFTER:  Charge failed on Visa ****-****-****-0366; receipt sent to j***@acme.com.
[#2] domain=payments.example.org
  BEFORE: Order 9999-8888-7777-6666 declined. Escalate with SSN 123-45-6789.
  AFTER:  Order 9999-8888-7777-6666 declined. Escalate with SSN ***-**-6789.
[#3] domain=cloud-ops.io
  BEFORE: Auth header: Bearer eyJhbGciOiJIUzI1NiJ9.payload.sig and key sk_live_51Nx9AbCdEfGhIjKlMn.
  AFTER:  Auth header: Bearer [REDACTED] and key sk_[REDACTED].
[#4] domain=fintech.dev
  BEFORE: Amex 3782 822463 10005 and Mastercard 5425 2334 3010 9903 both flagged for review.
  AFTER:  Amex **** ****** *0005 and Mastercard **** **** **** 9903 both flagged for review.
[#5] domain=(none)
  BEFORE: Invoice #4532-0151-1283-0367 shipped cleanly — café résumé.
  AFTER:  Invoice #4532-0151-1283-0367 shipped cleanly — café résumé.

=== Tickets Containing Luhn-Valid Card Numbers ===
[#1] domain=acme.com | Charge failed on Visa ****-****-****-0366; receipt sent to j***@acme.com.
[#4] domain=fintech.dev | Amex **** ****** *0005 and Mastercard **** **** **** 9903 both flagged for review.
```

## Rebuilding WASM Modules

`guest/` has its own dependency-free `go.mod` targeting `go 1.26` because TinyGo 0.41.1 accepts Go language versions `1.19` through `1.26`. Compiled binaries are written to `wasm/` so the host `go 1.27` module can embed them with `//go:embed`.

```sh
./guest/build.sh
```

`guest/build.sh` compiles with:

```sh
tinygo build -target=wasm-unknown -buildmode=c-shared -opt=2 -no-debug -scheduler=none -gc=leaking -panic=trap
```

It auto-detects `wasm-opt` (including Homebrew Dart's bundled binary) and falls back to `-opt=1` if `wasm-opt` is absent. Override `TINYGO` or `WASMOPT` as needed.

## Verification & Benchmarks

```sh
GOEXPERIMENT=simd go vet ./...
GOEXPERIMENT=simd go test -race -v -count=1 ./...
GOEXPERIMENT=simd go test -bench='Benchmark(RedactPII|LuhnValid)' -benchmem -benchtime=500ms -run='^$' ./...
```

Results on Apple M4 Max (`darwin/arm64`, Go 1.27.0, TinyGo 0.41.1, `-benchtime=500ms`):

```text
BenchmarkRedactPIIBatch64-16      8544    361475 ns/op   13.42 MB/s      0 B/op     0 allocs/op
BenchmarkRedactPIIScalar64-16     6013    586365 ns/op    8.27 MB/s      0 B/op     0 allocs/op
BenchmarkLuhnValidBatch64-16     10000    150453 ns/op   32.24 MB/s      0 B/op     0 allocs/op
BenchmarkLuhnValidScalar64-16    10000    258963 ns/op   18.73 MB/s      0 B/op     0 allocs/op
BenchmarkRedactPIISQL64-16        1059   1082669 ns/op    4.48 MB/s  81090 B/op   204 allocs/op
```

All direct WebAssembly calls (batch and scalar) run at `0 B/op, 0 allocs/op`.

## Adapter Note

`runtime_adapter.go` wires `github.com/thesyncim/vibedb-wasm` to `driver.RegisterWASMRuntime` locally. Once `github.com/thesyncim/vibedb-wasm/vibedbdriver` is released, `runtime_adapter.go` can be replaced with a blank import.
