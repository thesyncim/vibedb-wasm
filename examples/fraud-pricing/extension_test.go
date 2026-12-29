package main

import (
	"context"
	"math"
	"testing"

	wasmext "github.com/thesyncim/vibedb-wasm"
)

func TestFraudPricingExtensionAndParallelAggregate(t *testing.T) {
	ctx := context.Background()
	ext, err := wasmext.LoadExtension(ctx, policyV1WASM, wasmext.Config{DisableWASI: true}, wasmext.PoolConfig{MaxInstances: 4, Prewarm: 2})
	if err != nil {
		t.Fatalf("LoadExtension: %v", err)
	}
	defer ext.Close(ctx)

	if ext.Info().Name != "fraud-pricing" || len(ext.Ops()) != 5 {
		t.Fatalf("unexpected manifest: %+v ops=%d", ext.Info(), len(ext.Ops()))
	}

	riskOp, _ := ext.Op("risk_score_bps")
	aggOp, _ := ext.Op("weighted_risk_avg")

	amts := make([]int64, len(samplePayments))
	vels := make([]int64, len(samplePayments))
	risks := make([]int64, len(samplePayments))
	for i, p := range samplePayments {
		amts[i] = p.amountCents
		vels[i] = p.velocity24h
	}
	if err := riskOp.EvalI64Binary(ctx, amts, vels, risks); err != nil {
		t.Fatalf("EvalI64Binary: %v", err)
	}

	// Parallel aggregate across two shards must equal single-shard total.
	s1, err := aggOp.NewAggregate(ctx)
	if err != nil {
		t.Fatalf("NewAggregate s1: %v", err)
	}
	s2, err := aggOp.NewAggregate(ctx)
	if err != nil {
		t.Fatalf("NewAggregate s2: %v", err)
	}
	var b1, b2 wasmext.Batch
	mid := len(amts) / 2
	b1.AddI64(risks[:mid])
	b1.AddI64(amts[:mid])
	b2.AddI64(risks[mid:])
	b2.AddI64(amts[mid:])
	if err := s1.Step(ctx, &b1); err != nil {
		t.Fatalf("s1.Step: %v", err)
	}
	if err := s2.Step(ctx, &b2); err != nil {
		t.Fatalf("s2.Step: %v", err)
	}
	if err := s1.Merge(ctx, s2); err != nil {
		t.Fatalf("s1.Merge: %v", err)
	}
	gotVal, err := s1.Finalize(ctx)
	if err != nil {
		t.Fatalf("Finalize: %v", err)
	}
	var wSum, wTot float64
	for i := range amts {
		if amts[i] > 0 {
			wSum += float64(risks[i]) * float64(amts[i])
			wTot += float64(amts[i])
		}
	}
	want := wSum / wTot
	if math.Abs(gotVal.F64-want) > 1e-6 {
		t.Fatalf("weighted_risk_avg = %v, want %v", gotVal.F64, want)
	}

	// Warm zero-alloc check on EvalI64Binary.
	allocs := testing.AllocsPerRun(50, func() {
		if err := riskOp.EvalI64Binary(ctx, amts, vels, risks); err != nil {
			panic(err)
		}
	})
	if allocs != 0 {
		t.Fatalf("EvalI64Binary allocated %.1f allocs/op, want 0", allocs)
	}
}
