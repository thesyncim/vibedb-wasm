# smart-ranker

TinyGo WebAssembly extension implementing hybrid semantic vector similarity,
recency decay, and authority scoring inside VibeDB SQL via
`github.com/thesyncim/vibedb-wasm`.

Prebuilt binary: `smart_ranker.wasm` (15,309 bytes).

## Functions

| SQL Function | WASM Export | ABI Kind | Description |
| --- | --- | --- | --- |
| `cosine_sim(a VECTOR, b VECTOR) RETURNS DOUBLE` | `vibedb_eval_f32_cosine` | Host SIMD (`vibedb_simd_cosine_f32`) | Cosine similarity; returns `0` for zero vectors or non-finite results |
| `vec_dot(a VECTOR, b VECTOR) RETURNS DOUBLE` | `vibedb_eval_f32_dot` | Host SIMD (`vibedb_simd_dot_f32`) | Dot product over `float32` vectors |
| `vec_l2(a VECTOR, b VECTOR) RETURNS DOUBLE` | `vibedb_eval_f32_l2` | Host SIMD (`vibedb_simd_l2_f32`) | Squared L2 distance over `float32` vectors |
| `recency_decay(age_days DOUBLE) RETURNS DOUBLE` | `vibedb_eval_f64_batch` | Columnar Batch ABI | `exp(-ln(2) * max(0, age_days) / 30.0)` (`NaN`/`+Inf` → `0`, `<= 0` → `1`) |
| `sim_norm(sim REAL) RETURNS DOUBLE` | `vibedb_eval_f32_batch` | Columnar Batch ABI | Maps `[-1, 1]` to `[0, 1]` (`NaN` → `0`) |
| `smart_rank(sim DOUBLE, age_days DOUBLE, authority DOUBLE) RETURNS DOUBLE` | `smart_rank` | Scalar (`CallWithStack`) | `0.65*clamp(sim,-1,1) + 0.25*decay(30d) + 0.10*(a/(1+a))`, `a = clamp(authority,0,10)` |
| `hybrid_boost(sim DOUBLE, age_days DOUBLE, authority DOUBLE, half_life DOUBLE) RETURNS DOUBLE` | `hybrid_boost` | Scalar (`CallWithStack`) | Same formula as `smart_rank` with caller-supplied `half_life` (days) |

The guest reserves a 16-byte-aligned 64 KiB static scratch arena
(`vibedb_scratch_ptr` / `vibedb_scratch_cap`) for zero-allocation columnar
batch transfers.

## SQL Usage

```sql
CREATE OR REPLACE FUNCTION cosine_sim(a VECTOR, b VECTOR)
RETURNS DOUBLE LANGUAGE wasm AS '<base64>' SYMBOL 'vibedb_eval_f32_cosine';

CREATE OR REPLACE FUNCTION recency_decay(age_days DOUBLE)
RETURNS DOUBLE LANGUAGE wasm AS '<base64>' SYMBOL 'vibedb_eval_f64_batch';

CREATE OR REPLACE FUNCTION smart_rank(sim DOUBLE, age_days DOUBLE, authority DOUBLE)
RETURNS DOUBLE LANGUAGE wasm AS '<base64>' SYMBOL 'smart_rank';

SELECT id, title, age_days, authority,
       cosine_sim(embedding, '[0.92,0.85,...]') AS sim,
       recency_decay(age_days) AS decay,
       smart_rank(cosine_sim(embedding, '[0.92,0.85,...]'), age_days, authority) AS score
FROM docs
ORDER BY score DESC
LIMIT 5;
```

## Runtime Adapter Note

`runtime_adapter.go` wires `github.com/thesyncim/vibedb-wasm` to VibeDB's
`driver.WASMRuntime` locally. It can be replaced by a single blank import
(`_ "github.com/thesyncim/vibedb-wasm/vibedbdriver"`) once that package is
available in `vibedb-wasm`.

## Running

```bash
GOEXPERIMENT=simd go run .
```

Sample output:

```text
Loaded smart_ranker.wasm (15309 bytes) into VibeDB with 12 documents.
Query intent: HNSW vector search & WASM SIMD hybrid ranking

=== Top 5: Pure Semantic Similarity (cosine_sim) ===
ID   TITLE                                       AGE(d)  COSINE
4    Cosine Similarity with Host NEON/AVX2         12.0  0.9995
5    Legacy Embedding Prototype (Draft)           680.0  0.9988
2    WASM SIMD Hybrid Ranker Release Notes          1.5  0.9986
1    HNSW Vector Indexing Internals (2024)        420.0  0.9980
8    RaBitQ Quantization for 1536-dim Vectors      24.0  0.9967

=== Top 5: Hybrid Rank (smart_rank, 30d half-life) ===
ID   TITLE                                       AGE(d)   AUTH  COSINE   DECAY   SCORE
2    WASM SIMD Hybrid Ranker Release Notes          1.5    3.2  0.9986  0.9659  0.9667
11   Quickstart: Hybrid RAG Search in VibeDB        3.0    3.8  0.9923  0.9330  0.9574
3    Zero-Alloc Batch ABI for TinyGo UDFs           4.0    2.8  0.9878  0.9117  0.9437
4    Cosine Similarity with Host NEON/AVX2         12.0    4.0  0.9995  0.7579  0.9191
8    RaBitQ Quantization for 1536-dim Vectors      24.0    4.2  0.9967  0.5743  0.8722

=== Top 5: Freshness-Sensitive Rank (hybrid_boost, 7d half-life) ===
ID   TITLE                                       AGE(d)  COSINE   BOOST
2    WASM SIMD Hybrid Ranker Release Notes          1.5  0.9986  0.9407
11   Quickstart: Hybrid RAG Search in VibeDB        3.0  0.9923  0.9099
3    Zero-Alloc Batch ABI for TinyGo UDFs           4.0  0.9878  0.8840
4    Cosine Similarity with Host NEON/AVX2         12.0  0.9995  0.8058
8    RaBitQ Quantization for 1536-dim Vectors      24.0  0.9967  0.7519
```

## Tests and Benchmarks

```bash
go vet ./...
GOEXPERIMENT=simd go test -race -v -count=1 ./...
GOEXPERIMENT=simd go test -bench=. -benchmem -run=^$ ./...
```

Measured on `darwin/arm64` (Apple M4 Max):

```text
BenchmarkRecencyDecayBatch_1024-16     	   18622	     68665 ns/op	        67.05 ns/row	       0 B/op	       0 allocs/op
BenchmarkRecencyDecayScalar_1024-16    	   10000	    521799 ns/op	       509.6 ns/row	       0 B/op	       0 allocs/op
BenchmarkCosineHostSIMD_1536-16        	  491874	     11421 ns/op	         7.435 ns/dim	       0 B/op	       0 allocs/op
```

Columnar batch execution (`vibedb_eval_f64_batch`) is 7.6x faster per row than
calling the scalar `recency_decay` export across 1,024 rows, with zero heap
allocations in both paths.

## Rebuilding the WASM Guest

`smart_ranker.wasm` is checked in so `go test` and `go run .` work without
TinyGo installed. To rebuild from `guest/main.go`:

```bash
./build.sh
```

`build.sh` compiles with TinyGo (`-target=wasi -scheduler=none -gc=leaking
-no-debug -opt=2`). TinyGo 0.41.x supports Go 1.19–1.26, so the script uses a
compatible Go 1.26 toolchain automatically when the ambient `go` binary is
1.27+. If `wasm-opt` is absent, it extracts the `wasm-ld --lto-O2 --strip-debug`
output directly.
