package main

import (
	"context"

	wasmext "github.com/thesyncim/vibedb-wasm"
	"github.com/thesyncim/vibedb/sql/driver"
)

// registerVibeDBWASM wires github.com/thesyncim/vibedb-wasm into VibeDB's
// driver.RegisterWASMRuntime hook. Once github.com/thesyncim/vibedb-wasm/vibedbdriver
// ships, this file can be replaced with a blank import.
func registerVibeDBWASM() {
	driver.RegisterWASMRuntime(wasmRuntimeAdapter{})
}

type wasmRuntimeAdapter struct{}

func (wasmRuntimeAdapter) Compile(ctx context.Context, wasmBytes []byte, cfg driver.WASMRuntimeConfig) (driver.WASMModule, error) {
	mod, err := wasmext.Compile(ctx, wasmBytes, wasmext.Config{
		MaxMemoryPages: cfg.MaxMemoryPages,
	})
	if err != nil {
		return nil, err
	}
	return &wasmModuleAdapter{mod: mod}, nil
}

type wasmModuleAdapter struct {
	mod *wasmext.Module
}

func (m *wasmModuleAdapter) ResolveFunc(name string) (int, int, bool) {
	h, err := m.mod.ResolveFunc(name)
	if err != nil {
		return 0, 0, false
	}
	return h.NumParams(), h.NumResults(), true
}

func (m *wasmModuleAdapter) HasBatchExport(symbol string) bool {
	h, err := m.mod.ResolveFunc(symbol)
	return err == nil && h.Valid()
}

func (m *wasmModuleAdapter) NewBatchRunner(ctx context.Context, cfg driver.WASMRuntimeConfig) (driver.WASMBatchRunner, error) {
	runner, err := wasmext.NewBatchRunner(ctx, m.mod, wasmext.PoolConfig{
		MaxInstances: cfg.MaxInstances,
		Prewarm:      cfg.Prewarm,
	})
	if err != nil {
		return nil, err
	}
	return &wasmBatchAdapter{runner: runner}, nil
}

func (m *wasmModuleAdapter) NewScalarRunner(ctx context.Context, symbol string, cfg driver.WASMRuntimeConfig) (driver.WASMScalarRunner, error) {
	h, err := m.mod.ResolveFunc(symbol)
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
	return &wasmScalarAdapter{pool: pool, fn: h}, nil
}

func (m *wasmModuleAdapter) Close(ctx context.Context) error {
	return m.mod.Close(ctx)
}

type wasmBatchAdapter struct {
	runner *wasmext.BatchRunner
}

func (b *wasmBatchAdapter) HasExport(symbol string) bool {
	h := b.runner.Handles()
	switch symbol {
	case wasmext.ExportEvalI64Batch:
		return h.EvalI64.Valid()
	case wasmext.ExportEvalF64Batch:
		return h.EvalF64.Valid()
	case wasmext.ExportEvalF32Batch:
		return h.EvalF32.Valid()
	case wasmext.ExportEvalI64BinaryBatch:
		return h.EvalI64Binary.Valid()
	case wasmext.ExportEvalBytesBatch:
		return h.EvalBytes.Valid()
	case wasmext.ExportEvalF32Dot:
		return h.EvalF32Dot.Valid()
	case wasmext.ExportEvalF32Cosine:
		return h.EvalF32Cosine.Valid()
	case wasmext.ExportEvalF32L2:
		return h.EvalF32L2.Valid()
	default:
		return false
	}
}

func (b *wasmBatchAdapter) EvalI64Batch(ctx context.Context, in, dst []int64) error {
	return b.runner.EvalI64Batch(ctx, in, dst)
}

func (b *wasmBatchAdapter) EvalF64Batch(ctx context.Context, in, dst []float64) error {
	return b.runner.EvalF64Batch(ctx, in, dst)
}

func (b *wasmBatchAdapter) EvalF32Batch(ctx context.Context, in, dst []float32) error {
	return b.runner.EvalF32Batch(ctx, in, dst)
}

func (b *wasmBatchAdapter) EvalI64BinaryBatch(ctx context.Context, a, bb, dst []int64) error {
	return b.runner.EvalI64BinaryBatch(ctx, a, bb, dst)
}

func (b *wasmBatchAdapter) EvalBytesBatch(ctx context.Context, inData []byte, inOffsets []uint32, dstData []byte, dstOffsets []uint32) ([]byte, []uint32, error) {
	return b.runner.EvalBytesBatch(ctx, inData, inOffsets, dstData, dstOffsets)
}

func (b *wasmBatchAdapter) EvalF32Dot(ctx context.Context, a, bb []float32) (float32, error) {
	return b.runner.EvalF32Dot(ctx, a, bb)
}

func (b *wasmBatchAdapter) EvalF32Cosine(ctx context.Context, a, bb []float32) (float32, error) {
	return b.runner.EvalF32Cosine(ctx, a, bb)
}

func (b *wasmBatchAdapter) EvalF32L2(ctx context.Context, a, bb []float32) (float32, error) {
	return b.runner.EvalF32L2(ctx, a, bb)
}

func (b *wasmBatchAdapter) Close() {
	b.runner.Close()
}

type wasmScalarAdapter struct {
	pool *wasmext.InstancePool
	fn   wasmext.FuncHandle
}

func (s *wasmScalarAdapter) CallI64(ctx context.Context, a0 int64) (int64, error) {
	inst, err := s.pool.Acquire(ctx)
	if err != nil {
		return 0, err
	}
	res, err := inst.CallI64(ctx, s.fn, a0)
	s.pool.Release(inst)
	return res, err
}

func (s *wasmScalarAdapter) CallF64(ctx context.Context, a0 float64) (float64, error) {
	inst, err := s.pool.Acquire(ctx)
	if err != nil {
		return 0, err
	}
	res, err := inst.CallF64(ctx, s.fn, a0)
	s.pool.Release(inst)
	return res, err
}

func (s *wasmScalarAdapter) CallI32(ctx context.Context, a0 int32) (int32, error) {
	inst, err := s.pool.Acquire(ctx)
	if err != nil {
		return 0, err
	}
	res, err := inst.CallI32(ctx, s.fn, a0)
	s.pool.Release(inst)
	return res, err
}

func (s *wasmScalarAdapter) CallWithStack(ctx context.Context, stack []uint64) error {
	inst, err := s.pool.Acquire(ctx)
	if err != nil {
		return err
	}
	err = inst.CallWithStack(ctx, s.fn, stack)
	s.pool.Release(inst)
	return err
}

func (s *wasmScalarAdapter) Close() {
	s.pool.Close()
}
