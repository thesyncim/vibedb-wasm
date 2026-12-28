# Documentation

Technical documentation for `github.com/thesyncim/vibedb-wasm` and its companion [`vibedbdriver`](../vibedbdriver) submodule.

## Guides

- [Architecture](architecture.md) — WebAssembly 2.0 runtime sandbox, `wasi_snapshot_preview1` restrictions, lock-free `InstancePool` and trap quarantine, columnar batch ABI layout across all 8 kernels, host SIMD intrinsics, and the `vibedbdriver` adapter seam.
- [API Reference](api.md) — Exported types, functions, configuration defaults and hard caps, error semantics, and `-tags nowasm` behavior for both `vibedb-wasm` and `vibedbdriver`.
- [Authoring TinyGo Extensions](authoring-tinygo-extensions.md) — Practical guest guide covering TinyGo `0.41.1` toolchain setup (`go 1.26` guest `go.mod`), freestanding `wasm-unknown` flags, static 16-byte-aligned scratch buffers, numeric vs. `bytes` batch ABIs, `wasm-opt` fallbacks, and live `CREATE OR REPLACE FUNCTION` hot-swaps.
- [Testing & Benchmarks](testing.md) — Unit, `-race`, `-tags nowasm`, `GOEXPERIMENT=simd`, fuzz smoke, benchmark commands, and reproducible build instructions for all three checked-in examples.

## Related Directories

- [`../vibedbdriver`](../vibedbdriver/README.md) — One-line blank-import adapter registering `vibedb-wasm` with VibeDB's `sql/driver`.
- [`../examples/fraud-pricing`](../examples/fraud-pricing/README.md) — Risk scoring, progressive fee schedule, EWMA z-score, and v1→v2 policy hot-swap (`i64_binary`, `i64`, `f64`, scalar).
- [`../examples/smart-ranker`](../examples/smart-ranker/README.md) — Hybrid semantic vector similarity, recency decay, and authority scoring (`f32_cosine`, `f32_dot`, `f32_l2`, `f64`, `f32`, scalar).
- [`../examples/pii-guard`](../examples/pii-guard/README.md) — Pure-ASCII PII redactor, Luhn validator, and email domain extractor (`bytes` batch, zero WASI or host imports).
