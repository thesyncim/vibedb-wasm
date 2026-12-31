//go:build !nowasm

package wasmext

import (
	"context"
	"encoding/binary"
	"fmt"
	"math"
)

// Extension is a self-describing, multi-operation WebAssembly module speaking
// VibeDB Extension ABI v1 (VDBX). One compiled Extension can expose any number
// of scalar UDFs, text/bytes/JSON transforms, typed predicates, vector SIMD
// kernels, parallel aggregates, and table-valued functions with zero unsafe.
type Extension struct {
	mod       *Module
	ownsMod   bool
	pool      *InstancePool
	info      ExtensionInfo
	ops       []*Op
	opByName  map[string]*Op
	hScratchP FuncHandle
	hScratchC FuncHandle
	hSetBase  FuncHandle
	hManifest FuncHandle
	hInvoke   FuncHandle
	hAgg      FuncHandle
}

// Op is a handle to one named operation inside an Extension.
type Op struct {
	ext  *Extension
	info OpInfo
}

// AggregateHandle holds caller-owned state for a stateful, mergeable aggregate
// operation while keeping the underlying WASM instances stateless and pooled.
type AggregateHandle struct {
	op    *Op
	state []byte
}

// LoadExtension compiles wasmBytes, instantiates a bounded InstancePool, and
// reads the self-describing VDBX manifest into a ready-to-use Extension.
func LoadExtension(ctx context.Context, wasmBytes []byte, cfg Config, poolCfg PoolConfig) (*Extension, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	mod, err := Compile(ctx, wasmBytes, cfg)
	if err != nil {
		return nil, err
	}
	ext, err := NewExtension(ctx, mod, poolCfg)
	if err != nil {
		_ = mod.Close(context.Background())
		return nil, err
	}
	ext.ownsMod = true
	return ext, nil
}

// NewExtension wraps an already-compiled Module speaking Extension ABI v1.
func NewExtension(ctx context.Context, mod *Module, poolCfg PoolConfig) (*Extension, error) {
	if mod == nil || mod.Closed() {
		return nil, ErrModuleClosed
	}
	if ctx == nil {
		ctx = context.Background()
	}

	hScratchP, err := mod.resolveChecked(ExportScratchPtr, 0, 1)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrScratchUnavailable, err)
	}
	hScratchC, err := mod.resolveChecked(ExportScratchCap, 0, 1)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrScratchUnavailable, err)
	}
	hSetBase, err := mod.resolveOptional(ExportSetScratchBase, 1, 0)
	if err != nil {
		return nil, err
	}
	hManifest, err := mod.resolveChecked(ExportManifest, 2, 1)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrScratchUnavailable, err)
	}
	hInvoke, err := mod.resolveChecked(ExportInvoke, 5, 1)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrScratchUnavailable, err)
	}
	hAgg, err := mod.resolveOptional(ExportAgg, 8, 1)
	if err != nil {
		return nil, err
	}

	if poolCfg.MaxInstances <= 0 {
		poolCfg.MaxInstances = DefaultMaxInstances
	}
	if poolCfg.Prewarm == 0 {
		poolCfg.Prewarm = 1
	}
	pool, err := NewInstancePool(ctx, mod, poolCfg)
	if err != nil {
		return nil, err
	}

	ext := &Extension{
		mod:       mod,
		pool:      pool,
		hScratchP: hScratchP,
		hScratchC: hScratchC,
		hSetBase:  hSetBase,
		hManifest: hManifest,
		hInvoke:   hInvoke,
		hAgg:      hAgg,
	}

	bh := BatchHandles{
		ScratchPtr:     hScratchP,
		ScratchCap:     hScratchC,
		SetScratchBase: hSetBase,
	}

	// Prewarm scratch metadata and decode the VDBX manifest once.
	warm := make([]*Instance, 0, max(poolCfg.Prewarm, 1))
	releaseWarm := func() {
		for _, w := range warm {
			pool.Release(w)
		}
	}
	for i := 0; i < max(poolCfg.Prewarm, 1); i++ {
		inst, err := pool.Acquire(ctx)
		if err != nil {
			releaseWarm()
			pool.Close()
			return nil, err
		}
		warm = append(warm, inst)
		if err := inst.ensureBatchScratch(ctx, bh); err != nil {
			releaseWarm()
			pool.Close()
			return nil, err
		}
	}
	info, opInfos, err := ext.readManifest(ctx, warm[0])
	releaseWarm()
	if err != nil {
		pool.Close()
		return nil, err
	}

	ext.info = info
	ext.ops = make([]*Op, len(opInfos))
	ext.opByName = make(map[string]*Op, len(opInfos))
	for i := range opInfos {
		op := &Op{ext: ext, info: opInfos[i]}
		ext.ops[i] = op
		ext.opByName[op.info.Name] = op
	}
	return ext, nil
}

func (e *Extension) batchHandles() BatchHandles {
	return BatchHandles{
		ScratchPtr:     e.hScratchP,
		ScratchCap:     e.hScratchC,
		SetScratchBase: e.hSetBase,
	}
}

func (e *Extension) readManifest(ctx context.Context, inst *Instance) (ExtensionInfo, []OpInfo, error) {
	if inst.mem == nil {
		return ExtensionInfo{}, nil, ErrScratchUnavailable
	}
	outPtr := uint32(alignUp64(uint64(inst.scratchPtr), 8))
	end := uint64(inst.scratchPtr) + uint64(inst.scratchCap)
	if uint64(outPtr) >= end {
		return ExtensionInfo{}, nil, ErrScratchUnavailable
	}
	outCap := uint32(end - uint64(outPtr))
	n, err := inst.CallI32_2(ctx, e.hManifest, int32(outPtr), int32(outCap))
	if err != nil {
		return ExtensionInfo{}, nil, err
	}
	if n < 0 {
		buf, _ := inst.mem.Read(outPtr, min(outCap, 256))
		return ExtensionInfo{}, nil, decodeGuestError(n, "manifest", buf)
	}
	if uint32(n) > outCap {
		return ExtensionInfo{}, nil, ErrOutOfBoundsMemory
	}
	buf, ok := inst.mem.Read(outPtr, uint32(n))
	if !ok {
		return ExtensionInfo{}, nil, ErrOutOfBoundsMemory
	}
	return decodeManifest(buf)
}

// Info returns the extension's self-described metadata.
func (e *Extension) Info() ExtensionInfo { return e.info }

// Ops returns all operations declared by the extension in manifest order.
func (e *Extension) Ops() []*Op {
	out := make([]*Op, len(e.ops))
	copy(out, e.ops)
	return out
}

// Op looks up a named operation in O(1).
func (e *Extension) Op(name string) (*Op, bool) {
	op, ok := e.opByName[name]
	return op, ok
}

// Module returns the underlying compiled Module.
func (e *Extension) Module() *Module { return e.mod }

// Pool returns the underlying InstancePool.
func (e *Extension) Pool() *InstancePool { return e.pool }

// Close releases pooled instances and, when loaded via LoadExtension, closes the Module.
func (e *Extension) Close(ctx context.Context) error {
	if e == nil {
		return nil
	}
	if e.pool != nil {
		e.pool.Close()
	}
	if e.ownsMod && e.mod != nil {
		return e.mod.Close(ctx)
	}
	return nil
}

// Drain waits for all in-flight calls to complete and closes the extension.
func (e *Extension) Drain(ctx context.Context) error {
	if e == nil {
		return nil
	}
	if e.pool != nil {
		if err := e.pool.Drain(ctx); err != nil {
			return err
		}
	}
	if e.ownsMod && e.mod != nil {
		return e.mod.Close(ctx)
	}
	return nil
}

// Call invokes a named scalar operation with typed Values.
func (e *Extension) Call(ctx context.Context, opName string, args ...Value) (Value, error) {
	op, ok := e.opByName[opName]
	if !ok {
		return Value{}, fmt.Errorf("%w: op %q", ErrExportNotFound, opName)
	}
	return op.Call(ctx, args...)
}

// Info returns the operation's manifest metadata.
func (op *Op) Info() OpInfo { return op.info }

// Name returns the operation's registered name.
func (op *Op) Name() string { return op.info.Name }

// Kind returns whether the operation is scalar, aggregate, or table-valued.
func (op *Op) Kind() OpKind { return op.info.Kind }

func (op *Op) arenaRegion(inst *Instance) (base, end uint32, err error) {
	if err = inst.ensureBatchScratch(context.Background(), op.ext.batchHandles()); err != nil {
		return 0, 0, err
	}
	start := alignUp64(uint64(inst.scratchPtr), 16)
	e := uint64(inst.scratchPtr) + uint64(inst.scratchCap)
	if e <= start || e-start < 64 {
		return 0, 0, ErrScratchUnavailable
	}
	return uint32(start), uint32(e), nil
}

// invokeRaw encodes input into the first half of the arena, invokes vibedb_invoke,
// and returns the output slice inside inst.mem (valid only until next call/release).
func (op *Op) invokeRaw(ctx context.Context, inst *Instance, rowCount int, cols []Column) ([]byte, error) {
	base, end, err := op.arenaRegion(inst)
	if err != nil {
		return nil, err
	}
	total := end - base
	inCap := alignUp64(uint64(total/2), 16)
	if inCap >= uint64(total) {
		inCap = uint64(total / 2)
	}
	inBuf, ok := inst.mem.Read(base, uint32(inCap))
	if !ok {
		return nil, ErrOutOfBoundsMemory
	}
	inLen, err := encodeBatchFrame(inBuf, rowCount, cols, packI64ToLE, packF64ToLE, packF32ToLE)
	if err != nil {
		return nil, err
	}
	outPtr := uint32(alignUp64(uint64(base)+uint64(inLen), 16))
	if outPtr >= end {
		return nil, ErrOutputBufferTooSmall
	}
	outCap := end - outPtr
	written, err := inst.CallI32_5(ctx, op.ext.hInvoke, int32(op.info.ID), int32(base), int32(inLen), int32(outPtr), int32(outCap))
	if err != nil {
		return nil, err
	}
	if written < 0 {
		outBuf, _ := inst.mem.Read(outPtr, min(outCap, 512))
		return nil, decodeGuestError(written, op.info.Name, outBuf)
	}
	if uint32(written) > outCap {
		return nil, ErrOutOfBoundsMemory
	}
	outBuf, ok := inst.mem.Read(outPtr, uint32(written))
	if !ok {
		return nil, ErrOutOfBoundsMemory
	}
	return outBuf, nil
}

// Call invokes a scalar operation on a single row of typed Values.
// Varlen result bytes and vectors are copied into fresh Go slices so the
// returned Value remains valid after the pooled instance is released.
func (op *Op) Call(ctx context.Context, args ...Value) (Value, error) {
	if op.info.Kind != OpScalar {
		return Value{}, fmt.Errorf("%w: op %q is %s, not scalar", ErrInvalidBatchLayout, op.info.Name, op.info.Kind)
	}
	if len(args) != len(op.info.Params) {
		return Value{}, fmt.Errorf("%w: op %q expects %d args, got %d", ErrInvalidBatchLayout, op.info.Name, len(op.info.Params), len(args))
	}
	if op.info.Strict() {
		for _, a := range args {
			if a.IsNull {
				if len(op.info.Results) > 0 {
					return NullVal(op.info.Results[0].Type), nil
				}
				return Value{IsNull: true}, nil
			}
		}
	}

	var colBuf [MaxOpParams]Column
	var i64Buf [MaxOpParams]int64
	var f64Buf [MaxOpParams]float64
	var f32Buf [MaxOpParams]float32
	var boolBuf [MaxOpParams]bool
	var offBuf [MaxOpParams][2]uint32
	var nullBuf [MaxOpParams][1]byte

	cols := colBuf[:len(args)]
	for i, a := range args {
		pt := op.info.Params[i].Type
		c := Column{Type: pt}
		if a.IsNull {
			nullBuf[i][0] = 1
			c.Nulls = nullBuf[i][:]
		}
		switch pt {
		case ColI64:
			i64Buf[i] = a.I64
			c.I64 = i64Buf[i : i+1]
		case ColF64:
			f64Buf[i] = a.F64
			c.F64 = f64Buf[i : i+1]
		case ColF32:
			f32Buf[i] = a.F32
			c.F32 = f32Buf[i : i+1]
		case ColBool:
			boolBuf[i] = a.Bool
			c.Bool = boolBuf[i : i+1]
		case ColText, ColBytes, ColJSON:
			offBuf[i][0] = 0
			offBuf[i][1] = uint32(len(a.Bytes))
			c.Data = a.Bytes
			c.Offsets = offBuf[i][:]
		case ColVecF32:
			offBuf[i][0] = 0
			offBuf[i][1] = uint32(len(a.VecF32))
			c.VecF32 = a.VecF32
			c.VecOffsets = offBuf[i][:]
		}
		cols[i] = c
	}

	inst, err := op.ext.pool.Acquire(ctx)
	if err != nil {
		return Value{}, err
	}
	defer op.ext.pool.Release(inst)

	outFrame, err := op.invokeRaw(ctx, inst, 1, cols)
	if err != nil {
		return Value{}, err
	}
	var out Batch
	if err := decodeBatchFrame(outFrame, &out, unpackLEToI64, unpackLEToF64, unpackLEToF32); err != nil {
		return Value{}, err
	}
	if out.RowCount == 0 || len(out.Cols) == 0 {
		if len(op.info.Results) > 0 {
			return NullVal(op.info.Results[0].Type), nil
		}
		return Value{IsNull: true}, nil
	}
	return out.RowValue(0, 0), nil
}

// EvalBatch invokes a scalar or table-valued operation over an arbitrary Batch
// and writes results into out (reusing out's column slice capacities).
func (op *Op) EvalBatch(ctx context.Context, in *Batch, out *Batch) error {
	if op.info.Kind == OpAggregate {
		return fmt.Errorf("%w: use NewAggregate for aggregate op %q", ErrInvalidBatchLayout, op.info.Name)
	}
	if in == nil || out == nil {
		return ErrInvalidBatchLayout
	}
	if len(in.Cols) != len(op.info.Params) {
		return fmt.Errorf("%w: op %q expects %d columns, got %d", ErrInvalidBatchLayout, op.info.Name, len(op.info.Params), len(in.Cols))
	}
	if in.RowCount == 0 {
		out.Reset()
		return nil
	}
	inst, err := op.ext.pool.Acquire(ctx)
	if err != nil {
		return err
	}
	defer op.ext.pool.Release(inst)

	outFrame, err := op.invokeRaw(ctx, inst, in.RowCount, in.Cols)
	if err != nil {
		return err
	}
	return decodeBatchFrame(outFrame, out, unpackLEToI64, unpackLEToF64, unpackLEToF32)
}

// writeColHeader writes an 8-byte VDBX column descriptor at dst[pos:pos+8].
func writeColHeader(dst []byte, pos int, ct ColType, flags uint8, dataCount uint32) {
	dst[pos] = uint8(ct)
	dst[pos+1] = flags
	dst[pos+2] = 0
	dst[pos+3] = 0
	binary.LittleEndian.PutUint32(dst[pos+4:pos+8], dataCount)
}

func validateOutFrameHeader(outMem []byte, wantRows int, wantType ColType, wantDataCount uint32, checkDataCount bool) error {
	if len(outMem) < 16 {
		return ErrGuestBatchFailure
	}
	if binary.LittleEndian.Uint32(outMem[0:4]) != uint32(wantRows) ||
		binary.LittleEndian.Uint16(outMem[4:6]) != 1 ||
		binary.LittleEndian.Uint16(outMem[6:8]) != 0 ||
		ColType(outMem[8]) != wantType ||
		outMem[9] != 0 {
		return ErrGuestBatchFailure
	}
	if checkDataCount && binary.LittleEndian.Uint32(outMem[12:16]) != wantDataCount {
		return ErrGuestBatchFailure
	}
	return nil
}

func (op *Op) checkUnaryResult(wantIn, wantOut ColType) error {
	if op.info.Kind != OpScalar || len(op.info.Params) != 1 || len(op.info.Results) != 1 {
		return fmt.Errorf("%w: op %q is not a unary scalar", ErrSignatureMismatch, op.info.Name)
	}
	if op.info.Params[0].Type != wantIn || op.info.Results[0].Type != wantOut {
		return fmt.Errorf("%w: op %q signature mismatch", ErrSignatureMismatch, op.info.Name)
	}
	return nil
}

func (op *Op) evalFixedUnary(
	ctx context.Context,
	rowCount int,
	elemBytes int,
	inType, outType ColType,
	pack func([]byte, int, int),
	unpack func([]byte, int, int),
) error {
	if err := op.checkUnaryResult(inType, outType); err != nil {
		return err
	}
	if rowCount == 0 {
		return nil
	}
	inst, err := op.ext.pool.Acquire(ctx)
	if err != nil {
		return err
	}
	defer op.ext.pool.Release(inst)

	base, end, err := op.arenaRegion(inst)
	if err != nil {
		return err
	}
	total := int(end - base)
	// Each frame has 8B batch hdr + 8B col hdr = 16B header overhead.
	half := alignUpInt(total/2, 16)
	if half >= total {
		half = total / 2
	}
	chunkCap := (half - 16) / elemBytes
	if chunkCap <= 0 {
		return ErrScratchUnavailable
	}
	outPtr := base + uint32(half)
	outCap := uint32(total - half)

	inMem, ok := inst.mem.Read(base, uint32(half))
	if !ok {
		return ErrOutOfBoundsMemory
	}
	for off := 0; off < rowCount; {
		n := min(rowCount-off, chunkCap)
		byteLen := n * elemBytes
		binary.LittleEndian.PutUint32(inMem[0:4], uint32(n))
		binary.LittleEndian.PutUint16(inMem[4:6], 1)
		binary.LittleEndian.PutUint16(inMem[6:8], 0)
		writeColHeader(inMem, 8, inType, 0, uint32(n))
		pack(inMem[16:16+byteLen], off, n)

		written, err := inst.CallI32_5(ctx, op.ext.hInvoke, int32(op.info.ID), int32(base), int32(16+byteLen), int32(outPtr), int32(outCap))
		if err != nil {
			return err
		}
		if written < 0 {
			outBuf, _ := inst.mem.Read(outPtr, min(outCap, 512))
			return decodeGuestError(written, op.info.Name, outBuf)
		}
		if uint32(written) > outCap {
			return ErrOutOfBoundsMemory
		}
		if int(written) < 16+byteLen {
			return ErrGuestBatchFailure
		}
		outMem, ok := inst.mem.Read(outPtr, uint32(written))
		if !ok {
			return ErrOutOfBoundsMemory
		}
		if err := validateOutFrameHeader(outMem, n, outType, uint32(n), true); err != nil {
			return err
		}
		unpack(outMem[16:16+byteLen], off, n)
		off += n
	}
	return nil
}

// EvalI64 evaluates a BIGINT -> BIGINT op directly inside linear memory with 0 B/op, 0 allocs/op.
func (op *Op) EvalI64(ctx context.Context, in, dst []int64) error {
	if len(dst) < len(in) {
		return ErrOutputBufferTooSmall
	}
	return op.evalFixedUnary(ctx, len(in), 8, ColI64, ColI64,
		func(buf []byte, off, n int) { packI64ToLE(buf, in[off:off+n]) },
		func(buf []byte, off, n int) { unpackLEToI64(dst[off:off+n], buf) })
}

// EvalF64 evaluates a DOUBLE -> DOUBLE op directly inside linear memory with 0 B/op, 0 allocs/op.
func (op *Op) EvalF64(ctx context.Context, in, dst []float64) error {
	if len(dst) < len(in) {
		return ErrOutputBufferTooSmall
	}
	return op.evalFixedUnary(ctx, len(in), 8, ColF64, ColF64,
		func(buf []byte, off, n int) { packF64ToLE(buf, in[off:off+n]) },
		func(buf []byte, off, n int) { unpackLEToF64(dst[off:off+n], buf) })
}

// EvalF32 evaluates a REAL -> REAL op directly inside linear memory with 0 B/op, 0 allocs/op.
func (op *Op) EvalF32(ctx context.Context, in, dst []float32) error {
	if len(dst) < len(in) {
		return ErrOutputBufferTooSmall
	}
	return op.evalFixedUnary(ctx, len(in), 4, ColF32, ColF32,
		func(buf []byte, off, n int) { packF32ToLE(buf, in[off:off+n]) },
		func(buf []byte, off, n int) { unpackLEToF32(dst[off:off+n], buf) })
}

func (op *Op) evalFixedBinary(
	ctx context.Context,
	rowCount int,
	colType ColType,
	pack func([]byte, int, int, int),
	unpack func([]byte, int, int),
) error {
	if op.info.Kind != OpScalar || len(op.info.Params) != 2 || len(op.info.Results) != 1 ||
		op.info.Params[0].Type != colType || op.info.Params[1].Type != colType || op.info.Results[0].Type != colType {
		return fmt.Errorf("%w: op %q is not a binary %s scalar", ErrSignatureMismatch, op.info.Name, colType)
	}
	if rowCount == 0 {
		return nil
	}
	inst, err := op.ext.pool.Acquire(ctx)
	if err != nil {
		return err
	}
	defer op.ext.pool.Release(inst)

	base, end, err := op.arenaRegion(inst)
	if err != nil {
		return err
	}
	total := int(end - base)
	// Input has 2 cols (need 2/3 of arena); output has 1 col (1/3 of arena).
	inMax := alignUpInt((total*2)/3, 16)
	if inMax >= total {
		inMax = total / 2
	}
	// Per-chunk layout: 8 hdr + 8 col0hdr + n*8 (padded to 16) + 8 col1hdr + n*8.
	// Worst-case overhead = 8 + 8 + 8 + 8 + 8 = 40 bytes.
	chunkCap := (inMax - 48) / 16
	if chunkCap <= 0 {
		return ErrScratchUnavailable
	}
	chunkCap &^= 1 // keep n*8 a multiple of 16 for zero padding between columns
	outPtr := base + uint32(inMax)
	outCap := uint32(total - inMax)
	inMem, ok := inst.mem.Read(base, uint32(inMax))
	if !ok {
		return ErrOutOfBoundsMemory
	}
	for off := 0; off < rowCount; {
		n := min(rowCount-off, chunkCap)
		byteLen := n * 8
		col1Hdr := alignUpInt(16+byteLen, 8)
		col1Data := alignUpInt(col1Hdr+8, 16)
		inLen := col1Data + byteLen

		binary.LittleEndian.PutUint32(inMem[0:4], uint32(n))
		binary.LittleEndian.PutUint16(inMem[4:6], 2)
		binary.LittleEndian.PutUint16(inMem[6:8], 0)
		writeColHeader(inMem, 8, colType, 0, uint32(n))
		pack(inMem[16:16+byteLen], 0, off, n)
		writeColHeader(inMem, col1Hdr, colType, 0, uint32(n))
		pack(inMem[col1Data:col1Data+byteLen], 1, off, n)

		written, err := inst.CallI32_5(ctx, op.ext.hInvoke, int32(op.info.ID), int32(base), int32(inLen), int32(outPtr), int32(outCap))
		if err != nil {
			return err
		}
		if written < 0 {
			outBuf, _ := inst.mem.Read(outPtr, min(outCap, 512))
			return decodeGuestError(written, op.info.Name, outBuf)
		}
		if uint32(written) > outCap {
			return ErrOutOfBoundsMemory
		}
		if int(written) < 16+byteLen {
			return ErrGuestBatchFailure
		}
		outMem, ok := inst.mem.Read(outPtr, uint32(written))
		if !ok {
			return ErrOutOfBoundsMemory
		}
		if err := validateOutFrameHeader(outMem, n, colType, uint32(n), true); err != nil {
			return err
		}
		unpack(outMem[16:16+byteLen], off, n)
		off += n
	}
	return nil
}

// EvalI64Binary evaluates a (BIGINT, BIGINT) -> BIGINT op with 0 B/op, 0 allocs/op.
func (op *Op) EvalI64Binary(ctx context.Context, a, b, dst []int64) error {
	if len(a) != len(b) {
		return ErrInvalidBatchLayout
	}
	if len(dst) < len(a) {
		return ErrOutputBufferTooSmall
	}
	return op.evalFixedBinary(ctx, len(a), ColI64,
		func(buf []byte, which, off, n int) {
			if which == 0 {
				packI64ToLE(buf, a[off:off+n])
			} else {
				packI64ToLE(buf, b[off:off+n])
			}
		},
		func(buf []byte, off, n int) { unpackLEToI64(dst[off:off+n], buf) })
}

// EvalF64Binary evaluates a (DOUBLE, DOUBLE) -> DOUBLE op with 0 B/op, 0 allocs/op.
func (op *Op) EvalF64Binary(ctx context.Context, a, b, dst []float64) error {
	if len(a) != len(b) {
		return ErrInvalidBatchLayout
	}
	if len(dst) < len(a) {
		return ErrOutputBufferTooSmall
	}
	return op.evalFixedBinary(ctx, len(a), ColF64,
		func(buf []byte, which, off, n int) {
			if which == 0 {
				packF64ToLE(buf, a[off:off+n])
			} else {
				packF64ToLE(buf, b[off:off+n])
			}
		},
		func(buf []byte, off, n int) { unpackLEToF64(dst[off:off+n], buf) })
}

func isVarBytesType(t ColType) bool {
	return t == ColText || t == ColBytes || t == ColJSON
}

// EvalBytes evaluates a TEXT/BYTEA/JSON -> TEXT/BYTEA/JSON op directly inside
// linear memory with 0 B/op, 0 allocs/op.
func (op *Op) EvalBytes(ctx context.Context, inData []byte, inOffsets []uint32, dstData []byte, dstOffsets []uint32) ([]byte, []uint32, error) {
	if op.info.Kind != OpScalar || len(op.info.Params) != 1 || len(op.info.Results) != 1 ||
		!isVarBytesType(op.info.Params[0].Type) || !isVarBytesType(op.info.Results[0].Type) {
		return nil, nil, fmt.Errorf("%w: op %q is not a unary bytes/text/json scalar", ErrSignatureMismatch, op.info.Name)
	}
	if len(inOffsets) == 0 {
		return nil, nil, ErrInvalidBatchLayout
	}
	count := len(inOffsets) - 1
	if len(dstOffsets) < count+1 {
		return nil, nil, ErrOutputBufferTooSmall
	}
	if count == 0 {
		dstOffsets[0] = 0
		return dstData[:0], dstOffsets[:1], nil
	}
	baseOff := inOffsets[0]
	endOff := inOffsets[count]
	if endOff < baseOff || uint64(endOff) > uint64(len(inData)) {
		return nil, nil, ErrInvalidBatchLayout
	}
	inType := op.info.Params[0].Type

	inst, err := op.ext.pool.Acquire(ctx)
	if err != nil {
		return nil, nil, err
	}
	defer op.ext.pool.Release(inst)

	base, end, err := op.arenaRegion(inst)
	if err != nil {
		return nil, nil, err
	}
	total := int(end - base)
	inPayload := int(endOff - baseOff)
	inOffBytes := (count + 1) * 4
	inLen := 16 + inOffBytes + inPayload
	if inLen >= total-16 {
		return nil, nil, ErrOutputBufferTooSmall
	}
	inMem, ok := inst.mem.Read(base, uint32(inLen))
	if !ok {
		return nil, nil, ErrOutOfBoundsMemory
	}
	binary.LittleEndian.PutUint32(inMem[0:4], uint32(count))
	binary.LittleEndian.PutUint16(inMem[4:6], 1)
	binary.LittleEndian.PutUint16(inMem[6:8], 0)
	writeColHeader(inMem, 8, inType, 0, uint32(inPayload))
	prev := baseOff
	for i := 0; i <= count; i++ {
		cur := inOffsets[i]
		if cur < prev || cur > endOff {
			return nil, nil, ErrInvalidBatchLayout
		}
		binary.LittleEndian.PutUint32(inMem[16+i*4:20+i*4], cur-baseOff)
		prev = cur
	}
	if inPayload > 0 {
		copy(inMem[16+inOffBytes:inLen], inData[baseOff:endOff])
	}

	outPtr := uint32(alignUp64(uint64(base)+uint64(inLen), 16))
	if outPtr >= end {
		return nil, nil, ErrOutputBufferTooSmall
	}
	outCap := end - outPtr
	written, err := inst.CallI32_5(ctx, op.ext.hInvoke, int32(op.info.ID), int32(base), int32(inLen), int32(outPtr), int32(outCap))
	if err != nil {
		return nil, nil, err
	}
	if written < 0 {
		outBuf, _ := inst.mem.Read(outPtr, min(outCap, 512))
		return nil, nil, decodeGuestError(written, op.info.Name, outBuf)
	}
	if uint32(written) > outCap {
		return nil, nil, ErrOutOfBoundsMemory
	}
	if int(written) < 16+inOffBytes {
		return nil, nil, ErrGuestBatchFailure
	}
	outMem, ok := inst.mem.Read(outPtr, uint32(written))
	if !ok {
		return nil, nil, ErrOutOfBoundsMemory
	}
	if err := validateOutFrameHeader(outMem, count, op.info.Results[0].Type, 0, false); err != nil {
		return nil, nil, err
	}
	outDataLenU := uint64(binary.LittleEndian.Uint32(outMem[12:16]))
	if uint64(16)+uint64(inOffBytes)+outDataLenU > uint64(written) {
		return nil, nil, ErrGuestBatchFailure
	}
	if outDataLenU > uint64(len(dstData)) {
		return nil, nil, ErrOutputBufferTooSmall
	}
	outDataLen := int(outDataLenU)
	prevOut := uint32(0)
	for i := 0; i <= count; i++ {
		v := binary.LittleEndian.Uint32(outMem[16+i*4 : 20+i*4])
		if i == 0 && v != 0 || v < prevOut || v > uint32(outDataLen) {
			return nil, nil, ErrGuestBatchFailure
		}
		dstOffsets[i] = v
		prevOut = v
	}
	if outDataLen > 0 {
		copy(dstData[:outDataLen], outMem[16+inOffBytes:16+inOffBytes+outDataLen])
	}
	return dstData[:outDataLen], dstOffsets[:count+1], nil
}

func (op *Op) evalBytesToFixed(ctx context.Context, inData []byte, inOffsets []uint32, wantOut ColType, elemBytes int, unpack func([]byte, int)) error {
	if op.info.Kind != OpScalar || len(op.info.Params) != 1 || len(op.info.Results) != 1 ||
		!isVarBytesType(op.info.Params[0].Type) || op.info.Results[0].Type != wantOut {
		return fmt.Errorf("%w: op %q is not a unary bytes->%s scalar", ErrSignatureMismatch, op.info.Name, wantOut)
	}
	if len(inOffsets) == 0 {
		return ErrInvalidBatchLayout
	}
	count := len(inOffsets) - 1
	if count == 0 {
		return nil
	}
	baseOff := inOffsets[0]
	endOff := inOffsets[count]
	if endOff < baseOff || uint64(endOff) > uint64(len(inData)) {
		return ErrInvalidBatchLayout
	}
	inst, err := op.ext.pool.Acquire(ctx)
	if err != nil {
		return err
	}
	defer op.ext.pool.Release(inst)

	base, end, err := op.arenaRegion(inst)
	if err != nil {
		return err
	}
	total := int(end - base)
	inPayload := int(endOff - baseOff)
	inOffBytes := (count + 1) * 4
	inLen := 16 + inOffBytes + inPayload
	outNeed := 16 + count*elemBytes
	if alignUpInt(inLen, 16)+outNeed > total {
		return ErrOutputBufferTooSmall
	}
	inMem, ok := inst.mem.Read(base, uint32(inLen))
	if !ok {
		return ErrOutOfBoundsMemory
	}
	binary.LittleEndian.PutUint32(inMem[0:4], uint32(count))
	binary.LittleEndian.PutUint16(inMem[4:6], 1)
	binary.LittleEndian.PutUint16(inMem[6:8], 0)
	writeColHeader(inMem, 8, op.info.Params[0].Type, 0, uint32(inPayload))
	prev := baseOff
	for i := 0; i <= count; i++ {
		cur := inOffsets[i]
		if cur < prev || cur > endOff {
			return ErrInvalidBatchLayout
		}
		binary.LittleEndian.PutUint32(inMem[16+i*4:20+i*4], cur-baseOff)
		prev = cur
	}
	if inPayload > 0 {
		copy(inMem[16+inOffBytes:inLen], inData[baseOff:endOff])
	}
	outPtr := uint32(alignUp64(uint64(base)+uint64(inLen), 16))
	outCap := end - outPtr
	written, err := inst.CallI32_5(ctx, op.ext.hInvoke, int32(op.info.ID), int32(base), int32(inLen), int32(outPtr), int32(outCap))
	if err != nil {
		return err
	}
	if written < 0 {
		outBuf, _ := inst.mem.Read(outPtr, min(outCap, 512))
		return decodeGuestError(written, op.info.Name, outBuf)
	}
	if uint32(written) > outCap {
		return ErrOutOfBoundsMemory
	}
	if int(written) < outNeed {
		return ErrGuestBatchFailure
	}
	outMem, ok := inst.mem.Read(outPtr, uint32(written))
	if !ok {
		return ErrOutOfBoundsMemory
	}
	if err := validateOutFrameHeader(outMem, count, wantOut, uint32(count), true); err != nil {
		return err
	}
	unpack(outMem[16:outNeed], count)
	return nil
}

// EvalBytesToBool evaluates a TEXT/BYTEA/JSON -> BOOLEAN op with 0 B/op, 0 allocs/op.
func (op *Op) EvalBytesToBool(ctx context.Context, inData []byte, inOffsets []uint32, dst []bool) error {
	if len(inOffsets) > 0 && len(dst) < len(inOffsets)-1 {
		return ErrOutputBufferTooSmall
	}
	return op.evalBytesToFixed(ctx, inData, inOffsets, ColBool, 1, func(buf []byte, n int) {
		for i := 0; i < n; i++ {
			dst[i] = buf[i] != 0
		}
	})
}

// EvalBytesToI64 evaluates a TEXT/BYTEA/JSON -> BIGINT op with 0 B/op, 0 allocs/op.
func (op *Op) EvalBytesToI64(ctx context.Context, inData []byte, inOffsets []uint32, dst []int64) error {
	if len(inOffsets) > 0 && len(dst) < len(inOffsets)-1 {
		return ErrOutputBufferTooSmall
	}
	return op.evalBytesToFixed(ctx, inData, inOffsets, ColI64, 8, func(buf []byte, n int) {
		unpackLEToI64(dst[:n], buf)
	})
}

// EvalBytesToF64 evaluates a TEXT/BYTEA/JSON -> DOUBLE op with 0 B/op, 0 allocs/op.
func (op *Op) EvalBytesToF64(ctx context.Context, inData []byte, inOffsets []uint32, dst []float64) error {
	if len(inOffsets) > 0 && len(dst) < len(inOffsets)-1 {
		return ErrOutputBufferTooSmall
	}
	return op.evalBytesToFixed(ctx, inData, inOffsets, ColF64, 8, func(buf []byte, n int) {
		unpackLEToF64(dst[:n], buf)
	})
}

// EvalVecPairF32 evaluates a (VECTOR, VECTOR) -> REAL op (typically backed by
// host SIMD NEON/AVX2 intrinsics) with 16-byte alignment and 0 B/op, 0 allocs/op.
func (op *Op) EvalVecPairF32(ctx context.Context, a, b []float32) (float32, error) {
	if op.info.Kind != OpScalar || len(op.info.Params) != 2 || len(op.info.Results) != 1 ||
		op.info.Params[0].Type != ColVecF32 || op.info.Params[1].Type != ColVecF32 || op.info.Results[0].Type != ColF32 {
		return 0, fmt.Errorf("%w: op %q is not a (vec_f32, vec_f32) -> f32 scalar", ErrSignatureMismatch, op.info.Name)
	}
	if len(a) != len(b) {
		return 0, ErrInvalidBatchLayout
	}
	if len(a) == 0 {
		return 0, nil
	}
	inst, err := op.ext.pool.Acquire(ctx)
	if err != nil {
		return 0, err
	}
	defer op.ext.pool.Release(inst)

	base, end, err := op.arenaRegion(inst)
	if err != nil {
		return 0, err
	}
	n := len(a)
	byteLen := n * 4
	// Col 0: hdr(8) + offs(8) + pad(0) + vec(byteLen) -> aligns next col hdr to 8
	col0Data := 32 // 8 batch hdr + 8 col hdr + 8 offs (2*u32) + 8 pad -> 16-byte aligned!
	col1Hdr := alignUpInt(col0Data+byteLen, 8)
	col1Offs := alignUpInt(col1Hdr+8, 16)
	col1Data := alignUpInt(col1Offs+8, 16)
	inLen := col1Data + byteLen
	outPtr := uint32(alignUp64(uint64(base)+uint64(inLen), 16))
	if uint64(outPtr)+20 > uint64(end) {
		return 0, ErrOutputBufferTooSmall
	}
	inMem, ok := inst.mem.Read(base, uint32(inLen))
	if !ok {
		return 0, ErrOutOfBoundsMemory
	}
	binary.LittleEndian.PutUint32(inMem[0:4], 1)
	binary.LittleEndian.PutUint16(inMem[4:6], 2)
	binary.LittleEndian.PutUint16(inMem[6:8], 0)

	writeColHeader(inMem, 8, ColVecF32, 0, uint32(n))
	binary.LittleEndian.PutUint32(inMem[16:20], 0)
	binary.LittleEndian.PutUint32(inMem[20:24], uint32(n))
	packF32ToLE(inMem[col0Data:col0Data+byteLen], a)

	writeColHeader(inMem, col1Hdr, ColVecF32, 0, uint32(n))
	binary.LittleEndian.PutUint32(inMem[col1Offs:col1Offs+4], 0)
	binary.LittleEndian.PutUint32(inMem[col1Offs+4:col1Offs+8], uint32(n))
	packF32ToLE(inMem[col1Data:col1Data+byteLen], b)

	outCap := end - outPtr
	written, err := inst.CallI32_5(ctx, op.ext.hInvoke, int32(op.info.ID), int32(base), int32(inLen), int32(outPtr), int32(outCap))
	if err != nil {
		return 0, err
	}
	if written < 0 {
		outBuf, _ := inst.mem.Read(outPtr, min(outCap, 512))
		return 0, decodeGuestError(written, op.info.Name, outBuf)
	}
	if uint32(written) > outCap {
		return 0, ErrOutOfBoundsMemory
	}
	if written < 20 {
		return 0, ErrGuestBatchFailure
	}
	outMem, ok := inst.mem.Read(outPtr, 20)
	if !ok {
		return 0, ErrOutOfBoundsMemory
	}
	if err := validateOutFrameHeader(outMem, 1, ColF32, 1, true); err != nil {
		return 0, err
	}
	return math.Float32frombits(binary.LittleEndian.Uint32(outMem[16:20])), nil
}

// NewAggregate allocates a new caller-owned AggregateHandle initialized by the guest.
func (op *Op) NewAggregate(ctx context.Context) (*AggregateHandle, error) {
	if op.info.Kind != OpAggregate {
		return nil, fmt.Errorf("%w: op %q is %s, not aggregate", ErrInvalidBatchLayout, op.info.Name, op.info.Kind)
	}
	if !op.ext.hAgg.valid {
		return nil, fmt.Errorf("%w: %s", ErrExportNotFound, ExportAgg)
	}
	if op.info.StateBytes == 0 {
		return nil, ErrInvalidBatchLayout
	}
	h := &AggregateHandle{
		op:    op,
		state: make([]byte, op.info.StateBytes),
	}
	if err := h.Reset(ctx); err != nil {
		return nil, err
	}
	return h, nil
}

// StateBytes returns the raw serializable aggregate accumulator bytes.
func (h *AggregateHandle) StateBytes() []byte { return h.state }

// Reset reinitializes the aggregate state via AggActionInit.
func (h *AggregateHandle) Reset(ctx context.Context) error {
	inst, err := h.op.ext.pool.Acquire(ctx)
	if err != nil {
		return err
	}
	defer h.op.ext.pool.Release(inst)

	base, end, err := h.op.arenaRegion(inst)
	if err != nil {
		return err
	}
	stateLen := uint32(len(h.state))
	if uint64(base)+uint64(stateLen) > uint64(end) {
		return ErrOutputBufferTooSmall
	}
	outPtr := uint32(alignUp64(uint64(base)+uint64(stateLen), 16))
	outCap := uint32(0)
	if outPtr < end {
		outCap = end - outPtr
	}
	res, err := inst.CallI32_8(ctx, h.op.ext.hAgg, int32(h.op.info.ID), AggActionInit, int32(base), int32(stateLen), 0, 0, int32(outPtr), int32(outCap))
	if err != nil {
		return err
	}
	if res < 0 {
		outBuf, _ := inst.mem.Read(outPtr, min(outCap, 512))
		return decodeGuestError(res, h.op.info.Name, outBuf)
	}
	stBuf, ok := inst.mem.Read(base, stateLen)
	if !ok {
		return ErrOutOfBoundsMemory
	}
	copy(h.state, stBuf)
	return nil
}

// Step folds a Batch of input rows into the aggregate state.
func (h *AggregateHandle) Step(ctx context.Context, in *Batch) error {
	if in == nil || in.RowCount == 0 {
		return nil
	}
	if len(in.Cols) != len(h.op.info.Params) {
		return fmt.Errorf("%w: aggregate %q expects %d columns, got %d", ErrInvalidBatchLayout, h.op.info.Name, len(h.op.info.Params), len(in.Cols))
	}
	inst, err := h.op.ext.pool.Acquire(ctx)
	if err != nil {
		return err
	}
	defer h.op.ext.pool.Release(inst)

	base, end, err := h.op.arenaRegion(inst)
	if err != nil {
		return err
	}
	stateLen := uint32(len(h.state))
	inPtr := uint32(alignUp64(uint64(base)+uint64(stateLen), 16))
	if inPtr >= end {
		return ErrOutputBufferTooSmall
	}
	errReserve := uint32(min(512, int(end-inPtr)/4))
	inCap := end - inPtr - errReserve

	stBuf, ok := inst.mem.Read(base, stateLen)
	if !ok {
		return ErrOutOfBoundsMemory
	}
	copy(stBuf, h.state)

	inBuf, ok := inst.mem.Read(inPtr, inCap)
	if !ok {
		return ErrOutOfBoundsMemory
	}
	inLen, err := encodeBatchFrame(inBuf, in.RowCount, in.Cols, packI64ToLE, packF64ToLE, packF32ToLE)
	if err != nil {
		return err
	}
	outPtr := end - errReserve
	res, err := inst.CallI32_8(ctx, h.op.ext.hAgg, int32(h.op.info.ID), AggActionStep, int32(base), int32(stateLen), int32(inPtr), int32(inLen), int32(outPtr), int32(errReserve))
	if err != nil {
		return err
	}
	if res < 0 {
		outBuf, _ := inst.mem.Read(outPtr, errReserve)
		return decodeGuestError(res, h.op.info.Name, outBuf)
	}
	stBuf, ok = inst.mem.Read(base, stateLen)
	if !ok {
		return ErrOutOfBoundsMemory
	}
	copy(h.state, stBuf)
	return nil
}

// Merge folds another compatible AggregateHandle's partial state into h.
func (h *AggregateHandle) Merge(ctx context.Context, other *AggregateHandle) error {
	if other == nil || len(other.state) != len(h.state) {
		return ErrInvalidBatchLayout
	}
	inst, err := h.op.ext.pool.Acquire(ctx)
	if err != nil {
		return err
	}
	defer h.op.ext.pool.Release(inst)

	base, end, err := h.op.arenaRegion(inst)
	if err != nil {
		return err
	}
	stateLen := uint32(len(h.state))
	srcPtr := uint32(alignUp64(uint64(base)+uint64(stateLen), 16))
	outPtr := uint32(alignUp64(uint64(srcPtr)+uint64(stateLen), 16))
	if outPtr >= end {
		return ErrOutputBufferTooSmall
	}
	outCap := end - outPtr
	dstBuf, ok := inst.mem.Read(base, stateLen)
	if !ok {
		return ErrOutOfBoundsMemory
	}
	copy(dstBuf, h.state)
	srcBuf, ok := inst.mem.Read(srcPtr, stateLen)
	if !ok {
		return ErrOutOfBoundsMemory
	}
	copy(srcBuf, other.state)

	res, err := inst.CallI32_8(ctx, h.op.ext.hAgg, int32(h.op.info.ID), AggActionMerge, int32(base), int32(stateLen), int32(srcPtr), int32(stateLen), int32(outPtr), int32(outCap))
	if err != nil {
		return err
	}
	if res < 0 {
		outBuf, _ := inst.mem.Read(outPtr, min(outCap, 512))
		return decodeGuestError(res, h.op.info.Name, outBuf)
	}
	dstBuf, ok = inst.mem.Read(base, stateLen)
	if !ok {
		return ErrOutOfBoundsMemory
	}
	copy(h.state, dstBuf)
	return nil
}

// Finalize computes the final scalar Value from h's accumulated state.
func (h *AggregateHandle) Finalize(ctx context.Context) (Value, error) {
	inst, err := h.op.ext.pool.Acquire(ctx)
	if err != nil {
		return Value{}, err
	}
	defer h.op.ext.pool.Release(inst)

	base, end, err := h.op.arenaRegion(inst)
	if err != nil {
		return Value{}, err
	}
	stateLen := uint32(len(h.state))
	outPtr := uint32(alignUp64(uint64(base)+uint64(stateLen), 16))
	if outPtr >= end {
		return Value{}, ErrOutputBufferTooSmall
	}
	outCap := end - outPtr
	stBuf, ok := inst.mem.Read(base, stateLen)
	if !ok {
		return Value{}, ErrOutOfBoundsMemory
	}
	copy(stBuf, h.state)

	written, err := inst.CallI32_8(ctx, h.op.ext.hAgg, int32(h.op.info.ID), AggActionFinalize, int32(base), int32(stateLen), 0, 0, int32(outPtr), int32(outCap))
	if err != nil {
		return Value{}, err
	}
	if written < 0 {
		outBuf, _ := inst.mem.Read(outPtr, min(outCap, 512))
		return Value{}, decodeGuestError(written, h.op.info.Name, outBuf)
	}
	if uint32(written) > outCap {
		return Value{}, ErrOutOfBoundsMemory
	}
	outBuf, ok := inst.mem.Read(outPtr, uint32(written))
	if !ok {
		return Value{}, ErrOutOfBoundsMemory
	}
	var out Batch
	if err := decodeBatchFrame(outBuf, &out, unpackLEToI64, unpackLEToF64, unpackLEToF32); err != nil {
		return Value{}, err
	}
	if out.RowCount == 0 || len(out.Cols) == 0 {
		if len(h.op.info.Results) > 0 {
			return NullVal(h.op.info.Results[0].Type), nil
		}
		return Value{IsNull: true}, nil
	}
	return out.RowValue(0, 0), nil
}
