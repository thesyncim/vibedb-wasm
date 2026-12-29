package main

import (
	"context"
	"math"
	"testing"

	wasmext "github.com/thesyncim/vibedb-wasm"
)

func TestSmartRankerExtensionMultiArgHostSIMD(t *testing.T) {
	ctx := context.Background()
	ext, err := wasmext.LoadExtension(ctx, SmartRankerWASM, wasmext.Config{DisableWASI: true}, wasmext.PoolConfig{MaxInstances: 4, Prewarm: 2})
	if err != nil {
		t.Fatalf("LoadExtension: %v", err)
	}
	defer ext.Close(ctx)

	if ext.Info().Name != "smart-ranker" || len(ext.Ops()) != 6 {
		t.Fatalf("unexpected manifest: %+v ops=%d", ext.Info(), len(ext.Ops()))
	}

	cosOp, _ := ext.Op("cosine_sim")
	rankOp, _ := ext.Op("hybrid_rank")

	va := []float32{1, 2, 3, 4}
	vb := []float32{2, 4, 6, 8}
	gotCos, err := cosOp.EvalVecPairF32(ctx, va, vb)
	if err != nil || math.Abs(float64(gotCos)-1.0) > 1e-5 {
		t.Fatalf("cosine_sim = %v (err=%v), want 1.0", gotCos, err)
	}

	// Single 5-arg call fuses host-SIMD cosine + recency decay + authority boost.
	score, err := rankOp.Call(ctx,
		wasmext.VecF32Val(va),
		wasmext.VecF32Val(vb),
		wasmext.F64Val(30.0),
		wasmext.F64Val(1.0),
		wasmext.F64Val(30.0),
	)
	if err != nil {
		t.Fatalf("hybrid_rank: %v", err)
	}
	want := 0.65*1.0 + 0.25*0.5 + 0.10*0.5
	if math.Abs(score.F64-want) > 1e-5 {
		t.Fatalf("hybrid_rank = %v, want %v", score.F64, want)
	}

	// Warm zero-alloc check on EvalVecPairF32.
	allocs := testing.AllocsPerRun(50, func() {
		if _, err := cosOp.EvalVecPairF32(ctx, va, vb); err != nil {
			panic(err)
		}
	})
	if allocs != 0 {
		t.Fatalf("EvalVecPairF32 allocated %.1f allocs/op, want 0", allocs)
	}
}
