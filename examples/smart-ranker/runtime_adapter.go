package main

import (
	"context"
	_ "embed"

	wasmext "github.com/thesyncim/vibedb-wasm"
	"github.com/thesyncim/vibedb/sql/driver"
)

// SmartRankerWASM is the prebuilt TinyGo WebAssembly SIMD module compiled from
// ./guest via ./build.sh.
//
//go:embed smart_ranker.wasm
var SmartRankerWASM []byte

// runtimeAdapter bridges github.com/thesyncim/vibedb-wasm to VibeDB's
// driver.WASMRuntime interface. This local adapter can be replaced by a single
// blank import (_ "github.com/thesyncim/vibedb-wasm/vibedbdriver") once
// vibedbdriver is available.
type runtimeAdapter struct{}

var _ driver.WASMRuntime = runtimeAdapter{}

func newRuntimeAdapter() driver.WASMRuntime {
	return runtimeAdapter{}
}

func (runtimeAdapter) Compile(ctx context.Context, wasmBytes []byte, cfg driver.WASMRuntimeConfig) (driver.WASMModule, error) {
	mod, err := wasmext.Compile(ctx, wasmBytes, wasmext.Config{
		MaxMemoryPages: cfg.MaxMemoryPages,
	})
	if err != nil {
		return nil, err
	}
	return &moduleAdapter{mod: mod}, nil
}

type moduleAdapter struct {
	mod *wasmext.Module
}

func (m *moduleAdapter) ResolveFunc(name string) (int, int, bool) {
	h, err := m.mod.ResolveFunc(name)
	if err != nil || !h.Valid() {
		return 0, 0, false
	}
	return h.NumParams(), h.NumResults(), true
}

func (m *moduleAdapter) HasBatchExport(symbol string) bool {
	h, err := m.mod.ResolveFunc(symbol)
	return err == nil && h.Valid()
}

func (m *moduleAdapter) NewBatchRunner(ctx context.Context, cfg driver.WASMRuntimeConfig) (driver.WASMBatchRunner, error) {
	r, err := wasmext.NewBatchRunner(ctx, m.mod, wasmext.PoolConfig{
		MaxInstances: cfg.MaxInstances,
		Prewarm:      cfg.Prewarm,
	})
	if err != nil {
		return nil, err
	}
	return &batchRunnerAdapter{runner: r, handles: r.Handles()}, nil
}

func (m *moduleAdapter) NewScalarRunner(ctx context.Context, symbol string, cfg driver.WASMRuntimeConfig) (driver.WASMScalarRunner, error) {
	fn, err := m.mod.ResolveFunc(symbol)
	if err != nil {
		return nil, err
	}
	pool, err := wasmext.NewInstancePool(ctx, m.mod, wasmext.PoolConfig{
		MaxInstances: cfg.MaxInstances,
		Prewarm:      cfg.Prewarm,
	})
	if err != nil {
		return nil, err
	}
	return &scalarRunnerAdapter{pool: pool, fn: fn}, nil
}

func (m *moduleAdapter) Close(ctx context.Context) error {
	return m.mod.Close(ctx)
}

type batchRunnerAdapter struct {
	runner  *wasmext.BatchRunner
	handles wasmext.BatchHandles
}

func (b *batchRunnerAdapter) HasExport(symbol string) bool {
	switch symbol {
	case wasmext.ExportEvalI64Batch:
		return b.handles.EvalI64.Valid()
	case wasmext.ExportEvalF64Batch:
		return b.handles.EvalF64.Valid()
	case wasmext.ExportEvalF32Batch:
		return b.handles.EvalF32.Valid()
	case wasmext.ExportEvalI64BinaryBatch:
		return b.handles.EvalI64Binary.Valid()
	case wasmext.ExportEvalBytesBatch:
		return b.handles.EvalBytes.Valid()
	case wasmext.ExportEvalF32Dot:
		return b.handles.EvalF32Dot.Valid()
	case wasmext.ExportEvalF32Cosine:
		return b.handles.EvalF32Cosine.Valid()
	case wasmext.ExportEvalF32L2:
		return b.handles.EvalF32L2.Valid()
	default:
		return false
	}
}

func (b *batchRunnerAdapter) EvalI64Batch(ctx context.Context, in, dst []int64) error {
	return b.runner.EvalI64Batch(ctx, in, dst)
}

func (b *batchRunnerAdapter) EvalF64Batch(ctx context.Context, in, dst []float64) error {
	return b.runner.EvalF64Batch(ctx, in, dst)
}

func (b *batchRunnerAdapter) EvalF32Batch(ctx context.Context, in, dst []float32) error {
	return b.runner.EvalF32Batch(ctx, in, dst)
}

func (b *batchRunnerAdapter) EvalI64BinaryBatch(ctx context.Context, a, bb, dst []int64) error {
	return b.runner.EvalI64BinaryBatch(ctx, a, bb, dst)
}

func (b *batchRunnerAdapter) EvalBytesBatch(ctx context.Context, inData []byte, inOffsets []uint32, dstData []byte, dstOffsets []uint32) ([]byte, []uint32, error) {
	return b.runner.EvalBytesBatch(ctx, inData, inOffsets, dstData, dstOffsets)
}

func (b *batchRunnerAdapter) EvalF32Dot(ctx context.Context, a, bb []float32) (float32, error) {
	return b.runner.EvalF32Dot(ctx, a, bb)
}

func (b *batchRunnerAdapter) EvalF32Cosine(ctx context.Context, a, bb []float32) (float32, error) {
	return b.runner.EvalF32Cosine(ctx, a, bb)
}

func (b *batchRunnerAdapter) EvalF32L2(ctx context.Context, a, bb []float32) (float32, error) {
	return b.runner.EvalF32L2(ctx, a, bb)
}

func (b *batchRunnerAdapter) Close() {
	b.runner.Close()
}

type scalarRunnerAdapter struct {
	pool *wasmext.InstancePool
	fn   wasmext.FuncHandle
}

func (s *scalarRunnerAdapter) CallI64(ctx context.Context, a0 int64) (int64, error) {
	inst, err := s.pool.Acquire(ctx)
	if err != nil {
		return 0, err
	}
	res, err := inst.CallI64(ctx, s.fn, a0)
	s.pool.Release(inst)
	return res, err
}

func (s *scalarRunnerAdapter) CallF64(ctx context.Context, a0 float64) (float64, error) {
	inst, err := s.pool.Acquire(ctx)
	if err != nil {
		return 0, err
	}
	res, err := inst.CallF64(ctx, s.fn, a0)
	s.pool.Release(inst)
	return res, err
}

func (s *scalarRunnerAdapter) CallI32(ctx context.Context, a0 int32) (int32, error) {
	inst, err := s.pool.Acquire(ctx)
	if err != nil {
		return 0, err
	}
	res, err := inst.CallI32(ctx, s.fn, a0)
	s.pool.Release(inst)
	return res, err
}

func (s *scalarRunnerAdapter) CallWithStack(ctx context.Context, stack []uint64) error {
	inst, err := s.pool.Acquire(ctx)
	if err != nil {
		return err
	}
	err = inst.CallWithStack(ctx, s.fn, stack)
	s.pool.Release(inst)
	return err
}

func (s *scalarRunnerAdapter) Close() {
	s.pool.Close()
}
