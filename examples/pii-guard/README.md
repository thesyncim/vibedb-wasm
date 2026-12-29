# pii-guard

Single-module, zero-`unsafe` TinyGo WebAssembly extension (`wasm/pii_guard.wasm`) exposing **5 operations** from one binary (replacing the previous 3 separate `.wasm` files). All 4 scalar operations (`redact_pii`, `redact_pii_mode`, `extract_domain`, `luhn_valid`) register and execute natively in VibeDB SQL via `vibedbdriver.RegisterExtension(db, piiGuardWASM)`:

| Operation | Kind | Signature | Description |
| --- | --- | --- | --- |
| `redact_pii` | `scalar` | `(body TEXT) -> TEXT` | Redacts emails, SSNs, Luhn-valid cards, Bearer tokens, and `sk_` secrets |
| `redact_pii_mode` | `scalar` | `(body TEXT, mode TEXT) -> TEXT` | Modes: `strict`, `mask_last4`, `audit` (structured UTF-8 error on unknown mode) |
| `extract_domain` | `scalar` | `(contact TEXT) -> TEXT` | Lowercase domain of the first valid email address |
| `luhn_valid` | `scalar` | `(body TEXT) -> BOOLEAN` | Native `bool` predicate (no `'1'`/`'0'` `TEXT` workaround) |
| `extract_pii_tokens` | `table` | `(body TEXT) -> TABLE(kind TEXT, masked TEXT, offset BIGINT)` | Emits every detected PII span with input `RowMap` |

## Build & Test

```sh
./guest/build.sh
go test -race -count=1 ./...
go test -bench=. -benchmem ./...
```
