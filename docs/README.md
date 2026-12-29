# Documentation

- [Operations Cookbook](operations.md) — all 7 operation archetypes + Host Capabilities with Guest, Host Go, and SQL examples
- [Extension ABI v1 (`VDBX`) Specification](abi.md) — binary wire format for TinyGo, Rust, C, Zig, and WAT authors
- [Authoring TinyGo Extensions](authoring-tinygo-extensions.md) — zero-`unsafe` `guest/` SDK, build flags, and hot-swap workflow
- [API Reference](api.md) — exported types, errors, limits, and `-tags nowasm` parity
- [Architecture](architecture.md) — sandbox, `wasi_snapshot_preview1`, lock-free `InstancePool`, host SIMD, and `vibedbdriver`
- [Testing & Benchmarks](testing.md) — verification commands, `TestZeroUnsafeAnywhere`, fuzzing, and rebuilding `.wasm` artifacts
