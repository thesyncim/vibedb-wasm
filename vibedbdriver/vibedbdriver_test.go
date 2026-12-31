//go:build !nowasm

package vibedbdriver_test

import (
	"bytes"
	"context"
	stdsql "database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"runtime/debug"
	"testing"

	"github.com/thesyncim/vibedb-ext"
	wasmext "github.com/thesyncim/vibedb-wasm"
	"github.com/thesyncim/vibedb-wasm/vibedbdriver"
	"github.com/thesyncim/vibedb/sql/driver"
)

func isRaceEnabled() bool {
	if bi, ok := debug.ReadBuildInfo(); ok {
		for _, s := range bi.Settings {
			if s.Key == "-race" && s.Value == "true" {
				return true
			}
		}
	}
	return false
}

func loadTinyGoMathFixture(t *testing.T) []byte {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "testdata", "tinygo_math_batch.wasm"))
	if err != nil {
		t.Fatalf("read tinygo_math_batch.wasm: %v", err)
	}
	return raw
}

func approxEqual(a, b, tol float64) bool {
	return math.Abs(a-b) <= tol
}

// --- minimal WebAssembly binary builders for scalar/trap/memory tests ---

func uleb128(v uint32) []byte {
	var out []byte
	for {
		b := byte(v & 0x7f)
		v >>= 7
		if v != 0 {
			b |= 0x80
		}
		out = append(out, b)
		if v == 0 {
			return out
		}
	}
}

func sleb128I64(v int64) []byte {
	var out []byte
	for {
		b := byte(v & 0x7f)
		v >>= 7
		if (v == 0 && b&0x40 == 0) || (v == -1 && b&0x40 != 0) {
			out = append(out, b)
			return out
		}
		out = append(out, b|0x80)
	}
}

func wasmSection(id byte, payload []byte) []byte {
	var out []byte
	out = append(out, id)
	out = append(out, uleb128(uint32(len(payload)))...)
	out = append(out, payload...)
	return out
}

func wasmVec(items ...[]byte) []byte {
	var out []byte
	out = append(out, uleb128(uint32(len(items)))...)
	for _, it := range items {
		out = append(out, it...)
	}
	return out
}

func wasmName(s string) []byte {
	out := uleb128(uint32(len(s)))
	return append(out, s...)
}

func wasmFuncType(params, results []byte) []byte {
	var out []byte
	out = append(out, 0x60)
	out = append(out, uleb128(uint32(len(params)))...)
	out = append(out, params...)
	out = append(out, uleb128(uint32(len(results)))...)
	out = append(out, results...)
	return out
}

func wasmCodeBody(code []byte) []byte {
	var body []byte
	body = append(body, 0x00) // 0 local decls
	body = append(body, code...)
	body = append(body, 0x0b) // end
	out := uleb128(uint32(len(body)))
	return append(out, body...)
}

const (
	valI32 byte = 0x7f
	valI64 byte = 0x7e
	valF64 byte = 0x7c
)

// buildScalarAndTrapWASM constructs a compact WebAssembly module with:
//   - double_i64(i64) -> i64        (x*2 + 1)
//   - half_f64(f64) -> f64          (x * 0.5)
//   - inc_i32(i32) -> i32           (x + 7)
//   - mul_add_i64(i64, i64) -> i64  (a*b + 11)
//   - div_i64(i64, i64) -> i64      (a / b; traps on b == 0)
//   - trap_unreachable(i64) -> i64  (always traps)
func buildScalarAndTrapWASM() []byte {
	var mod []byte
	mod = append(mod, 0x00, 0x61, 0x73, 0x6d, 0x01, 0x00, 0x00, 0x00)

	// Type section:
	// 0: (i64)->(i64)
	// 1: (f64)->(f64)
	// 2: (i32)->(i32)
	// 3: (i64,i64)->(i64)
	typeSec := wasmVec(
		wasmFuncType([]byte{valI64}, []byte{valI64}),
		wasmFuncType([]byte{valF64}, []byte{valF64}),
		wasmFuncType([]byte{valI32}, []byte{valI32}),
		wasmFuncType([]byte{valI64, valI64}, []byte{valI64}),
	)
	mod = append(mod, wasmSection(1, typeSec)...)

	// Function section: map funcs 0..5 -> type indices.
	funcSec := wasmVec(
		[]byte{0}, // double_i64
		[]byte{1}, // half_f64
		[]byte{2}, // inc_i32
		[]byte{3}, // mul_add_i64
		[]byte{3}, // div_i64
		[]byte{0}, // trap_unreachable
	)
	mod = append(mod, wasmSection(3, funcSec)...)

	exportFunc := func(name string, idx byte) []byte {
		var e []byte
		e = append(e, wasmName(name)...)
		e = append(e, 0x00, idx)
		return e
	}
	exportSec := wasmVec(
		exportFunc("double_i64", 0),
		exportFunc("half_f64", 1),
		exportFunc("inc_i32", 2),
		exportFunc("mul_add_i64", 3),
		exportFunc("div_i64", 4),
		exportFunc("trap_unreachable", 5),
	)
	mod = append(mod, wasmSection(7, exportSec)...)

	// float64 0.5 little-endian IEEE 754: 0x3fe0000000000000
	halfF64 := []byte{0x44, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0xe0, 0x3f}

	doubleCode := append([]byte{0x20, 0x00, 0x42}, sleb128I64(2)...)
	doubleCode = append(doubleCode, 0x7e, 0x42) // i64.mul, i64.const
	doubleCode = append(doubleCode, sleb128I64(1)...)
	doubleCode = append(doubleCode, 0x7c) // i64.add

	halfCode := append([]byte{0x20, 0x00}, halfF64...)
	halfCode = append(halfCode, 0xa2) // f64.mul

	incCode := []byte{0x20, 0x00, 0x41, 0x07, 0x6a} // local.get 0, i32.const 7, i32.add

	mulAddCode := []byte{0x20, 0x00, 0x20, 0x01, 0x7e, 0x42} // local.get 0, local.get 1, i64.mul, i64.const
	mulAddCode = append(mulAddCode, sleb128I64(11)...)
	mulAddCode = append(mulAddCode, 0x7c) // i64.add

	divCode := []byte{0x20, 0x00, 0x20, 0x01, 0x7f} // local.get 0, local.get 1, i64.div_s
	trapCode := []byte{0x00, 0x42, 0x00}            // unreachable, i64.const 0

	codeSec := wasmVec(
		wasmCodeBody(doubleCode),
		wasmCodeBody(halfCode),
		wasmCodeBody(incCode),
		wasmCodeBody(mulAddCode),
		wasmCodeBody(divCode),
		wasmCodeBody(trapCode),
	)
	mod = append(mod, wasmSection(10, codeSec)...)
	return mod
}

// buildOversizedMemoryWASM constructs a valid module demanding minPages > limit.
func buildOversizedMemoryWASM(minPages uint32) []byte {
	var mod []byte
	mod = append(mod, 0x00, 0x61, 0x73, 0x6d, 0x01, 0x00, 0x00, 0x00)
	// Memory section: 1 memory with flags=0x00 (min only) = minPages.
	var memEntry []byte
	memEntry = append(memEntry, 0x00)
	memEntry = append(memEntry, uleb128(minPages)...)
	mod = append(mod, wasmSection(5, wasmVec(memEntry))...)
	// Export memory "memory"
	var expEntry []byte
	expEntry = append(expEntry, wasmName("memory")...)
	expEntry = append(expEntry, 0x02, 0x00)
	mod = append(mod, wasmSection(7, wasmVec(expEntry))...)
	return mod
}

func TestInitAutoRegistersRuntime(t *testing.T) {
	if driver.RegisteredWASMRuntime() == nil {
		t.Fatal("expected vibedbdriver init() to register driver.WASMRuntime automatically")
	}
	// Verify Register() is idempotent.
	vibedbdriver.Register()
	if _, ok := driver.RegisteredWASMRuntime().(*vibedbdriver.Runtime); !ok {
		t.Fatalf("registered runtime type = %T, want *vibedbdriver.Runtime", driver.RegisteredWASMRuntime())
	}
}

func TestAllBatchKernelsAndSQLCRUD(t *testing.T) {
	dir := t.TempDir()
	dsn := filepath.Join(dir, "driver_batch.db")
	wasmB64 := base64.StdEncoding.EncodeToString(loadTinyGoMathFixture(t))

	db, err := stdsql.Open("vibedb", dsn)
	if err != nil {
		t.Fatalf("open: %v", err)
	}

	ddls := []string{
		fmt.Sprintf(`CREATE FUNCTION tm_i64(x BIGINT) RETURNS BIGINT LANGUAGE wasm AS '%s' SYMBOL 'vibedb_eval_i64_batch'`, wasmB64),
		fmt.Sprintf(`CREATE FUNCTION tm_f64(x DOUBLE) RETURNS DOUBLE LANGUAGE wasm AS '%s' SYMBOL 'vibedb_eval_f64_batch'`, wasmB64),
		fmt.Sprintf(`CREATE FUNCTION tm_f32(x REAL) RETURNS DOUBLE LANGUAGE wasm AS '%s' SYMBOL 'vibedb_eval_f32_batch'`, wasmB64),
		fmt.Sprintf(`CREATE FUNCTION tm_bin(a BIGINT, b BIGINT) RETURNS BIGINT LANGUAGE wasm AS '%s' SYMBOL 'vibedb_eval_i64_binary_batch'`, wasmB64),
		fmt.Sprintf(`CREATE FUNCTION tm_upper(s TEXT) RETURNS TEXT LANGUAGE wasm AS '%s' SYMBOL 'vibedb_eval_bytes_batch'`, wasmB64),
		fmt.Sprintf(`CREATE FUNCTION tm_dot(a VECTOR, b VECTOR) RETURNS DOUBLE LANGUAGE wasm AS '%s' SYMBOL 'vibedb_eval_f32_dot'`, wasmB64),
		fmt.Sprintf(`CREATE FUNCTION tm_cos(a VECTOR, b VECTOR) RETURNS DOUBLE LANGUAGE wasm AS '%s' SYMBOL 'vibedb_eval_f32_cosine'`, wasmB64),
		fmt.Sprintf(`CREATE FUNCTION tm_l2(a VECTOR, b VECTOR) RETURNS DOUBLE LANGUAGE wasm AS '%s' SYMBOL 'vibedb_eval_f32_l2'`, wasmB64),
	}
	for _, ddl := range ddls {
		if _, err := db.Exec(ddl); err != nil {
			t.Fatalf("Exec(%s): %v", ddl[:min(len(ddl), 72)], err)
		}
	}

	if _, err := db.Exec(`CREATE TABLE rows_t (id INTEGER PRIMARY KEY, i BIGINT, f DOUBLE, s TEXT)`); err != nil {
		t.Fatalf("CREATE TABLE: %v", err)
	}
	for i := 1; i <= 32; i++ {
		if _, err := db.Exec(`INSERT INTO rows_t (id, i, f, s) VALUES (?, ?, ?, ?)`,
			i, int64(i*10), float64(i)*0.25, fmt.Sprintf("row-%d", i)); err != nil {
			t.Fatalf("INSERT %d: %v", i, err)
		}
	}
	if _, err := db.Exec(`INSERT INTO rows_t (id, i, f, s) VALUES (33, NULL, NULL, NULL)`); err != nil {
		t.Fatalf("INSERT null: %v", err)
	}

	// Columnar batch query across i64, f64, bytes kernels + NULL handling.
	rows, err := db.Query(`SELECT id, tm_i64(i), tm_f64(f), tm_upper(s) FROM rows_t ORDER BY id`)
	if err != nil {
		t.Fatalf("SELECT batch: %v", err)
	}
	count := 0
	for rows.Next() {
		var id int64
		var vi stdsql.NullInt64
		var vf stdsql.NullFloat64
		var vs stdsql.NullString
		if err := rows.Scan(&id, &vi, &vf, &vs); err != nil {
			rows.Close()
			t.Fatalf("Scan: %v", err)
		}
		count++
		if id == 33 {
			if vi.Valid || vf.Valid || vs.Valid {
				rows.Close()
				t.Fatalf("NULL row returned non-null: %+v %+v %+v", vi, vf, vs)
			}
			continue
		}
		if !vi.Valid || vi.Int64 != (id*10)*3+7 {
			rows.Close()
			t.Fatalf("id=%d tm_i64=%+v, want %d", id, vi, (id*10)*3+7)
		}
		if !vf.Valid || !approxEqual(vf.Float64, (float64(id)*0.25)*1.5+2.25, 1e-6) {
			rows.Close()
			t.Fatalf("id=%d tm_f64=%+v, want %v", id, vf, (float64(id)*0.25)*1.5+2.25)
		}
		if !vs.Valid || vs.String != fmt.Sprintf("ROW-%d", id) {
			rows.Close()
			t.Fatalf("id=%d tm_upper=%+v, want ROW-%d", id, vs, id)
		}
	}
	rows.Close()
	if count != 33 {
		t.Fatalf("count = %d, want 33", count)
	}

	// Verify f32, i64_binary, f32_dot, f32_cosine, f32_l2 in SQL.
	var binVal int64
	var f32Val, dotVal, cosVal, l2Val float64
	if err := db.QueryRow(`SELECT tm_bin(7, 13), tm_f32(4.0), tm_dot('[1,2,3]', '[4,5,6]'), tm_cos('[1,0]', '[1,0]'), tm_l2('[1,2]', '[4,6]')`).
		Scan(&binVal, &f32Val, &dotVal, &cosVal, &l2Val); err != nil {
		t.Fatalf("SELECT mixed kernels: %v", err)
	}
	// tinygo_math_batch binary kernel: a*a + b = 49 + 13 = 62
	// l2 squared distance: (1-4)^2 + (2-6)^2 = 9 + 16 = 25
	if binVal != 62 {
		t.Fatalf("tm_bin(7, 13) = %d, want 62", binVal)
	}
	if !approxEqual(f32Val, 8.25, 1e-5) {
		t.Fatalf("tm_f32(4.0) = %v, want 8.25", f32Val)
	}
	if !approxEqual(dotVal, 32.0, 1e-4) {
		t.Fatalf("tm_dot = %v, want 32.0", dotVal)
	}
	if !approxEqual(cosVal, 1.0, 1e-4) {
		t.Fatalf("tm_cos = %v, want 1.0", cosVal)
	}
	if !approxEqual(l2Val, 25.0, 1e-4) {
		t.Fatalf("tm_l2 = %v, want 25.0", l2Val)
	}

	// Hot-swap via CREATE OR REPLACE FUNCTION (switch tm_dot to cosine export).
	if _, err := db.Exec(fmt.Sprintf(`CREATE OR REPLACE FUNCTION tm_dot(a VECTOR, b VECTOR) RETURNS DOUBLE LANGUAGE wasm AS '%s' SYMBOL 'vibedb_eval_f32_cosine'`, wasmB64)); err != nil {
		t.Fatalf("CREATE OR REPLACE FUNCTION: %v", err)
	}
	var swapped float64
	if err := db.QueryRow(`SELECT tm_dot('[3,0]', '[5,0]')`).Scan(&swapped); err != nil {
		t.Fatalf("post-replace SELECT: %v", err)
	}
	if !approxEqual(swapped, 1.0, 1e-4) {
		t.Fatalf("post-replace tm_dot = %v, want 1.0", swapped)
	}

	// Persistence across reopen.
	if err := db.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	db2, err := stdsql.Open("vibedb", dsn)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer db2.Close()

	var afterReopen int64
	if err := db2.QueryRow(`SELECT tm_i64(10)`).Scan(&afterReopen); err != nil {
		t.Fatalf("post-reopen tm_i64(10): %v", err)
	}
	if afterReopen != 37 {
		t.Fatalf("post-reopen tm_i64(10) = %d, want 37", afterReopen)
	}

	// DROP FUNCTION + DROP IF EXISTS.
	if _, err := db2.Exec(`DROP FUNCTION tm_i64`); err != nil {
		t.Fatalf("DROP FUNCTION: %v", err)
	}
	if _, err := db2.Exec(`DROP FUNCTION IF EXISTS tm_i64`); err != nil {
		t.Fatalf("DROP FUNCTION IF EXISTS: %v", err)
	}
	if err := db2.QueryRow(`SELECT tm_i64(10)`).Scan(&afterReopen); err == nil {
		t.Fatal("expected error calling dropped function tm_i64")
	}
}

func TestScalarExportsAndCallWithStack(t *testing.T) {
	wasmBytes := buildScalarAndTrapWASM()
	wasmB64 := base64.StdEncoding.EncodeToString(wasmBytes)

	dir := t.TempDir()
	db, err := stdsql.Open("vibedb", filepath.Join(dir, "scalar.db"))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer db.Close()

	for _, ddl := range []string{
		fmt.Sprintf(`CREATE FUNCTION double_i64(x BIGINT) RETURNS BIGINT LANGUAGE wasm AS '%s'`, wasmB64),
		fmt.Sprintf(`CREATE FUNCTION half_f64(x DOUBLE) RETURNS DOUBLE LANGUAGE wasm AS '%s'`, wasmB64),
		fmt.Sprintf(`CREATE FUNCTION inc_i32(x INTEGER) RETURNS INTEGER LANGUAGE wasm AS '%s'`, wasmB64),
		fmt.Sprintf(`CREATE FUNCTION mul_add_i64(a BIGINT, b BIGINT) RETURNS BIGINT LANGUAGE wasm AS '%s'`, wasmB64),
	} {
		if _, err := db.Exec(ddl); err != nil {
			t.Fatalf("Exec DDL: %v", err)
		}
	}

	var d, inc, ma int64
	var h float64
	if err := db.QueryRow(`SELECT double_i64(21), half_f64(9.0), inc_i32(35), mul_add_i64(6, 7)`).
		Scan(&d, &h, &inc, &ma); err != nil {
		t.Fatalf("scalar SELECT: %v", err)
	}
	if d != 43 || !approxEqual(h, 4.5, 1e-9) || inc != 42 || ma != 53 {
		t.Fatalf("got (%d, %v, %d, %d), want (43, 4.5, 42, 53)", d, h, inc, ma)
	}
}

func TestInvalidWASMTrapAndMemoryLimitContainment(t *testing.T) {
	ctx := context.Background()
	rt := vibedbdriver.NewRuntime()

	// 1. Invalid WASM binary fails fast on Compile and in SQL DDL.
	if _, err := rt.Compile(ctx, []byte("not-wasm"), driver.WASMRuntimeConfig{}); err == nil {
		t.Fatal("expected error compiling invalid bytes")
	}
	db, err := stdsql.Open("vibedb", filepath.Join(t.TempDir(), "contain.db"))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer db.Close()
	if _, err := db.Exec(fmt.Sprintf(`CREATE FUNCTION bad(x BIGINT) RETURNS BIGINT LANGUAGE wasm AS '%s'`,
		base64.StdEncoding.EncodeToString([]byte("not-wasm")))); err == nil {
		t.Fatal("expected SQL error for invalid WASM module")
	}

	// 2. Oversized linear memory fails with ErrMemoryLimitExceeded.
	oversized := buildOversizedMemoryWASM(driver.DefaultWASMMaxMemoryPages + 1)
	if _, err := rt.Compile(ctx, oversized, driver.WASMRuntimeConfig{
		MaxMemoryPages: driver.DefaultWASMMaxMemoryPages,
	}); !errors.Is(err, wasmext.ErrMemoryLimitExceeded) {
		t.Fatalf("oversized compile err = %v, want ErrMemoryLimitExceeded", err)
	}

	// 3. Trap containment: divide-by-zero & unreachable quarantine the instance
	// and subsequent SQL calls continue cleanly on healthy instances.
	wasmB64 := base64.StdEncoding.EncodeToString(buildScalarAndTrapWASM())
	if _, err := db.Exec(fmt.Sprintf(`CREATE FUNCTION div_i64(a BIGINT, b BIGINT) RETURNS BIGINT LANGUAGE wasm AS '%s'`, wasmB64)); err != nil {
		t.Fatalf("CREATE div_i64: %v", err)
	}
	if _, err := db.Exec(fmt.Sprintf(`CREATE FUNCTION trap_unreachable(x BIGINT) RETURNS BIGINT LANGUAGE wasm AS '%s'`, wasmB64)); err != nil {
		t.Fatalf("CREATE trap_unreachable: %v", err)
	}

	var out int64
	if err := db.QueryRow(`SELECT div_i64(10, 0)`).Scan(&out); err == nil {
		t.Fatal("expected trap error on divide by zero")
	} else if !errors.Is(err, wasmext.ErrIntegerDivideByZero) {
		t.Fatalf("div_i64(10,0) err = %v, want ErrIntegerDivideByZero", err)
	}
	if err := db.QueryRow(`SELECT trap_unreachable(1)`).Scan(&out); err == nil {
		t.Fatal("expected trap error on unreachable")
	} else if !errors.Is(err, wasmext.ErrUnreachable) {
		t.Fatalf("trap_unreachable err = %v, want ErrUnreachable", err)
	}
	if err := db.QueryRow(`SELECT div_i64(42, 6)`).Scan(&out); err != nil {
		t.Fatalf("healthy div_i64(42, 6) after trap failed: %v", err)
	}
	if out != 7 {
		t.Fatalf("div_i64(42, 6) = %d, want 7", out)
	}
}

func TestWarmZeroAlloc(t *testing.T) {
	if isRaceEnabled() {
		t.Skip("zero-alloc checks skipped under -race")
	}
	ctx := context.Background()
	rt := vibedbdriver.NewRuntime()

	// Batch kernels zero-alloc check.
	mathMod, err := rt.Compile(ctx, loadTinyGoMathFixture(t), driver.WASMRuntimeConfig{})
	if err != nil {
		t.Fatalf("compile math module: %v", err)
	}
	defer func() { _ = mathMod.Close(ctx) }()

	for _, sym := range []string{
		wasmext.ExportEvalI64Batch,
		wasmext.ExportEvalF64Batch,
		wasmext.ExportEvalF32Batch,
		wasmext.ExportEvalI64BinaryBatch,
		wasmext.ExportEvalBytesBatch,
		wasmext.ExportEvalF32Dot,
		wasmext.ExportEvalF32Cosine,
		wasmext.ExportEvalF32L2,
	} {
		if !mathMod.HasBatchExport(sym) {
			t.Fatalf("expected HasBatchExport(%q) == true", sym)
		}
	}
	if mathMod.HasBatchExport("nonexistent_batch") {
		t.Fatal("expected HasBatchExport(nonexistent_batch) == false")
	}

	br, err := mathMod.NewBatchRunner(ctx, driver.WASMRuntimeConfig{MaxInstances: 4, Prewarm: 2})
	if err != nil {
		t.Fatalf("NewBatchRunner: %v", err)
	}
	defer br.Close()

	const n = 256
	i64A := make([]int64, n)
	i64B := make([]int64, n)
	i64Out := make([]int64, n)
	f64In := make([]float64, n)
	f64Out := make([]float64, n)
	f32In := make([]float32, n)
	f32Out := make([]float32, n)
	vecA := make([]float32, 64)
	vecB := make([]float32, 64)
	for i := range n {
		i64A[i] = int64(i)
		i64B[i] = int64(i * 3)
		f64In[i] = float64(i) * 0.5
		f32In[i] = float32(i) * 0.5
	}
	for i := range vecA {
		vecA[i] = float32(i+1) * 0.125
		vecB[i] = float32(i+2) * 0.25
	}
	inBytes := bytes.Repeat([]byte("vibedb"), 16)
	inOffs := []uint32{0, 24, 48, 72, 96}
	outBytes := make([]byte, len(inBytes))
	outOffs := make([]uint32, len(inOffs))

	assertZero := func(name string, fn func()) {
		t.Helper()
		for range 5 {
			fn()
		}
		if allocs := testing.AllocsPerRun(100, fn); allocs != 0 {
			t.Fatalf("%s allocated %.2f allocs/op, want 0", name, allocs)
		}
	}

	assertZero("EvalI64Batch", func() {
		if err := br.EvalI64Batch(ctx, i64A, i64Out); err != nil {
			panic(err)
		}
	})
	assertZero("EvalF64Batch", func() {
		if err := br.EvalF64Batch(ctx, f64In, f64Out); err != nil {
			panic(err)
		}
	})
	assertZero("EvalF32Batch", func() {
		if err := br.EvalF32Batch(ctx, f32In, f32Out); err != nil {
			panic(err)
		}
	})
	assertZero("EvalI64BinaryBatch", func() {
		if err := br.EvalI64BinaryBatch(ctx, i64A, i64B, i64Out); err != nil {
			panic(err)
		}
	})
	assertZero("EvalBytesBatch", func() {
		if _, _, err := br.EvalBytesBatch(ctx, inBytes, inOffs, outBytes, outOffs); err != nil {
			panic(err)
		}
	})
	assertZero("EvalF32Dot", func() {
		if _, err := br.EvalF32Dot(ctx, vecA, vecB); err != nil {
			panic(err)
		}
	})
	assertZero("EvalF32Cosine", func() {
		if _, err := br.EvalF32Cosine(ctx, vecA, vecB); err != nil {
			panic(err)
		}
	})
	assertZero("EvalF32L2", func() {
		if _, err := br.EvalF32L2(ctx, vecA, vecB); err != nil {
			panic(err)
		}
	})

	// Scalar runners zero-alloc check.
	scalarMod, err := rt.Compile(ctx, buildScalarAndTrapWASM(), driver.WASMRuntimeConfig{})
	if err != nil {
		t.Fatalf("compile scalar module: %v", err)
	}
	defer func() { _ = scalarMod.Close(ctx) }()

	srI64, err := scalarMod.NewScalarRunner(ctx, "double_i64", driver.WASMRuntimeConfig{MaxInstances: 4, Prewarm: 2})
	if err != nil {
		t.Fatalf("NewScalarRunner double_i64: %v", err)
	}
	defer srI64.Close()
	assertZero("CallI64", func() {
		if _, err := srI64.CallI64(ctx, 42); err != nil {
			panic(err)
		}
	})

	srF64, err := scalarMod.NewScalarRunner(ctx, "half_f64", driver.WASMRuntimeConfig{MaxInstances: 4, Prewarm: 2})
	if err != nil {
		t.Fatalf("NewScalarRunner half_f64: %v", err)
	}
	defer srF64.Close()
	assertZero("CallF64", func() {
		if _, err := srF64.CallF64(ctx, 9.0); err != nil {
			panic(err)
		}
	})

	srI32, err := scalarMod.NewScalarRunner(ctx, "inc_i32", driver.WASMRuntimeConfig{MaxInstances: 4, Prewarm: 2})
	if err != nil {
		t.Fatalf("NewScalarRunner inc_i32: %v", err)
	}
	defer srI32.Close()
	assertZero("CallI32", func() {
		if _, err := srI32.CallI32(ctx, 35); err != nil {
			panic(err)
		}
	})

	srStack, err := scalarMod.NewScalarRunner(ctx, "mul_add_i64", driver.WASMRuntimeConfig{MaxInstances: 4, Prewarm: 2})
	if err != nil {
		t.Fatalf("NewScalarRunner mul_add_i64: %v", err)
	}
	defer srStack.Close()
	var stack [2]uint64
	assertZero("CallWithStack", func() {
		stack[0] = 6
		stack[1] = 7
		if err := srStack.CallWithStack(ctx, stack[:]); err != nil {
			panic(err)
		}
	})
}

func TestVDBXExtensionModuleAndBatchRunner(t *testing.T) {
	ctx := context.Background()
	rt := vibedbdriver.NewRuntime()

	piiRaw, err := os.ReadFile(filepath.Join("..", "examples", "pii-guard", "wasm", "pii_guard.wasm"))
	if err != nil {
		t.Fatalf("read pii_guard.wasm: %v", err)
	}
	mod, err := rt.Compile(ctx, piiRaw, driver.WASMRuntimeConfig{})
	if err != nil {
		t.Fatalf("compile pii_guard.wasm: %v", err)
	}
	defer func() { _ = mod.Close(ctx) }()

	extMod, ok := mod.(driver.WASMExtensionModule)
	if !ok {
		t.Fatalf("compiled module %T does not implement driver.WASMExtensionModule", mod)
	}
	if !extMod.HasExtensionOp("luhn_valid") || !extMod.HasExtensionOp("extract_domain") || !extMod.HasExtensionOp("redact_pii") {
		t.Fatal("expected pii_guard.wasm to expose luhn_valid, extract_domain, and redact_pii")
	}
	if extMod.HasExtensionOp("does_not_exist") {
		t.Fatal("expected HasExtensionOp(does_not_exist) == false")
	}

	spec, found := extMod.ExtensionOp("luhn_valid")
	if !found || spec.Kind != "scalar" || !spec.Strict || spec.ResultType != "BOOLEAN" || len(spec.ParamTypes) != 1 || spec.ParamTypes[0] != "TEXT" {
		t.Fatalf("unexpected luhn_valid spec: found=%v spec=%+v", found, spec)
	}
	// Mutating returned ParamTypes must not affect subsequent calls.
	spec.ParamTypes[0] = "MUTATED"
	spec2, _ := extMod.ExtensionOp("luhn_valid")
	if spec2.ParamTypes[0] != "TEXT" {
		t.Fatalf("ExtensionOp leaked mutable ParamTypes slice: %+v", spec2)
	}

	// Verify table op is declared in manifest.
	tvfSpec, found := extMod.ExtensionOp("extract_pii_tokens")
	if !found || tvfSpec.Kind != "table" {
		t.Fatalf("unexpected extract_pii_tokens spec: found=%v spec=%+v", found, tvfSpec)
	}

	// Exercise WASMOpRunner.Call and WASMOpBatchRunner methods.
	luhnRunner, err := extMod.NewOpRunner(ctx, "luhn_valid", driver.WASMRuntimeConfig{MaxInstances: 4, Prewarm: 2})
	if err != nil {
		t.Fatalf("NewOpRunner luhn_valid: %v", err)
	}
	defer luhnRunner.Close()
	luhnBatch, ok := luhnRunner.(driver.WASMOpBatchRunner)
	if !ok {
		t.Fatalf("op runner %T does not implement driver.WASMOpBatchRunner", luhnRunner)
	}

	var dst []byte
	out, kind, isNull, err := luhnRunner.Call(ctx, []ext.Arg{ext.TextArg([]byte("4532-0151-1283-0366"))}, dst)
	if err != nil || isNull || kind != ext.KindBool || !ext.DecodeBool(out) {
		t.Fatalf("luhn_valid Call(valid) = (out=%v, kind=%s, isNull=%v, err=%v)", out, kind, isNull, err)
	}
	out, kind, isNull, err = luhnRunner.Call(ctx, []ext.Arg{ext.NullArg()}, dst)
	if err != nil || !isNull || kind != ext.KindBool {
		t.Fatalf("luhn_valid Call(NULL) = (out=%v, kind=%s, isNull=%v, err=%v)", out, kind, isNull, err)
	}

	inData := []byte("4532-0151-1283-0366nope")
	inOff := []uint32{0, 19, 23}
	gotBools := make([]bool, 2)
	if err := luhnBatch.EvalBytesToBool(ctx, inData, inOff, gotBools); err != nil {
		t.Fatalf("EvalBytesToBool: %v", err)
	}
	if !gotBools[0] || gotBools[1] {
		t.Fatalf("EvalBytesToBool = %v, want [true false]", gotBools)
	}

	// Register all scalar ops via RegisterExtension and query them through VibeDB SQL.
	db, err := stdsql.Open("vibedb", filepath.Join(t.TempDir(), "vdbx_ext.db"))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer db.Close()
	if err := vibedbdriver.RegisterExtension(db, piiRaw); err != nil {
		t.Fatalf("RegisterExtension: %v", err)
	}
	var dom, red, aud string
	var luhn bool
	if err := db.QueryRow(`SELECT extract_domain('Bob <bob@Acme.ORG>'), luhn_valid('4532-0151-1283-0366'), redact_pii('email bob@acme.org'), redact_pii_mode('email bob@acme.org', 'audit')`).
		Scan(&dom, &luhn, &red, &aud); err != nil {
		t.Fatalf("VDBX SQL query: %v", err)
	}
	if dom != "acme.org" || !luhn || red != "email b***@acme.org" || aud != "pii_count=1" {
		t.Fatalf("got (%q, %v, %q, %q)", dom, luhn, red, aud)
	}

	if !isRaceEnabled() {
		// Verify warm zero-alloc on opRunnerAdapter.Call and EvalBytesToBool.
		redactRunner, err := extMod.NewOpRunner(ctx, "redact_pii", driver.WASMRuntimeConfig{MaxInstances: 4, Prewarm: 2})
		if err != nil {
			t.Fatalf("NewOpRunner redact_pii: %v", err)
		}
		defer redactRunner.Close()
		argLuhn := []ext.Arg{ext.TextArg([]byte("4532-0151-1283-0366"))}
		argRed := []ext.Arg{ext.TextArg([]byte("email bob@acme.org"))}
		buf := make([]byte, 0, 128)
		for range 5 {
			_, _, _, _ = luhnRunner.Call(ctx, argLuhn, buf[:0])
			_, _, _, _ = redactRunner.Call(ctx, argRed, buf[:0])
			_ = luhnBatch.EvalBytesToBool(ctx, inData, inOff, gotBools)
		}
		if allocs := testing.AllocsPerRun(100, func() {
			if _, _, _, err := luhnRunner.Call(ctx, argLuhn, buf[:0]); err != nil {
				panic(err)
			}
		}); allocs != 0 {
			t.Fatalf("opRunner.Call(luhn_valid) allocated %.2f allocs/op, want 0", allocs)
		}
		if allocs := testing.AllocsPerRun(100, func() {
			if _, _, _, err := redactRunner.Call(ctx, argRed, buf[:0]); err != nil {
				panic(err)
			}
		}); allocs != 0 {
			t.Fatalf("opRunner.Call(redact_pii) allocated %.2f allocs/op, want 0", allocs)
		}
		if allocs := testing.AllocsPerRun(100, func() {
			if err := luhnBatch.EvalBytesToBool(ctx, inData, inOff, gotBools); err != nil {
				panic(err)
			}
		}); allocs != 0 {
			t.Fatalf("opRunner.EvalBytesToBool allocated %.2f allocs/op, want 0", allocs)
		}
	}
}

func TestVDBXNumericBatchZeroAlloc(t *testing.T) {
	ctx := context.Background()
	rt := vibedbdriver.NewRuntime()

	raw, err := os.ReadFile(filepath.Join("..", "examples", "fraud-pricing", "fraud_pricing_v1.wasm"))
	if err != nil {
		t.Fatalf("read fraud_pricing_v1.wasm: %v", err)
	}
	mod, err := rt.Compile(ctx, raw, driver.WASMRuntimeConfig{})
	if err != nil {
		t.Fatalf("compile fraud_pricing_v1.wasm: %v", err)
	}
	defer func() { _ = mod.Close(ctx) }()

	extMod, ok := mod.(driver.WASMExtensionModule)
	if !ok {
		t.Fatalf("compiled module %T does not implement driver.WASMExtensionModule", mod)
	}
	opRunner, err := extMod.NewOpRunner(ctx, "risk_score_bps", driver.WASMRuntimeConfig{MaxInstances: 4, Prewarm: 2})
	if err != nil {
		t.Fatalf("NewOpRunner risk_score_bps: %v", err)
	}
	defer opRunner.Close()
	opBatch := opRunner.(driver.WASMOpBatchRunner)

	feeRunner, err := extMod.NewOpRunner(ctx, "tiered_fee_cents", driver.WASMRuntimeConfig{MaxInstances: 4, Prewarm: 2})
	if err != nil {
		t.Fatalf("NewOpRunner tiered_fee_cents: %v", err)
	}
	defer feeRunner.Close()
	feeBatch := feeRunner.(driver.WASMOpBatchRunner)

	amts := []int64{100, 5000, 20000}
	vels := []int64{1, 5, 12}
	risks := make([]int64, len(amts))
	fees := make([]int64, len(amts))
	if err := opBatch.EvalI64Binary(ctx, amts, vels, risks); err != nil {
		t.Fatalf("EvalI64Binary: %v", err)
	}
	if err := feeBatch.EvalI64(ctx, amts, fees); err != nil {
		t.Fatalf("EvalI64: %v", err)
	}
	if !isRaceEnabled() {
		for range 5 {
			_ = opBatch.EvalI64Binary(ctx, amts, vels, risks)
			_ = feeBatch.EvalI64(ctx, amts, fees)
		}
		if allocs := testing.AllocsPerRun(100, func() {
			if err := opBatch.EvalI64Binary(ctx, amts, vels, risks); err != nil {
				panic(err)
			}
		}); allocs != 0 {
			t.Fatalf("opRunner.EvalI64Binary allocated %.2f allocs/op, want 0", allocs)
		}
		if allocs := testing.AllocsPerRun(100, func() {
			if err := feeBatch.EvalI64(ctx, amts, fees); err != nil {
				panic(err)
			}
		}); allocs != 0 {
			t.Fatalf("opRunner.EvalI64 allocated %.2f allocs/op, want 0", allocs)
		}
	}

	// Verify RegisterExtension works on fraud_pricing_v1.wasm via SQL (skipping aggregate op).
	db, err := stdsql.Open("vibedb", filepath.Join(t.TempDir(), "fraud.db"))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer db.Close()
	if err := vibedbdriver.RegisterExtension(db, raw); err != nil {
		t.Fatalf("RegisterExtension(fraud_pricing): %v", err)
	}
	var score, fee int64
	if err := db.QueryRow(`SELECT risk_score_bps(5000, 5), tiered_fee_cents(5000)`).Scan(&score, &fee); err != nil {
		t.Fatalf("SQL risk_score_bps/tiered_fee_cents: %v", err)
	}
	if score != risks[1] || fee != fees[1] {
		t.Fatalf("SQL = (%d, %d), batch = (%d, %d)", score, fee, risks[1], fees[1])
	}
}
