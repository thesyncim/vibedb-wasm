package main

import (
	"context"
	"strings"
	"testing"

	wasmext "github.com/thesyncim/vibedb-wasm"
)

func loadEventRouter(t testing.TB) *wasmext.Extension {
	t.Helper()
	ctx := context.Background()
	ext, err := wasmext.LoadExtension(ctx, eventRouterWASM, wasmext.Config{
		DisableWASI:     true,
		DisableHostSIMD: true,
		HostCaps:        []wasmext.HostCap{defaultTenantPolicies()},
	}, wasmext.PoolConfig{MaxInstances: 4, Prewarm: 2})
	if err != nil {
		t.Fatalf("LoadExtension: %v", err)
	}
	t.Cleanup(func() { _ = ext.Close(ctx) })
	return ext
}

func TestEventRouterEndToEnd(t *testing.T) {
	ctx := context.Background()
	ext := loadEventRouter(t)

	if ext.Info().Name != "event-router" || len(ext.Ops()) != 4 {
		t.Fatalf("unexpected manifest: %+v ops=%d", ext.Info(), len(ext.Ops()))
	}

	// 1. JSON enrich + broadcast env + structured UTF-8 error on invalid JSON.
	enrichOp, _ := ext.Op("enrich_event")
	ev1 := `{"service":"billing","tags":["core","eu"]}`
	ev2 := `{}`
	var in, out wasmext.Batch
	in.AddJSON([]byte(ev1+ev2), []uint32{0, uint32(len(ev1)), uint32(len(ev1) + len(ev2))})
	in.AddConstText("prod")
	if err := enrichOp.EvalBatch(ctx, &in, &out); err != nil {
		t.Fatalf("enrich_event batch: %v", err)
	}
	want0 := `{"service":"billing","tags":["core","eu"],"env":"prod","tier":"critical","sla_ms":50}`
	want1 := `{"env":"prod","tier":"critical","sla_ms":50}`
	if out.RowValue(0, 0).Text() != want0 || out.RowValue(0, 1).Text() != want1 {
		t.Fatalf("enrich mismatch:\n got0=%s\n got1=%s", out.RowValue(0, 0).Text(), out.RowValue(0, 1).Text())
	}
	if _, err := enrichOp.Call(ctx, wasmext.JSONVal("not-json"), wasmext.TextVal("dev")); err == nil || !strings.Contains(err.Error(), "invalid JSON event") {
		t.Fatalf("expected structured invalid JSON error, got %v", err)
	}

	// 2. HostCap tenant authz.
	authOp, _ := ext.Op("authorize_tenant")
	checks := []struct {
		key, action string
		want        bool
	}{
		{"key_admin", "drop", true},
		{"key_ingest", "read", true},
		{"key_ingest", "ingest", true},
		{"key_ingest", "delete", false},
		{"key_reader", "ingest", false},
		{"unknown", "read", false},
	}
	for _, tc := range checks {
		got, err := authOp.Call(ctx, wasmext.TextVal(tc.key), wasmext.TextVal(tc.action))
		if err != nil || got.Bool != tc.want {
			t.Fatalf("authorize_tenant(%q, %q) = %v (err=%v), want %v", tc.key, tc.action, got.Bool, err, tc.want)
		}
	}

	// 3. Table-valued explode_tags with RowMap.
	tagOp, _ := ext.Op("explode_tags")
	var tvfIn, tvfOut wasmext.Batch
	tvfIn.AddJSON([]byte(ev1+ev2), []uint32{0, uint32(len(ev1)), uint32(len(ev1) + len(ev2))})
	if err := tagOp.EvalBatch(ctx, &tvfIn, &tvfOut); err != nil {
		t.Fatalf("explode_tags: %v", err)
	}
	if tvfOut.RowCount != 2 || tvfOut.RowValue(0, 0).Text() != "core" || tvfOut.RowValue(1, 0).F64 != 1.0 ||
		tvfOut.RowValue(0, 1).Text() != "eu" || tvfOut.RowValue(1, 1).F64 != 0.5 {
		t.Fatalf("unexpected explode_tags output: count=%d", tvfOut.RowCount)
	}

	// 4. Parallel SLA aggregate with Merge equivalence.
	slaOp, _ := ext.Op("sla_compliance_pct")
	a1, _ := slaOp.NewAggregate(ctx)
	a2, _ := slaOp.NewAggregate(ctx)
	var b1, b2 wasmext.Batch
	b1.AddI64([]int64{10, 40, 80})
	b1.AddConstI64(50)
	b2.AddI64([]int64{50, 90})
	b2.AddConstI64(50)
	if err := a1.Step(ctx, &b1); err != nil {
		t.Fatalf("a1.Step: %v", err)
	}
	if err := a2.Step(ctx, &b2); err != nil {
		t.Fatalf("a2.Step: %v", err)
	}
	if err := a1.Merge(ctx, a2); err != nil {
		t.Fatalf("a1.Merge: %v", err)
	}
	pct, err := a1.Finalize(ctx)
	if err != nil || pct.F64 != 60.0 {
		t.Fatalf("sla_compliance_pct = %v (err=%v), want 60.0", pct.F64, err)
	}
}

func BenchmarkEnrichEventBatch64(b *testing.B) {
	ext := loadEventRouter(b)
	op, _ := ext.Op("enrich_event")
	const ev = `{"service":"checkout","tags":["payments","eu"]}`
	var data []byte
	offs := make([]uint32, 65)
	for i := 0; i < 64; i++ {
		offs[i] = uint32(len(data))
		data = append(data, ev...)
	}
	offs[64] = uint32(len(data))
	var in, out wasmext.Batch
	in.AddJSON(data, offs)
	in.AddConstText("prod")
	ctx := context.Background()
	if err := op.EvalBatch(ctx, &in, &out); err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	b.SetBytes(int64(len(data)))
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if err := op.EvalBatch(ctx, &in, &out); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkAuthorizeTenantHostCap(b *testing.B) {
	ext := loadEventRouter(b)
	op, _ := ext.Op("authorize_tenant")
	var in, out wasmext.Batch
	in.AddConstText("key_ingest")
	in.AddConstText("ingest")
	in.RowCount = 1
	ctx := context.Background()
	if err := op.EvalBatch(ctx, &in, &out); err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if err := op.EvalBatch(ctx, &in, &out); err != nil {
			b.Fatal(err)
		}
	}
}
