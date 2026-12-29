# Testing & Benchmarks

All commands use the standard Go build cache reported by `go env GOCACHE` and require zero cgo.

## Root Module (`vibedb-wasm`)

```sh
go vet ./...
go test -race -count=1 ./...       # includes TestZeroUnsafeAnywhere
go test -tags nowasm -count=1 ./...
GOEXPERIMENT=simd go test -race -count=1 ./...
GOOS=linux GOARCH=386 go build ./...
GOOS=windows GOARCH=386 go build ./...
```

### Fuzz Smoke

`FuzzCompileAndValidate` (`fuzz_test.go`) verifies that arbitrary or corrupted WebAssembly binaries never panic or OOM during validation, compilation, or bounded instantiation (`MaxMemoryPages: 4`, `EnableCancellation: true`):

```sh
go test -run='^$' -fuzz=FuzzCompileAndValidate -fuzztime=2s .
```

### Zero-Alloc Verification

`vibedbdriver` includes `TestWarmZeroAlloc`, asserting `testing.AllocsPerRun == 0` across all 8 batch kernels and all 4 scalar runner methods (`CallI64`, `CallF64`, `CallI32`, `CallWithStack`). Zero-alloc assertions skip automatically under `-race`; run without `-race` to execute them:

```sh
(cd vibedbdriver && GOEXPERIMENT=simd go test -v -run=TestWarmZeroAlloc -count=1 .)
```

## Nested Submodules

Run vet and race-enabled tests across `guest`, `vibedbdriver`, and all four examples:

```sh
(cd guest && go vet ./... && go test -race -count=1 ./...)
(cd vibedbdriver && go vet ./... && GOEXPERIMENT=simd go test -race -count=1 ./... && go test -tags nowasm -count=1 ./...)
for d in examples/fraud-pricing examples/smart-ranker examples/pii-guard examples/event-router; do
  (cd "$d" && go vet ./... && GOEXPERIMENT=simd go test -race -count=1 ./...)
done
```

## Benchmarks

Run batch-vs-scalar microbenchmarks with allocation reporting:

```sh
GOEXPERIMENT=simd go test -bench=. -benchmem -run='^$' .
(cd examples/fraud-pricing && GOEXPERIMENT=simd go test -bench=. -benchmem -run='^$' .)
(cd examples/smart-ranker && GOEXPERIMENT=simd go test -bench=. -benchmem -run='^$' .)
(cd examples/pii-guard && GOEXPERIMENT=simd go test -bench='Benchmark(RedactPII|LuhnValid)' -benchmem -benchtime=500ms -run='^$' .)
```

Measured reference results (`darwin/arm64`, Apple M4 Max, Go `1.27.0`, TinyGo `0.41.1`, `GOEXPERIMENT=simd`) are summarized in the root [README](../README.md#examples-tinygo-webassembly-extensions).

## Rebuilding Checked-In Example `.wasm` Artifacts

All compiled `.wasm` binaries are committed so `go test` and `go run .` work without TinyGo. To rebuild them (requires TinyGo `0.41.x`; override `TINYGO` / `WASMOPT` as needed):

```sh
./examples/fraud-pricing/build.sh
./examples/smart-ranker/build.sh
./examples/pii-guard/guest/build.sh
./examples/event-router/build.sh
```
