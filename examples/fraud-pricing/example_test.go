package main

import (
	"context"
	"database/sql"
	"math"
	"path/filepath"
	"testing"

	wasmext "github.com/thesyncim/vibedb-wasm"
)

func openTestDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := sql.Open("vibedb", filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func TestFraudPricingEdgeCasesAndNulls(t *testing.T) {
	db := openTestDB(t)
	if err := registerPolicy(db, policyV1WASM, false); err != nil {
		t.Fatalf("registerPolicy v1: %v", err)
	}

	// Negative, zero, and huge amounts for tiered_fee_cents.
	var feeNeg, feeZero, feeHuge int64
	if err := db.QueryRow(`SELECT tiered_fee_cents(-5000), tiered_fee_cents(0), tiered_fee_cents(9000000000000000000)`).
		Scan(&feeNeg, &feeZero, &feeHuge); err != nil {
		t.Fatalf("tiered_fee_cents edges: %v", err)
	}
	if feeNeg != 0 || feeZero != 0 || feeHuge != 25000 {
		t.Fatalf("tiered_fee_cents edges = (%d, %d, %d), want (0, 0, 25000)", feeNeg, feeZero, feeHuge)
	}

	// Risk clamping bounds [0, 10000] and negative/huge inputs.
	var rLow, rHigh, rNegAmt int64
	if err := db.QueryRow(`SELECT risk_score_bps(0, 0), risk_score_bps(9000000000000000000, 100000), risk_score_bps(-100, -5)`).
		Scan(&rLow, &rHigh, &rNegAmt); err != nil {
		t.Fatalf("risk_score_bps edges: %v", err)
	}
	if rLow != 0 || rHigh != 10000 || rNegAmt != 0 {
		t.Fatalf("risk_score_bps edges = (%d, %d, %d), want (0, 10000, 0)", rLow, rHigh, rNegAmt)
	}

	// ewma_anomaly_score safe stddev <= 0 and clamping to [-10, 10].
	var zZeroStd, zNegStd, zHi, zLo, zBatch float64
	if err := db.QueryRow(`SELECT ewma_anomaly_score(100.0, 50.0, 0.0), ewma_anomaly_score(100.0, 50.0, -2.0), ewma_anomaly_score(9999.0, 0.0, 1.0), ewma_anomaly_score(-9999.0, 0.0, 1.0), amount_anomaly_z(240.0)`).
		Scan(&zZeroStd, &zNegStd, &zHi, &zLo, &zBatch); err != nil {
		t.Fatalf("ewma_anomaly_score edges: %v", err)
	}
	if zZeroStd != 0 || zNegStd != 0 || zHi != 10 || zLo != -10 || math.Abs(zBatch) > 1e-9 {
		t.Fatalf("anomaly edges = (%v, %v, %v, %v, %v)", zZeroStd, zNegStd, zHi, zLo, zBatch)
	}

	// NULL propagation via STRICT.
	var nRisk, nFee sql.NullInt64
	var nZ sql.NullFloat64
	if err := db.QueryRow(`SELECT risk_score_bps(NULL, 5), tiered_fee_cents(NULL), ewma_anomaly_score(NULL, 1.0, 2.0)`).
		Scan(&nRisk, &nFee, &nZ); err != nil {
		t.Fatalf("NULL propagation: %v", err)
	}
	if nRisk.Valid || nFee.Valid || nZ.Valid {
		t.Fatalf("expected NULL results, got (%+v, %+v, %+v)", nRisk, nFee, nZ)
	}
}

func TestFraudPricingHotSwapDelta(t *testing.T) {
	db := openTestDB(t)
	if err := seedPayments(db); err != nil {
		t.Fatalf("seedPayments: %v", err)
	}
	if err := registerPolicy(db, policyV1WASM, false); err != nil {
		t.Fatalf("registerPolicy v1: %v", err)
	}
	v1Rows, v1Sum, err := evaluate(db)
	if err != nil {
		t.Fatalf("evaluate v1: %v", err)
	}

	if err := registerPolicy(db, policyV2WASM, true); err != nil {
		t.Fatalf("registerPolicy v2: %v", err)
	}
	v2Rows, v2Sum, err := evaluate(db)
	if err != nil {
		t.Fatalf("evaluate v2: %v", err)
	}

	if len(v1Rows) != len(v2Rows) || len(v1Rows) != len(samplePayments) {
		t.Fatalf("row counts mismatch: v1=%d v2=%d", len(v1Rows), len(v2Rows))
	}
	if v2Sum.totalFee <= v1Sum.totalFee {
		t.Fatalf("expected v2 totalFee (%d) > v1 totalFee (%d)", v2Sum.totalFee, v1Sum.totalFee)
	}
	if v2Sum.avgRiskBps <= v1Sum.avgRiskBps {
		t.Fatalf("expected v2 avgRiskBps (%v) > v1 avgRiskBps (%v)", v2Sum.avgRiskBps, v1Sum.avgRiskBps)
	}

	decisionChanges := 0
	for i := range v1Rows {
		if v1Rows[i].decision != v2Rows[i].decision {
			decisionChanges++
		}
	}
	if decisionChanges == 0 {
		t.Fatal("expected at least one triage decision change after v1 -> v2 policy hot-swap")
	}

	// Verify batch vs scalar parity against raw guest exports.
	ctx := context.Background()
	mod, err := wasmext.Compile(ctx, policyV1WASM, wasmext.Config{})
	if err != nil {
		t.Fatalf("compile v1 for parity: %v", err)
	}
	defer func() { _ = mod.Close(ctx) }()
	br, err := wasmext.NewBatchRunner(ctx, mod, wasmext.PoolConfig{MaxInstances: 2, Prewarm: 1})
	if err != nil {
		t.Fatalf("NewBatchRunner: %v", err)
	}
	defer br.Close()

	amts := make([]int64, len(samplePayments))
	vels := make([]int64, len(samplePayments))
	batchRisks := make([]int64, len(samplePayments))
	batchFees := make([]int64, len(samplePayments))
	for i, p := range samplePayments {
		amts[i] = p.amountCents
		vels[i] = p.velocity24h
	}
	if err := br.EvalI64BinaryBatch(ctx, amts, vels, batchRisks); err != nil {
		t.Fatalf("EvalI64BinaryBatch: %v", err)
	}
	if err := br.EvalI64Batch(ctx, amts, batchFees); err != nil {
		t.Fatalf("EvalI64Batch: %v", err)
	}
	for i := range samplePayments {
		if batchRisks[i] != v1Rows[i].riskBps {
			t.Fatalf("id=%d batch risk=%d != sql risk=%d", v1Rows[i].id, batchRisks[i], v1Rows[i].riskBps)
		}
		if batchFees[i] != v1Rows[i].feeCents {
			t.Fatalf("id=%d batch fee=%d != sql fee=%d", v1Rows[i].id, batchFees[i], v1Rows[i].feeCents)
		}
	}
}

const benchRows = 1024

func setupBenchRunner(b *testing.B) (*wasmext.Module, *wasmext.BatchRunner, []int64, []int64, []int64) {
	b.Helper()
	ctx := context.Background()
	mod, err := wasmext.Compile(ctx, policyV1WASM, wasmext.Config{})
	if err != nil {
		b.Fatalf("compile: %v", err)
	}
	br, err := wasmext.NewBatchRunner(ctx, mod, wasmext.PoolConfig{MaxInstances: 4, Prewarm: 2})
	if err != nil {
		_ = mod.Close(ctx)
		b.Fatalf("NewBatchRunner: %v", err)
	}
	amts := make([]int64, benchRows)
	vels := make([]int64, benchRows)
	dst := make([]int64, benchRows)
	for i := range benchRows {
		amts[i] = int64((i%500)+1) * 250
		vels[i] = int64(i%16) + 1
	}
	return mod, br, amts, vels, dst
}

func BenchmarkRiskScoreBatch(b *testing.B) {
	mod, br, amts, vels, dst := setupBenchRunner(b)
	defer func() { _ = mod.Close(context.Background()) }()
	defer br.Close()
	ctx := context.Background()

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		if err := br.EvalI64BinaryBatch(ctx, amts, vels, dst); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkRiskScoreScalar(b *testing.B) {
	mod, _, amts, vels, dst := setupBenchRunner(b)
	defer func() { _ = mod.Close(context.Background()) }()
	ctx := context.Background()
	fn, err := mod.ResolveFunc("risk_score_bps")
	if err != nil {
		b.Fatal(err)
	}
	pool, err := wasmext.NewInstancePool(ctx, mod, wasmext.PoolConfig{MaxInstances: 4, Prewarm: 2})
	if err != nil {
		b.Fatal(err)
	}
	defer pool.Close()

	var stack [2]uint64
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		inst, err := pool.Acquire(ctx)
		if err != nil {
			b.Fatal(err)
		}
		for i := range benchRows {
			stack[0] = uint64(amts[i])
			stack[1] = uint64(vels[i])
			if err := inst.CallWithStack(ctx, fn, stack[:]); err != nil {
				pool.Release(inst)
				b.Fatal(err)
			}
			dst[i] = int64(stack[0])
		}
		pool.Release(inst)
	}
}

func BenchmarkTieredFeeBatch(b *testing.B) {
	mod, br, amts, _, dst := setupBenchRunner(b)
	defer func() { _ = mod.Close(context.Background()) }()
	defer br.Close()
	ctx := context.Background()

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		if err := br.EvalI64Batch(ctx, amts, dst); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkTieredFeeScalar(b *testing.B) {
	mod, _, amts, _, dst := setupBenchRunner(b)
	defer func() { _ = mod.Close(context.Background()) }()
	ctx := context.Background()
	fn, err := mod.ResolveFunc("tiered_fee_cents")
	if err != nil {
		b.Fatal(err)
	}
	pool, err := wasmext.NewInstancePool(ctx, mod, wasmext.PoolConfig{MaxInstances: 4, Prewarm: 2})
	if err != nil {
		b.Fatal(err)
	}
	defer pool.Close()

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		inst, err := pool.Acquire(ctx)
		if err != nil {
			b.Fatal(err)
		}
		for i := range benchRows {
			v, err := inst.CallI64(ctx, fn, amts[i])
			if err != nil {
				pool.Release(inst)
				b.Fatal(err)
			}
			dst[i] = v
		}
		pool.Release(inst)
	}
}
