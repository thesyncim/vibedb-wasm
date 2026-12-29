package main

import (
	"context"
	_ "embed"
	"fmt"
	"log"

	wasmext "github.com/thesyncim/vibedb-wasm"
)

//go:embed event_router.wasm
var eventRouterWASM []byte

func defaultTenantPolicies() wasmext.HostCap {
	return wasmext.StaticKV("tenant_policy", map[string]string{
		"key_admin":  "admin",
		"key_ingest": "read,ingest",
		"key_reader": "read",
	})
}

func main() {
	ctx := context.Background()
	ext, err := wasmext.LoadExtension(ctx, eventRouterWASM, wasmext.Config{
		DisableWASI: true,
		HostCaps:    []wasmext.HostCap{defaultTenantPolicies()},
	}, wasmext.PoolConfig{MaxInstances: 4, Prewarm: 2})
	if err != nil {
		log.Fatalf("LoadExtension: %v", err)
	}
	defer ext.Close(ctx)

	fmt.Printf("Loaded event_router.wasm (%d B): %s v%s\n", len(eventRouterWASM), ext.Info().Name, ext.Info().Version)
	for _, op := range ext.Ops() {
		fmt.Printf("  - %-20s [%s] %s\n", op.Name(), op.Kind(), op.Info().Doc)
	}

	// 1. JSON enrichment with broadcast env constant.
	enrichOp, _ := ext.Op("enrich_event")
	ev := `{"service":"checkout","tags":["payments","critical","eu"]}`
	out, err := enrichOp.Call(ctx, wasmext.JSONVal(ev), wasmext.TextVal("prod"))
	if err != nil {
		log.Fatalf("enrich_event: %v", err)
	}
	fmt.Printf("\nenrich_event: %s\n", out.Text())

	// 2. HostCap authorization.
	authOp, _ := ext.Op("authorize_tenant")
	for _, tc := range []struct{ key, action string }{
		{"key_admin", "delete"},
		{"key_ingest", "ingest"},
		{"key_reader", "ingest"},
		{"key_unknown", "read"},
	} {
		ok, err := authOp.Call(ctx, wasmext.TextVal(tc.key), wasmext.TextVal(tc.action))
		if err != nil {
			log.Fatalf("authorize_tenant: %v", err)
		}
		fmt.Printf("authorize_tenant(%s, %s) = %v\n", tc.key, tc.action, ok.Bool)
	}

	// 3. Table-valued function expanding JSON tags.
	tagOp, _ := ext.Op("explode_tags")
	var in, tagsOut wasmext.Batch
	in.AddJSON([]byte(ev), []uint32{0, uint32(len(ev))})
	if err := tagOp.EvalBatch(ctx, &in, &tagsOut); err != nil {
		log.Fatalf("explode_tags: %v", err)
	}
	fmt.Println("\nexplode_tags:")
	for r := 0; r < tagsOut.RowCount; r++ {
		fmt.Printf("  tag=%-10s weight=%.2f (input row %d)\n",
			tagsOut.RowValue(0, r).Text(), tagsOut.RowValue(1, r).F64, tagsOut.RowMap[r])
	}

	// 4. Parallel mergeable SLA compliance aggregate.
	slaOp, _ := ext.Op("sla_compliance_pct")
	agg, err := slaOp.NewAggregate(ctx)
	if err != nil {
		log.Fatalf("NewAggregate: %v", err)
	}
	var ab wasmext.Batch
	ab.AddI64([]int64{12, 48, 75, 30, 50})
	ab.AddConstI64(50)
	if err := agg.Step(ctx, &ab); err != nil {
		log.Fatalf("agg.Step: %v", err)
	}
	pct, err := agg.Finalize(ctx)
	if err != nil {
		log.Fatalf("agg.Finalize: %v", err)
	}
	fmt.Printf("\nsla_compliance_pct = %.1f%%\n", pct.F64)
}
