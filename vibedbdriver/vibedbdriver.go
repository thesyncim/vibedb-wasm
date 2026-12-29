// Package vibedbdriver registers github.com/thesyncim/vibedb-wasm as VibeDB's
// process-wide WebAssembly UDF runtime on import.
//
// Enable CREATE FUNCTION ... LANGUAGE wasm in any VibeDB binary with a single
// blank import:
//
//	import _ "github.com/thesyncim/vibedb-wasm/vibedbdriver"
package vibedbdriver

import (
	"context"
	"database/sql"
	"encoding/base64"
	"fmt"

	wasmext "github.com/thesyncim/vibedb-wasm"
	"github.com/thesyncim/vibedb/sql/driver"
)

func init() {
	Register()
}

var (
	defaultRuntime Runtime

	_ driver.WASMRuntime      = (*Runtime)(nil)
	_ driver.WASMModule       = (*moduleAdapter)(nil)
	_ driver.WASMBatchRunner  = (*batchRunnerAdapter)(nil)
	_ driver.WASMScalarRunner = (*scalarRunnerAdapter)(nil)
)

// Runtime adapts github.com/thesyncim/vibedb-wasm to VibeDB's driver.WASMRuntime.
type Runtime struct{}

// NewRuntime returns a driver.WASMRuntime backed by github.com/thesyncim/vibedb-wasm.
func NewRuntime() *Runtime {
	return &defaultRuntime
}

// Register installs the vibedb-wasm runtime as VibeDB's process-wide
// driver.WASMRuntime so CREATE FUNCTION ... LANGUAGE wasm is enabled immediately.
func Register() {
	driver.RegisterWASMRuntime(NewRuntime())
}

// DescribeWASM inspects a self-describing Extension ABI v1 (VDBX) WebAssembly
// binary and returns its metadata and declared operations without modifying db.
func DescribeWASM(ctx context.Context, wasmBytes []byte) (wasmext.ExtensionInfo, []wasmext.OpInfo, error) {
	ext, err := wasmext.LoadExtension(ctx, wasmBytes, wasmext.Config{}, wasmext.PoolConfig{MaxInstances: 1, Prewarm: 1})
	if err != nil {
		return wasmext.ExtensionInfo{}, nil, err
	}
	defer ext.Close(ctx)
	ops := ext.Ops()
	infos := make([]wasmext.OpInfo, len(ops))
	for i, op := range ops {
		infos[i] = op.Info()
	}
	return ext.Info(), infos, nil
}

// SQLFuncSpec describes one CREATE OR REPLACE FUNCTION ... LANGUAGE wasm binding.
type SQLFuncSpec struct {
	Name       string   // SQL function name
	ParamTypes []string // e.g. []string{"BIGINT", "BIGINT"}
	ReturnType string   // e.g. "BIGINT" or "TEXT"
	Symbol     string   // WASM export symbol (optional; defaults to Name)
}

// RegisterSQL registers one or more SQL functions from raw WASM bytes onto db
// without manual base64 encoding or DDL string formatting.
func RegisterSQL(db *sql.DB, wasmBytes []byte, specs ...SQLFuncSpec) error {
	b64 := base64.StdEncoding.EncodeToString(wasmBytes)
	for _, sp := range specs {
		params := ""
		for i, pt := range sp.ParamTypes {
			if i > 0 {
				params += ", "
			}
			params += fmt.Sprintf("a%d %s", i, pt)
		}
		symClause := ""
		if sp.Symbol != "" {
			symClause = fmt.Sprintf(" SYMBOL '%s'", sp.Symbol)
		}
		ddl := fmt.Sprintf("CREATE OR REPLACE FUNCTION %s(%s) RETURNS %s LANGUAGE wasm AS '%s'%s",
			sp.Name, params, sp.ReturnType, b64, symClause)
		if _, err := db.Exec(ddl); err != nil {
			return fmt.Errorf("vibedbdriver: register %s: %w", sp.Name, err)
		}
	}
	return nil
}

// Compile compiles raw WebAssembly bytes into a reusable, sandboxed WASMModule.
func (*Runtime) Compile(ctx context.Context, wasmBytes []byte, cfg driver.WASMRuntimeConfig) (driver.WASMModule, error) {
	mod, err := wasmext.Compile(ctx, wasmBytes, wasmext.Config{
		MaxMemoryPages: cfg.MaxMemoryPages,
	})
	if err != nil {
		return nil, err
	}
	handles, batchErr := mod.ResolveBatchHandles()
	return &moduleAdapter{
		mod:     mod,
		handles: handles,
		batchOK: batchErr == nil,
	}, nil
}

type moduleAdapter struct {
	mod     *wasmext.Module
	handles wasmext.BatchHandles
	batchOK bool
}

func (m *moduleAdapter) ResolveFunc(name string) (numParams int, numResults int, ok bool) {
	fn, err := m.mod.ResolveFunc(name)
	if err != nil {
		return 0, 0, false
	}
	return fn.NumParams(), fn.NumResults(), true
}

func (m *moduleAdapter) HasBatchExport(symbol string) bool {
	if !m.batchOK {
		return false
	}
	return batchHandleValid(m.handles, symbol)
}

func (m *moduleAdapter) NewBatchRunner(ctx context.Context, cfg driver.WASMRuntimeConfig) (driver.WASMBatchRunner, error) {
	runner, err := wasmext.NewBatchRunner(ctx, m.mod, wasmext.PoolConfig{
		MaxInstances: cfg.MaxInstances,
		Prewarm:      cfg.Prewarm,
	})
	if err != nil {
		return nil, err
	}
	return &batchRunnerAdapter{
		runner:  runner,
		handles: runner.Handles(),
	}, nil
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
	return &scalarRunnerAdapter{
		pool: pool,
		fn:   fn,
	}, nil
}

func (m *moduleAdapter) Close(ctx context.Context) error {
	if m == nil || m.mod == nil {
		return nil
	}
	return m.mod.Close(ctx)
}

type batchRunnerAdapter struct {
	runner  *wasmext.BatchRunner
	handles wasmext.BatchHandles
}

func (b *batchRunnerAdapter) HasExport(symbol string) bool {
	return batchHandleValid(b.handles, symbol)
}

func (b *batchRunnerAdapter) EvalI64Batch(ctx context.Context, in []int64, dst []int64) error {
	return b.runner.EvalI64Batch(ctx, in, dst)
}

func (b *batchRunnerAdapter) EvalF64Batch(ctx context.Context, in []float64, dst []float64) error {
	return b.runner.EvalF64Batch(ctx, in, dst)
}

func (b *batchRunnerAdapter) EvalF32Batch(ctx context.Context, in []float32, dst []float32) error {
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
	if b != nil && b.runner != nil {
		b.runner.Close()
	}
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
	if s != nil && s.pool != nil {
		s.pool.Close()
	}
}

func batchHandleValid(h wasmext.BatchHandles, symbol string) bool {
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
