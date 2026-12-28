package main

import (
	"context"
	"database/sql"
	"math"
	"path/filepath"
	"testing"

	wasmext "github.com/thesyncim/vibedb-wasm"
	"github.com/thesyncim/vibedb/sql/driver"
)

const refHalfLifeDays = 30.0

func refDotF32(a, b []float32) float32 {
	var sum float32
	for i := range a {
		sum += a[i] * b[i]
	}
	return sum
}

func refCosineF32(a, b []float32) float32 {
	var dot, na, nb float64
	for i := range a {
		af := float64(a[i])
		bf := float64(b[i])
		dot += af * bf
		na += af * af
		nb += bf * bf
	}
	denom := math.Sqrt(na * nb)
	if denom == 0 || math.IsNaN(denom) || math.IsInf(denom, 0) {
		return 0
	}
	res := float32(dot / denom)
	if math.IsNaN(float64(res)) || math.IsInf(float64(res), 0) {
		return 0
	}
	return res
}

func refL2F32(a, b []float32) float32 {
	var sum float32
	for i := range a {
		d := a[i] - b[i]
		sum += d * d
	}
	return sum
}

func refRecencyDecay(ageDays, halfLife float64) float64 {
	if math.IsNaN(ageDays) {
		return 0
	}
	if ageDays <= 0 {
		return 1
	}
	if math.IsInf(ageDays, 1) {
		return 0
	}
	if math.IsNaN(halfLife) || halfLife <= 0 {
		return 0
	}
	if math.IsInf(halfLife, 1) {
		return 1
	}
	return math.Exp(-math.Ln2 * (ageDays / halfLife))
}

func refHybridScore(sim, ageDays, authority, halfLife float64) float64 {
	s := sim
	if math.IsNaN(s) {
		s = 0
	} else if s > 1 {
		s = 1
	} else if s < -1 {
		s = -1
	}
	d := refRecencyDecay(ageDays, halfLife)
	a := authority
	if math.IsNaN(a) || a <= 0 {
		a = 0
	} else if math.IsInf(a, 1) || a > 10.0 {
		a = 10.0
	}
	return 0.65*s + 0.25*d + 0.10*(a/(1.0+a))
}

func approxEqual(a, b, tol float64) bool {
	if math.IsNaN(a) && math.IsNaN(b) {
		return true
	}
	if math.IsInf(a, 1) && math.IsInf(b, 1) {
		return true
	}
	if math.IsInf(a, -1) && math.IsInf(b, -1) {
		return true
	}
	diff := math.Abs(a - b)
	scale := math.Max(1.0, math.Max(math.Abs(a), math.Abs(b)))
	return diff <= tol*scale
}

func openTestDB(t *testing.T) *sql.DB {
	t.Helper()
	prev := driver.RegisteredWASMRuntime()
	driver.RegisterWASMRuntime(newRuntimeAdapter())
	t.Cleanup(func() {
		driver.RegisterWASMRuntime(prev)
	})

	db, err := sql.Open("vibedb", filepath.Join(t.TempDir(), "ranker.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })

	if err := registerSmartRankerFunctions(db, SmartRankerWASM); err != nil {
		t.Fatalf("register functions: %v", err)
	}
	return db
}

func TestSmartRankerWASMBatchAndHostSIMDCorrectness(t *testing.T) {
	ctx := context.Background()
	mod, err := wasmext.Compile(ctx, SmartRankerWASM, wasmext.Config{})
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}
	defer func() { _ = mod.Close(ctx) }()

	runner, err := wasmext.NewBatchRunner(ctx, mod, wasmext.PoolConfig{MaxInstances: 4, Prewarm: 2})
	if err != nil {
		t.Fatalf("NewBatchRunner: %v", err)
	}
	defer runner.Close()

	// Vector SIMD intrinsics across aligned and tail dimensions.
	for _, dims := range []int{1, 3, 7, 15, 16, 33, 128, 1536} {
		a := make([]float32, dims)
		b := make([]float32, dims)
		for i := 0; i < dims; i++ {
			a[i] = float32((i%19)-9) * 0.125
			b[i] = float32((i%13)-6) * 0.25
		}

		gotDot, err := runner.EvalF32Dot(ctx, a, b)
		if err != nil || !approxEqual(float64(gotDot), float64(refDotF32(a, b)), 1e-4) {
			t.Fatalf("dot(dims=%d) = %v, want %v (err=%v)", dims, gotDot, refDotF32(a, b), err)
		}
		gotCos, err := runner.EvalF32Cosine(ctx, a, b)
		if err != nil || !approxEqual(float64(gotCos), float64(refCosineF32(a, b)), 1e-4) {
			t.Fatalf("cosine(dims=%d) = %v, want %v (err=%v)", dims, gotCos, refCosineF32(a, b), err)
		}
		gotL2, err := runner.EvalF32L2(ctx, a, b)
		if err != nil || !approxEqual(float64(gotL2), float64(refL2F32(a, b)), 1e-4) {
			t.Fatalf("l2(dims=%d) = %v, want %v (err=%v)", dims, gotL2, refL2F32(a, b), err)
		}
	}

	// Edge cases: zero vectors, NaN, Inf.
	zeros := make([]float32, 16)
	unit := make([]float32, 16)
	unit[0] = 1
	if got, err := runner.EvalF32Cosine(ctx, zeros, unit); err != nil || got != 0 {
		t.Fatalf("cosine(zero, unit) = %v (err=%v), want 0", got, err)
	}
	if got, err := runner.EvalF32Cosine(ctx, zeros, zeros); err != nil || got != 0 {
		t.Fatalf("cosine(zero, zero) = %v (err=%v), want 0", got, err)
	}
	withNaN := append([]float32(nil), unit...)
	withNaN[3] = float32(math.NaN())
	if got, err := runner.EvalF32Cosine(ctx, withNaN, unit); err != nil || got != 0 {
		t.Fatalf("cosine(NaN, unit) = %v (err=%v), want 0", got, err)
	}
	withInf := append([]float32(nil), unit...)
	withInf[2] = float32(math.Inf(1))
	if got, err := runner.EvalF32Cosine(ctx, withInf, unit); err != nil || got != 0 {
		t.Fatalf("cosine(+Inf, unit) = %v (err=%v), want 0", got, err)
	}

	// Columnar recency decay batch (f64) including multi-chunk (10,000 rows) and edge values.
	ages := make([]float64, 10000)
	decays := make([]float64, len(ages))
	for i := range ages {
		ages[i] = float64(i) * 0.1
	}
	ages[0] = -10.0
	ages[1] = 0.0
	ages[2] = math.NaN()
	ages[3] = math.Inf(1)
	ages[4] = math.Inf(-1)
	ages[5] = 30.0
	if err := runner.EvalF64Batch(ctx, ages, decays); err != nil {
		t.Fatalf("EvalF64Batch: %v", err)
	}
	for i, age := range ages {
		want := refRecencyDecay(age, refHalfLifeDays)
		if !approxEqual(decays[i], want, 1e-12) {
			t.Fatalf("recency_decay[%d](%v) = %.15g, want %.15g", i, age, decays[i], want)
		}
	}

	// Columnar similarity normalization batch (f32).
	sims := []float32{-1.5, -1.0, -0.5, 0.0, 0.5, 1.0, 1.5, float32(math.NaN()), float32(math.Inf(1)), float32(math.Inf(-1))}
	normDst := make([]float32, len(sims))
	if err := runner.EvalF32Batch(ctx, sims, normDst); err != nil {
		t.Fatalf("EvalF32Batch: %v", err)
	}
	wants := []float32{0, 0, 0.25, 0.5, 0.75, 1, 1, 0, 1, 0}
	for i, w := range wants {
		if !approxEqual(float64(normDst[i]), float64(w), 1e-6) {
			t.Fatalf("sim_norm[%d](%v) = %v, want %v", i, sims[i], normDst[i], w)
		}
	}

	// Scalar smart_rank & hybrid_boost edge cases via CallWithStack.
	smartFn, err := mod.ResolveFunc("smart_rank")
	if err != nil {
		t.Fatalf("ResolveFunc(smart_rank): %v", err)
	}
	boostFn, err := mod.ResolveFunc("hybrid_boost")
	if err != nil {
		t.Fatalf("ResolveFunc(hybrid_boost): %v", err)
	}
	inst, err := mod.NewInstance(ctx)
	if err != nil {
		t.Fatalf("NewInstance: %v", err)
	}
	defer inst.Close(ctx)

	cases := []struct {
		sim, age, auth, halfLife float64
	}{
		{1.0, 0.0, 1.0, 30.0},
		{0.85, 15.0, 3.0, 30.0},
		{-0.5, -5.0, -2.0, 30.0},
		{math.NaN(), math.NaN(), math.NaN(), 30.0},
		{math.Inf(1), math.Inf(1), math.Inf(1), 30.0},
		{math.Inf(-1), math.Inf(-1), math.Inf(-1), 30.0},
		{0.9, 10.0, 2.0, 0.0},
		{0.9, 0.0, 2.0, 0.0},
		{0.9, 10.0, 2.0, math.NaN()},
		{0.9, 10.0, 2.0, math.Inf(1)},
		{0.9, 7.0, 4.0, 7.0},
	}
	var stack [4]uint64
	for _, tc := range cases {
		if tc.halfLife == 30.0 {
			stack[0] = math.Float64bits(tc.sim)
			stack[1] = math.Float64bits(tc.age)
			stack[2] = math.Float64bits(tc.auth)
			if err := inst.CallWithStack(ctx, smartFn, stack[:3]); err != nil {
				t.Fatalf("smart_rank(%+v): %v", tc, err)
			}
			got := math.Float64frombits(stack[0])
			want := refHybridScore(tc.sim, tc.age, tc.auth, 30.0)
			if !approxEqual(got, want, 1e-12) {
				t.Fatalf("smart_rank(%+v) = %.15g, want %.15g", tc, got, want)
			}
		}
		stack[0] = math.Float64bits(tc.sim)
		stack[1] = math.Float64bits(tc.age)
		stack[2] = math.Float64bits(tc.auth)
		stack[3] = math.Float64bits(tc.halfLife)
		if err := inst.CallWithStack(ctx, boostFn, stack[:4]); err != nil {
			t.Fatalf("hybrid_boost(%+v): %v", tc, err)
		}
		got := math.Float64frombits(stack[0])
		want := refHybridScore(tc.sim, tc.age, tc.auth, tc.halfLife)
		if !approxEqual(got, want, 1e-12) {
			t.Fatalf("hybrid_boost(%+v) = %.15g, want %.15g", tc, got, want)
		}
	}
}

func TestSmartRankerSQLEndToEnd(t *testing.T) {
	db := openTestDB(t)

	// Empty table query should succeed cleanly with zero rows.
	if _, err := db.Exec(`CREATE TABLE empty_docs (id INTEGER PRIMARY KEY, age_days DOUBLE, authority DOUBLE, embedding VECTOR(4))`); err != nil {
		t.Fatalf("create empty_docs: %v", err)
	}
	rows, err := db.Query(`SELECT id, smart_rank(cosine_sim(embedding, '[1,0,0,0]'), age_days, authority) AS score FROM empty_docs ORDER BY score DESC LIMIT 5`)
	if err != nil {
		t.Fatalf("empty table query: %v", err)
	}
	if rows.Next() {
		rows.Close()
		t.Fatal("expected zero rows from empty_docs")
	}
	rows.Close()

	if err := seedDocs(db); err != nil {
		t.Fatalf("seedDocs: %v", err)
	}

	// Verify cosine_sim, vec_dot, vec_l2, recency_decay, smart_rank, hybrid_boost in SQL.
	qVec := formatVec(queryEmbedding)
	rows, err = db.Query(
		`SELECT id,
		        cosine_sim(embedding, '` + qVec + `'),
		        vec_dot(embedding, '` + qVec + `'),
		        vec_l2(embedding, '` + qVec + `'),
		        recency_decay(age_days),
		        smart_rank(cosine_sim(embedding, '` + qVec + `'), age_days, authority),
		        hybrid_boost(cosine_sim(embedding, '` + qVec + `'), age_days, authority, 7.0)
		 FROM docs ORDER BY id`)
	if err != nil {
		t.Fatalf("SQL verification query: %v", err)
	}
	defer rows.Close()

	seen := 0
	for rows.Next() {
		var id int
		var cos, dot, l2, decay, score, boost float64
		if err := rows.Scan(&id, &cos, &dot, &l2, &decay, &score, &boost); err != nil {
			t.Fatalf("Scan: %v", err)
		}
		d := sampleDocs[id-1]
		wantCos := float64(refCosineF32(d.embedding, queryEmbedding))
		wantDot := float64(refDotF32(d.embedding, queryEmbedding))
		wantL2 := float64(refL2F32(d.embedding, queryEmbedding))
		wantDecay := refRecencyDecay(d.ageDays, refHalfLifeDays)
		wantScore := refHybridScore(wantCos, d.ageDays, d.authority, refHalfLifeDays)
		wantBoost := refHybridScore(wantCos, d.ageDays, d.authority, 7.0)

		if !approxEqual(cos, wantCos, 1e-4) {
			t.Fatalf("id=%d cosine_sim = %v, want %v", id, cos, wantCos)
		}
		if !approxEqual(dot, wantDot, 1e-4) {
			t.Fatalf("id=%d vec_dot = %v, want %v", id, dot, wantDot)
		}
		if !approxEqual(l2, wantL2, 1e-4) {
			t.Fatalf("id=%d vec_l2 = %v, want %v", id, l2, wantL2)
		}
		if !approxEqual(decay, wantDecay, 1e-12) {
			t.Fatalf("id=%d recency_decay = %v, want %v", id, decay, wantDecay)
		}
		if !approxEqual(score, wantScore, 1e-4) {
			t.Fatalf("id=%d smart_rank = %v, want %v", id, score, wantScore)
		}
		if !approxEqual(boost, wantBoost, 1e-4) {
			t.Fatalf("id=%d hybrid_boost = %v, want %v", id, boost, wantBoost)
		}
		seen++
	}
	if seen != len(sampleDocs) {
		t.Fatalf("seen %d docs, want %d", seen, len(sampleDocs))
	}

	// Verify hybrid ranking promotes fresh doc #2 over 420-day-old doc #1.
	var topID int
	var topScore float64
	if err := db.QueryRow(
		`SELECT id, smart_rank(cosine_sim(embedding, '`+qVec+`'), age_days, authority) AS score
		 FROM docs ORDER BY score DESC LIMIT 1`).Scan(&topID, &topScore); err != nil {
		t.Fatalf("top hybrid query: %v", err)
	}
	if topID != 2 {
		t.Fatalf("hybrid top doc = %d (score=%v), want 2", topID, topScore)
	}

	// Verify columnar batch projection path (SELECT id, recency_decay(age_days)).
	bRows, err := db.Query(`SELECT id, recency_decay(age_days) FROM docs ORDER BY id`)
	if err != nil {
		t.Fatalf("batch recency_decay query: %v", err)
	}
	defer bRows.Close()
	bCount := 0
	for bRows.Next() {
		var id int
		var decay float64
		if err := bRows.Scan(&id, &decay); err != nil {
			t.Fatalf("Scan batch row: %v", err)
		}
		want := refRecencyDecay(sampleDocs[id-1].ageDays, refHalfLifeDays)
		if !approxEqual(decay, want, 1e-12) {
			t.Fatalf("batch id=%d recency_decay = %.15g, want %.15g", id, decay, want)
		}
		bCount++
	}
	if bCount != len(sampleDocs) {
		t.Fatalf("batch row count = %d, want %d", bCount, len(sampleDocs))
	}

	// Verify NULL propagation (STRICT default).
	var nullScore sql.NullFloat64
	if err := db.QueryRow(`SELECT recency_decay(NULL)`).Scan(&nullScore); err != nil {
		t.Fatalf("recency_decay(NULL): %v", err)
	}
	if nullScore.Valid {
		t.Fatalf("recency_decay(NULL) = %+v, want NULL", nullScore)
	}
}

func TestSmartRankerWarmZeroAllocBatch(t *testing.T) {
	ctx := context.Background()
	mod, err := wasmext.Compile(ctx, SmartRankerWASM, wasmext.Config{})
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}
	defer func() { _ = mod.Close(ctx) }()

	runner, err := wasmext.NewBatchRunner(ctx, mod, wasmext.PoolConfig{MaxInstances: 4, Prewarm: 2})
	if err != nil {
		t.Fatalf("NewBatchRunner: %v", err)
	}
	defer runner.Close()

	ages := make([]float64, 1024)
	dst := make([]float64, 1024)
	for i := range ages {
		ages[i] = float64(i) * 0.25
	}
	if err := runner.EvalF64Batch(ctx, ages, dst); err != nil {
		t.Fatalf("warmup batch: %v", err)
	}
	allocs := testing.AllocsPerRun(50, func() {
		if err := runner.EvalF64Batch(ctx, ages, dst); err != nil {
			panic(err)
		}
	})
	if allocs != 0 {
		t.Fatalf("warm EvalF64Batch allocated %.1f allocs/op, want 0", allocs)
	}
}

var benchSinkF64 float64

func BenchmarkRecencyDecayBatch_1024(b *testing.B) {
	ctx := context.Background()
	mod, err := wasmext.Compile(ctx, SmartRankerWASM, wasmext.Config{})
	if err != nil {
		b.Fatal(err)
	}
	defer func() { _ = mod.Close(ctx) }()

	runner, err := wasmext.NewBatchRunner(ctx, mod, wasmext.PoolConfig{MaxInstances: 4, Prewarm: 2})
	if err != nil {
		b.Fatal(err)
	}
	defer runner.Close()

	const rows = 1024
	ages := make([]float64, rows)
	dst := make([]float64, rows)
	for i := range ages {
		ages[i] = float64(i) * 0.25
	}
	if err := runner.EvalF64Batch(ctx, ages, dst); err != nil {
		b.Fatal(err)
	}

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if err := runner.EvalF64Batch(ctx, ages, dst); err != nil {
			b.Fatal(err)
		}
	}
	b.ReportMetric(float64(b.Elapsed().Nanoseconds())/float64(b.N*rows), "ns/row")
	benchSinkF64 = dst[rows-1]
}

func BenchmarkRecencyDecayScalar_1024(b *testing.B) {
	ctx := context.Background()
	mod, err := wasmext.Compile(ctx, SmartRankerWASM, wasmext.Config{})
	if err != nil {
		b.Fatal(err)
	}
	defer func() { _ = mod.Close(ctx) }()

	fn, err := mod.ResolveFunc("recency_decay")
	if err != nil {
		b.Fatal(err)
	}
	inst, err := mod.NewInstance(ctx)
	if err != nil {
		b.Fatal(err)
	}
	defer inst.Close(ctx)

	const rows = 1024
	ages := make([]float64, rows)
	dst := make([]float64, rows)
	for i := range ages {
		ages[i] = float64(i) * 0.25
	}
	if _, err := inst.CallF64(ctx, fn, ages[0]); err != nil {
		b.Fatal(err)
	}

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		for j := 0; j < rows; j++ {
			v, err := inst.CallF64(ctx, fn, ages[j])
			if err != nil {
				b.Fatal(err)
			}
			dst[j] = v
		}
	}
	b.ReportMetric(float64(b.Elapsed().Nanoseconds())/float64(b.N*rows), "ns/row")
	benchSinkF64 = dst[rows-1]
}

func BenchmarkCosineHostSIMD_1536(b *testing.B) {
	ctx := context.Background()
	mod, err := wasmext.Compile(ctx, SmartRankerWASM, wasmext.Config{})
	if err != nil {
		b.Fatal(err)
	}
	defer func() { _ = mod.Close(ctx) }()

	runner, err := wasmext.NewBatchRunner(ctx, mod, wasmext.PoolConfig{MaxInstances: 4, Prewarm: 2})
	if err != nil {
		b.Fatal(err)
	}
	defer runner.Close()

	const dims = 1536
	va := make([]float32, dims)
	vb := make([]float32, dims)
	for i := 0; i < dims; i++ {
		va[i] = float32((i%19)-9) * 0.125
		vb[i] = float32((i%13)-6) * 0.25
	}
	var out float32
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		v, err := runner.EvalF32Cosine(ctx, va, vb)
		if err != nil {
			b.Fatal(err)
		}
		out = v
	}
	b.ReportMetric(float64(b.Elapsed().Nanoseconds())/float64(b.N*dims), "ns/dim")
	benchSinkF64 = float64(out)
}
