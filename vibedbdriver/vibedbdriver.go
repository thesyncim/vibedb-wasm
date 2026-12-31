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
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"sync"

	"github.com/thesyncim/vibedb-ext"
	wasmext "github.com/thesyncim/vibedb-wasm"
	"github.com/thesyncim/vibedb/sql/driver"
)

func init() {
	Register()
}

var (
	defaultRuntime Runtime

	_ driver.WASMRuntime         = (*Runtime)(nil)
	_ driver.WASMExtensionModule = (*moduleAdapter)(nil)
	_ driver.WASMBatchRunner     = (*batchRunnerAdapter)(nil)
	_ driver.WASMScalarRunner    = (*scalarRunnerAdapter)(nil)
	_ driver.WASMOpBatchRunner   = (*opRunnerAdapter)(nil)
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
	extMod, err := wasmext.LoadExtension(ctx, wasmBytes, wasmext.Config{}, wasmext.PoolConfig{MaxInstances: 1, Prewarm: 1})
	if err != nil {
		return wasmext.ExtensionInfo{}, nil, err
	}
	defer extMod.Close(ctx)
	ops := extMod.Ops()
	infos := make([]wasmext.OpInfo, len(ops))
	for i, op := range ops {
		infos[i] = op.Info()
	}
	return extMod.Info(), infos, nil
}

// SQLFuncSpec describes one CREATE OR REPLACE FUNCTION ... LANGUAGE wasm binding.
type SQLFuncSpec struct {
	Name       string   // SQL function name
	ParamTypes []string // e.g. []string{"BIGINT", "BIGINT"}
	ReturnType string   // e.g. "BIGINT" or "TEXT"
	Symbol     string   // WASM export symbol (optional; defaults to Name)
}

func isValidSQLIdent(s string) bool {
	if len(s) == 0 || len(s) > 128 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		isLetter := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c == '_'
		isDigit := c >= '0' && c <= '9'
		if i == 0 && !isLetter {
			return false
		}
		if !isLetter && !isDigit {
			return false
		}
	}
	return true
}

func isValidSQLType(s string) bool {
	switch strings.ToUpper(strings.TrimSpace(s)) {
	case "BIGINT", "INT8", "INTEGER", "INT", "INT4", "SMALLINT", "INT2",
		"DOUBLE", "DOUBLE PRECISION", "FLOAT8", "FLOAT", "REAL", "FLOAT4",
		"BOOLEAN", "BOOL",
		"TEXT", "VARCHAR", "CHAR",
		"BYTEA", "BLOB",
		"JSON", "JSONB",
		"VECTOR",
		"NUMERIC", "DECIMAL",
		"DATE", "TIMESTAMP", "TIMESTAMPTZ", "UUID":
		return true
	default:
		return false
	}
}

func escapeSQLString(s string) string {
	return strings.ReplaceAll(s, "'", "''")
}

// RegisterSQL registers one or more SQL functions from raw WASM bytes onto db
// without manual base64 encoding or DDL string formatting.
func RegisterSQL(db *sql.DB, wasmBytes []byte, specs ...SQLFuncSpec) error {
	b64 := base64.StdEncoding.EncodeToString(wasmBytes)
	for _, sp := range specs {
		if !isValidSQLIdent(sp.Name) {
			return fmt.Errorf("vibedbdriver: invalid SQL function name %q", sp.Name)
		}
		if !isValidSQLType(sp.ReturnType) {
			return fmt.Errorf("vibedbdriver: invalid SQL return type %q for %s", sp.ReturnType, sp.Name)
		}
		params := ""
		for i, pt := range sp.ParamTypes {
			if !isValidSQLType(pt) {
				return fmt.Errorf("vibedbdriver: invalid SQL parameter type %q for %s", pt, sp.Name)
			}
			if i > 0 {
				params += ", "
			}
			params += fmt.Sprintf("a%d %s", i, strings.ToUpper(strings.TrimSpace(pt)))
		}
		symClause := ""
		if sp.Symbol != "" {
			if strings.ContainsRune(sp.Symbol, 0) {
				return fmt.Errorf("vibedbdriver: invalid NUL byte in symbol for %s", sp.Name)
			}
			symClause = fmt.Sprintf(" SYMBOL '%s'", escapeSQLString(sp.Symbol))
		}
		ddl := fmt.Sprintf("CREATE OR REPLACE FUNCTION %s(%s) RETURNS %s LANGUAGE wasm AS '%s'%s",
			sp.Name, params, strings.ToUpper(strings.TrimSpace(sp.ReturnType)), b64, symClause)
		if _, err := db.Exec(ddl); err != nil {
			return fmt.Errorf("vibedbdriver: register %s: %w", sp.Name, err)
		}
	}
	return nil
}

// RegisterExtension inspects a self-describing Extension ABI v1 (VDBX) module
// and registers every scalar operation with a result onto db in one call.
// Aggregate and table-valued operations declared in the manifest are skipped.
func RegisterExtension(db *sql.DB, wasmBytes []byte) error {
	info, ops, err := DescribeWASM(context.Background(), wasmBytes)
	if err != nil {
		return fmt.Errorf("vibedbdriver: describe extension: %w", err)
	}
	specs := make([]SQLFuncSpec, 0, len(ops))
	for _, op := range ops {
		if op.Kind != wasmext.OpScalar || len(op.Results) == 0 {
			continue
		}
		paramTypes := make([]string, len(op.Params))
		for i, p := range op.Params {
			paramTypes[i] = p.Type.SQLType()
		}
		specs = append(specs, SQLFuncSpec{
			Name:       op.Name,
			ParamTypes: paramTypes,
			ReturnType: op.Results[0].Type.SQLType(),
			Symbol:     op.Name,
		})
	}
	if len(specs) == 0 {
		return fmt.Errorf("vibedbdriver: extension %q declares no scalar SQL operations", info.Name)
	}
	return RegisterSQL(db, wasmBytes, specs...)
}

// Compile compiles raw WebAssembly bytes into a reusable, sandboxed WASMModule.
// Modules exporting Extension ABI v1 (VDBX) have their manifest parsed once so
// driver.WASMExtensionModule lookups are lock-free and allocation-free.
func (*Runtime) Compile(ctx context.Context, wasmBytes []byte, cfg driver.WASMRuntimeConfig) (driver.WASMModule, error) {
	mod, err := wasmext.Compile(ctx, wasmBytes, wasmext.Config{
		MaxMemoryPages: cfg.MaxMemoryPages,
	})
	if err != nil {
		return nil, err
	}
	handles, batchErr := mod.ResolveBatchHandles()
	var ops map[string]driver.WASMOpSpec
	if hasVDBXExports(mod) {
		extInst, extErr := wasmext.NewExtension(ctx, mod, wasmext.PoolConfig{
			MaxInstances: 1,
			Prewarm:      1,
		})
		if extErr != nil {
			_ = mod.Close(ctx)
			return nil, extErr
		}
		extOps := extInst.Ops()
		ops = make(map[string]driver.WASMOpSpec, len(extOps))
		for _, op := range extOps {
			spec := opInfoToWASMOpSpec(op.Info())
			ops[spec.Name] = spec
		}
		_ = extInst.Close(ctx)
	}
	return &moduleAdapter{
		mod:     mod,
		handles: handles,
		batchOK: batchErr == nil,
		ops:     ops,
	}, nil
}

func hasVDBXExports(mod *wasmext.Module) bool {
	fnM, err := mod.ResolveFunc(wasmext.ExportManifest)
	if err != nil || fnM.NumParams() != 2 || fnM.NumResults() != 1 {
		return false
	}
	fnI, err := mod.ResolveFunc(wasmext.ExportInvoke)
	if err != nil || fnI.NumParams() != 5 || fnI.NumResults() != 1 {
		return false
	}
	fnP, err := mod.ResolveFunc(wasmext.ExportScratchPtr)
	if err != nil || fnP.NumParams() != 0 || fnP.NumResults() != 1 {
		return false
	}
	fnC, err := mod.ResolveFunc(wasmext.ExportScratchCap)
	if err != nil || fnC.NumParams() != 0 || fnC.NumResults() != 1 {
		return false
	}
	return true
}

func opInfoToWASMOpSpec(info wasmext.OpInfo) driver.WASMOpSpec {
	var paramTypes []string
	if len(info.Params) > 0 {
		paramTypes = make([]string, len(info.Params))
		for i, p := range info.Params {
			paramTypes[i] = p.Type.SQLType()
		}
	}
	var retType string
	if len(info.Results) > 0 {
		retType = info.Results[0].Type.SQLType()
	}
	return driver.WASMOpSpec{
		Name:       info.Name,
		Kind:       info.Kind.String(),
		Strict:     info.Strict(),
		ParamTypes: paramTypes,
		ResultType: retType,
	}
}

type moduleAdapter struct {
	mod     *wasmext.Module
	handles wasmext.BatchHandles
	batchOK bool
	ops     map[string]driver.WASMOpSpec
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

func (m *moduleAdapter) HasExtensionOp(symbol string) bool {
	if len(m.ops) == 0 {
		return false
	}
	_, ok := m.ops[symbol]
	return ok
}

func (m *moduleAdapter) ExtensionOp(symbol string) (driver.WASMOpSpec, bool) {
	spec, ok := m.ops[symbol]
	if !ok {
		return driver.WASMOpSpec{}, false
	}
	spec.ParamTypes = slices.Clone(spec.ParamTypes)
	return spec, true
}

func (m *moduleAdapter) NewOpRunner(ctx context.Context, symbol string, cfg driver.WASMRuntimeConfig) (driver.WASMOpRunner, error) {
	if _, ok := m.ops[symbol]; !ok {
		return nil, fmt.Errorf("%w: extension op %q", wasmext.ErrExportNotFound, symbol)
	}
	extInst, err := wasmext.NewExtension(ctx, m.mod, wasmext.PoolConfig{
		MaxInstances: cfg.MaxInstances,
		Prewarm:      cfg.Prewarm,
	})
	if err != nil {
		return nil, err
	}
	op, ok := extInst.Op(symbol)
	if !ok {
		_ = extInst.Close(ctx)
		return nil, fmt.Errorf("%w: extension op %q", wasmext.ErrExportNotFound, symbol)
	}
	info := op.Info()
	var retType wasmext.ColType
	var retKind ext.Kind
	if len(info.Results) > 0 {
		retType = info.Results[0].Type
		retKind = colTypeToExtKind(retType)
	}
	paramTypes := make([]wasmext.ColType, len(info.Params))
	for i, p := range info.Params {
		paramTypes[i] = p.Type
	}
	return &opRunnerAdapter{
		ext:        extInst,
		op:         op,
		info:       info,
		paramTypes: paramTypes,
		retType:    retType,
		retKind:    retKind,
		strict:     info.Strict(),
	}, nil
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

type opCallScratch struct {
	inOff    [2]uint32
	outOff   [2]uint32
	outBuf   []byte
	b1       [1]bool
	i1       [1]int64
	i2       [1]int64
	iOut     [1]int64
	f1       [1]float64
	f2       [1]float64
	fOut     [1]float64
	f32In    [1]float32
	f32Out   [1]float32
	inBatch  wasmext.Batch
	outBatch wasmext.Batch
	cols     [wasmext.MaxOpParams]wasmext.Column
	nulls    [wasmext.MaxOpParams][1]byte
	offs     [wasmext.MaxOpParams][2]uint32
	i64Args  [wasmext.MaxOpParams]int64
	f64Args  [wasmext.MaxOpParams]float64
	f32Args  [wasmext.MaxOpParams]float32
	boolArgs [wasmext.MaxOpParams]bool
	vecA     []float32
	vecB     []float32
}

var opCallScratchPool = sync.Pool{
	New: func() any {
		return &opCallScratch{
			outBuf: make([]byte, 512),
			vecA:   make([]float32, 0, 128),
			vecB:   make([]float32, 0, 128),
		}
	},
}

func acquireOpScratch() *opCallScratch {
	return opCallScratchPool.Get().(*opCallScratch)
}

func releaseOpScratch(sc *opCallScratch) {
	for i := range sc.cols {
		sc.cols[i].Data = nil
		sc.cols[i].Nulls = nil
		sc.cols[i].VecF32 = nil
		sc.cols[i].VecOffsets = nil
		sc.cols[i].Offsets = nil
		sc.cols[i].I64 = nil
		sc.cols[i].F64 = nil
		sc.cols[i].F32 = nil
		sc.cols[i].Bool = nil
	}
	sc.inBatch.Cols = nil
	sc.inBatch.RowCount = 0
	if cap(sc.outBuf) > 64<<10 {
		sc.outBuf = make([]byte, 512)
	}
	if cap(sc.vecA) > 16384 {
		sc.vecA = make([]float32, 0, 128)
	} else {
		sc.vecA = sc.vecA[:0]
	}
	if cap(sc.vecB) > 16384 {
		sc.vecB = make([]float32, 0, 128)
	} else {
		sc.vecB = sc.vecB[:0]
	}
	opCallScratchPool.Put(sc)
}

type opRunnerAdapter struct {
	ext        *wasmext.Extension
	op         *wasmext.Op
	info       wasmext.OpInfo
	paramTypes []wasmext.ColType
	retType    wasmext.ColType
	retKind    ext.Kind
	strict     bool
}

func (o *opRunnerAdapter) Call(ctx context.Context, args []ext.Arg, dst []byte) ([]byte, ext.Kind, bool, error) {
	if o == nil || o.op == nil {
		return dst, ext.KindNull, false, wasmext.ErrModuleClosed
	}
	if len(args) != len(o.paramTypes) {
		return dst, ext.KindNull, false, fmt.Errorf("vibedbdriver: extension op %q expects %d arguments, got %d",
			o.info.Name, len(o.paramTypes), len(args))
	}
	if o.strict {
		for i := range args {
			if args[i].IsNull() {
				return dst, o.retKind, true, nil
			}
		}
	}

	sc := acquireOpScratch()
	defer releaseOpScratch(sc)

	// Zero-allocation fast paths for strict scalar ops backed by VDBX typed runners.
	if o.strict {
		switch len(o.paramTypes) {
		case 1:
			pt := o.paramTypes[0]
			switch {
			case isVarBytesCol(pt) && isVarBytesCol(o.retType):
				inBytes := args[0].Bytes
				sc.inOff[0] = 0
				sc.inOff[1] = uint32(len(inBytes))
				need := max(len(inBytes)*2+64, 256)
				if len(sc.outBuf) < need {
					sc.outBuf = make([]byte, need)
				}
				var outData []byte
				var outOffs []uint32
				var err error
				for {
					outData, outOffs, err = o.op.EvalBytes(ctx, inBytes, sc.inOff[:], sc.outBuf, sc.outOff[:])
					if errors.Is(err, wasmext.ErrOutputBufferTooSmall) && len(sc.outBuf) < 1<<20 {
						sc.outBuf = make([]byte, len(sc.outBuf)*2)
						continue
					}
					break
				}
				if err != nil {
					return dst, ext.KindNull, false, err
				}
				return append(dst, outData[outOffs[0]:outOffs[1]]...), o.retKind, false, nil

			case isVarBytesCol(pt) && o.retType == wasmext.ColBool:
				inBytes := args[0].Bytes
				sc.inOff[0] = 0
				sc.inOff[1] = uint32(len(inBytes))
				if err := o.op.EvalBytesToBool(ctx, inBytes, sc.inOff[:], sc.b1[:]); err != nil {
					return dst, ext.KindNull, false, err
				}
				return ext.AppendBool(dst, sc.b1[0]), ext.KindBool, false, nil

			case isVarBytesCol(pt) && o.retType == wasmext.ColI64:
				inBytes := args[0].Bytes
				sc.inOff[0] = 0
				sc.inOff[1] = uint32(len(inBytes))
				if err := o.op.EvalBytesToI64(ctx, inBytes, sc.inOff[:], sc.iOut[:]); err != nil {
					return dst, ext.KindNull, false, err
				}
				return ext.AppendInt64(dst, sc.iOut[0]), ext.KindInt64, false, nil

			case isVarBytesCol(pt) && o.retType == wasmext.ColF64:
				inBytes := args[0].Bytes
				sc.inOff[0] = 0
				sc.inOff[1] = uint32(len(inBytes))
				if err := o.op.EvalBytesToF64(ctx, inBytes, sc.inOff[:], sc.fOut[:]); err != nil {
					return dst, ext.KindNull, false, err
				}
				return ext.AppendFloat64(dst, sc.fOut[0]), ext.KindFloat64, false, nil

			case pt == wasmext.ColI64 && o.retType == wasmext.ColI64:
				v, err := argToI64(args[0])
				if err != nil {
					return dst, ext.KindNull, false, err
				}
				sc.i1[0] = v
				if err := o.op.EvalI64(ctx, sc.i1[:], sc.iOut[:]); err != nil {
					return dst, ext.KindNull, false, err
				}
				return ext.AppendInt64(dst, sc.iOut[0]), ext.KindInt64, false, nil

			case pt == wasmext.ColF64 && o.retType == wasmext.ColF64:
				v, err := argToF64(args[0])
				if err != nil {
					return dst, ext.KindNull, false, err
				}
				sc.f1[0] = v
				if err := o.op.EvalF64(ctx, sc.f1[:], sc.fOut[:]); err != nil {
					return dst, ext.KindNull, false, err
				}
				return ext.AppendFloat64(dst, sc.fOut[0]), ext.KindFloat64, false, nil

			case pt == wasmext.ColF32 && o.retType == wasmext.ColF32:
				v, err := argToF64(args[0])
				if err != nil {
					return dst, ext.KindNull, false, err
				}
				sc.f32In[0] = float32(v)
				if err := o.op.EvalF32(ctx, sc.f32In[:], sc.f32Out[:]); err != nil {
					return dst, ext.KindNull, false, err
				}
				return ext.AppendFloat64(dst, float64(sc.f32Out[0])), ext.KindFloat64, false, nil
			}

		case 2:
			p0, p1 := o.paramTypes[0], o.paramTypes[1]
			switch {
			case p0 == wasmext.ColI64 && p1 == wasmext.ColI64 && o.retType == wasmext.ColI64:
				a, err := argToI64(args[0])
				if err != nil {
					return dst, ext.KindNull, false, err
				}
				b, err := argToI64(args[1])
				if err != nil {
					return dst, ext.KindNull, false, err
				}
				sc.i1[0] = a
				sc.i2[0] = b
				if err := o.op.EvalI64Binary(ctx, sc.i1[:], sc.i2[:], sc.iOut[:]); err != nil {
					return dst, ext.KindNull, false, err
				}
				return ext.AppendInt64(dst, sc.iOut[0]), ext.KindInt64, false, nil

			case p0 == wasmext.ColF64 && p1 == wasmext.ColF64 && o.retType == wasmext.ColF64:
				a, err := argToF64(args[0])
				if err != nil {
					return dst, ext.KindNull, false, err
				}
				b, err := argToF64(args[1])
				if err != nil {
					return dst, ext.KindNull, false, err
				}
				sc.f1[0] = a
				sc.f2[0] = b
				if err := o.op.EvalF64Binary(ctx, sc.f1[:], sc.f2[:], sc.fOut[:]); err != nil {
					return dst, ext.KindNull, false, err
				}
				return ext.AppendFloat64(dst, sc.fOut[0]), ext.KindFloat64, false, nil

			case p0 == wasmext.ColVecF32 && p1 == wasmext.ColVecF32 && o.retType == wasmext.ColF32:
				va, err := argToVecF32(sc.vecA[:0], args[0])
				if err != nil {
					return dst, ext.KindNull, false, err
				}
				sc.vecA = va
				vb, err := argToVecF32(sc.vecB[:0], args[1])
				if err != nil {
					return dst, ext.KindNull, false, err
				}
				sc.vecB = vb
				res, err := o.op.EvalVecPairF32(ctx, va, vb)
				if err != nil {
					return dst, ext.KindNull, false, err
				}
				return ext.AppendFloat64(dst, float64(res)), ext.KindFloat64, false, nil
			}
		}
	}

	// General reusable batch path for arbitrary arity, mixed types, and non-strict NULLs.
	for i, pt := range o.paramTypes {
		a := args[i]
		c := wasmext.Column{Type: pt}
		if a.IsNull() {
			sc.nulls[i][0] = 1
			c.Nulls = sc.nulls[i][:]
		}
		switch pt {
		case wasmext.ColI64:
			if !a.IsNull() {
				v, err := argToI64(a)
				if err != nil {
					return dst, ext.KindNull, false, err
				}
				sc.i64Args[i] = v
			}
			c.I64 = sc.i64Args[i : i+1]
		case wasmext.ColF64:
			if !a.IsNull() {
				v, err := argToF64(a)
				if err != nil {
					return dst, ext.KindNull, false, err
				}
				sc.f64Args[i] = v
			}
			c.F64 = sc.f64Args[i : i+1]
		case wasmext.ColF32:
			if !a.IsNull() {
				v, err := argToF64(a)
				if err != nil {
					return dst, ext.KindNull, false, err
				}
				sc.f32Args[i] = float32(v)
			}
			c.F32 = sc.f32Args[i : i+1]
		case wasmext.ColBool:
			if !a.IsNull() {
				sc.boolArgs[i] = argToBool(a)
			}
			c.Bool = sc.boolArgs[i : i+1]
		case wasmext.ColText, wasmext.ColBytes, wasmext.ColJSON:
			sc.offs[i][0] = 0
			sc.offs[i][1] = uint32(len(a.Bytes))
			c.Data = a.Bytes
			c.Offsets = sc.offs[i][:]
		case wasmext.ColVecF32:
			var vec []float32
			if !a.IsNull() {
				var err error
				vec, err = argToVecF32(nil, a)
				if err != nil {
					return dst, ext.KindNull, false, err
				}
			}
			sc.offs[i][0] = 0
			sc.offs[i][1] = uint32(len(vec))
			c.VecF32 = vec
			c.VecOffsets = sc.offs[i][:]
		}
		sc.cols[i] = c
	}
	sc.inBatch.RowCount = 1
	sc.inBatch.Cols = sc.cols[:len(args)]
	if err := o.op.EvalBatch(ctx, &sc.inBatch, &sc.outBatch); err != nil {
		return dst, ext.KindNull, false, err
	}
	if sc.outBatch.RowCount == 0 || len(sc.outBatch.Cols) == 0 {
		return dst, o.retKind, true, nil
	}
	col := &sc.outBatch.Cols[0]
	if len(col.Nulls) > 0 && col.Nulls[0]&1 != 0 {
		return dst, o.retKind, true, nil
	}
	return appendColResult(dst, col, o.retKind), o.retKind, false, nil
}

func (o *opRunnerAdapter) EvalI64(ctx context.Context, in, dst []int64) error {
	return o.op.EvalI64(ctx, in, dst)
}

func (o *opRunnerAdapter) EvalF64(ctx context.Context, in, dst []float64) error {
	return o.op.EvalF64(ctx, in, dst)
}

func (o *opRunnerAdapter) EvalF32(ctx context.Context, in, dst []float32) error {
	return o.op.EvalF32(ctx, in, dst)
}

func (o *opRunnerAdapter) EvalI64Binary(ctx context.Context, a, b, dst []int64) error {
	return o.op.EvalI64Binary(ctx, a, b, dst)
}

func (o *opRunnerAdapter) EvalBytes(ctx context.Context, inData []byte, inOffsets []uint32, dstData []byte, dstOffsets []uint32) ([]byte, []uint32, error) {
	return o.op.EvalBytes(ctx, inData, inOffsets, dstData, dstOffsets)
}

func (o *opRunnerAdapter) EvalBytesToBool(ctx context.Context, inData []byte, inOffsets []uint32, dst []bool) error {
	return o.op.EvalBytesToBool(ctx, inData, inOffsets, dst)
}

func (o *opRunnerAdapter) Close() {
	if o != nil && o.ext != nil {
		_ = o.ext.Close(context.Background())
	}
}

func isVarBytesCol(t wasmext.ColType) bool {
	return t == wasmext.ColText || t == wasmext.ColBytes || t == wasmext.ColJSON
}

func colTypeToExtKind(t wasmext.ColType) ext.Kind {
	switch t {
	case wasmext.ColI64:
		return ext.KindInt64
	case wasmext.ColF64, wasmext.ColF32:
		return ext.KindFloat64
	case wasmext.ColBool:
		return ext.KindBool
	case wasmext.ColBytes:
		return ext.KindBytes
	case wasmext.ColVecF32:
		return ext.KindVector32
	default:
		return ext.KindText
	}
}

func argToI64(a ext.Arg) (int64, error) {
	switch a.Kind {
	case ext.KindInt64:
		return a.Int64, nil
	case ext.KindFloat64:
		return int64(a.Float), nil
	case ext.KindBool:
		if a.Bool {
			return 1, nil
		}
		return 0, nil
	default:
		return 0, fmt.Errorf("vibedbdriver: expected integer argument, got %s", a.Kind)
	}
}

func argToF64(a ext.Arg) (float64, error) {
	switch a.Kind {
	case ext.KindFloat64:
		return a.Float, nil
	case ext.KindInt64:
		return float64(a.Int64), nil
	default:
		return 0, fmt.Errorf("vibedbdriver: expected numeric argument, got %s", a.Kind)
	}
}

func argToBool(a ext.Arg) bool {
	switch a.Kind {
	case ext.KindBool:
		return a.Bool
	case ext.KindInt64:
		return a.Int64 != 0
	default:
		return false
	}
}

func argToVecF32(dst []float32, a ext.Arg) ([]float32, error) {
	if a.Kind == ext.KindVector32 {
		return a.F32, nil
	}
	return ext.ParseVectorTextF32(dst, a.Bytes)
}

func appendColResult(dst []byte, col *wasmext.Column, kind ext.Kind) []byte {
	switch col.Type {
	case wasmext.ColI64:
		return ext.AppendInt64(dst, col.I64[0])
	case wasmext.ColF64:
		return ext.AppendFloat64(dst, col.F64[0])
	case wasmext.ColF32:
		return ext.AppendFloat64(dst, float64(col.F32[0]))
	case wasmext.ColBool:
		return ext.AppendBool(dst, col.Bool[0])
	case wasmext.ColText, wasmext.ColBytes, wasmext.ColJSON:
		return append(dst, col.ElemBytes(0)...)
	case wasmext.ColVecF32:
		vec := col.ElemVec(0)
		for _, v := range vec {
			dst = binary.LittleEndian.AppendUint32(dst, math.Float32bits(v))
		}
		return dst
	default:
		_ = kind
		return dst
	}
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
