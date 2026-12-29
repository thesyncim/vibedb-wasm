package wasmext

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
)

// Extension ABI v1 export names and binary frame constants.
const (
	ExportManifest = "vibedb_manifest"
	ExportInvoke   = "vibedb_invoke"
	ExportAgg      = "vibedb_agg"
	HostCallExport = "vibedb_host_call"

	ManifestMagic    = "VDBX"
	ABIVersion       = uint16(1)
	ColFlagHasNulls  = uint8(1 << 0)
	ColFlagBroadcast = uint8(1 << 1)
	OutFlagHasRowMap = uint16(1 << 0)

	AggActionInit     int32 = 0
	AggActionStep     int32 = 1
	AggActionMerge    int32 = 2
	AggActionFinalize int32 = 3

	MaxOpParams  = 8
	MaxOpResults = 8
)

// ColType identifies a column/value type in VibeDB Extension ABI v1.
type ColType uint8

const (
	ColI64    ColType = 1
	ColF64    ColType = 2
	ColF32    ColType = 3
	ColBool   ColType = 4
	ColText   ColType = 5
	ColBytes  ColType = 6
	ColJSON   ColType = 7
	ColVecF32 ColType = 8
)

// String returns the canonical short name of the column type.
func (t ColType) String() string {
	switch t {
	case ColI64:
		return "i64"
	case ColF64:
		return "f64"
	case ColF32:
		return "f32"
	case ColBool:
		return "bool"
	case ColText:
		return "text"
	case ColBytes:
		return "bytes"
	case ColJSON:
		return "json"
	case ColVecF32:
		return "vec_f32"
	default:
		return fmt.Sprintf("col(%d)", t)
	}
}

// SQLType returns the corresponding PostgreSQL/VibeDB SQL type name.
func (t ColType) SQLType() string {
	switch t {
	case ColI64:
		return "BIGINT"
	case ColF64:
		return "DOUBLE"
	case ColF32:
		return "REAL"
	case ColBool:
		return "BOOLEAN"
	case ColText:
		return "TEXT"
	case ColBytes:
		return "BYTEA"
	case ColJSON:
		return "JSONB"
	case ColVecF32:
		return "VECTOR"
	default:
		return "TEXT"
	}
}

// OpKind distinguishes scalar, aggregate, and table-valued operations.
type OpKind uint8

const (
	OpScalar    OpKind = 1
	OpAggregate OpKind = 2
	OpTable     OpKind = 3
)

// String returns the human-readable operation kind.
func (k OpKind) String() string {
	switch k {
	case OpScalar:
		return "scalar"
	case OpAggregate:
		return "aggregate"
	case OpTable:
		return "table"
	default:
		return fmt.Sprintf("op(%d)", k)
	}
}

// OpFlags encodes SQL execution metadata declared by a guest operation.
type OpFlags uint8

const (
	OpFlagStrict        OpFlags = 1 << 0
	OpFlagDeterministic OpFlags = 1 << 1
	OpFlagVolatile      OpFlags = 1 << 2
)

// ParamSpec describes one typed parameter or result column of an operation.
type ParamSpec struct {
	Name string
	Type ColType
}

// ExtensionInfo describes a self-describing Extension ABI v1 module.
type ExtensionInfo struct {
	Name    string
	Version string
	Doc     string
}

// OpInfo describes one operation declared in a module's VDBX manifest.
type OpInfo struct {
	ID         uint16
	Kind       OpKind
	Flags      OpFlags
	StateBytes uint32
	Name       string
	Doc        string
	Params     []ParamSpec
	Results    []ParamSpec
}

// Strict reports whether any NULL input yields NULL output automatically.
func (o OpInfo) Strict() bool { return o.Flags&OpFlagStrict != 0 }

// Deterministic reports whether identical inputs always yield identical output.
func (o OpInfo) Deterministic() bool { return o.Flags&OpFlagDeterministic != 0 }

// Volatile reports whether the operation has side effects or non-deterministic output.
func (o OpInfo) Volatile() bool { return o.Flags&OpFlagVolatile != 0 }

// GuestError is a structured error returned by a guest operation or host capability.
type GuestError struct {
	Code    int32
	Op      string
	Message string
}

func (e *GuestError) Error() string {
	if e.Op != "" && e.Message != "" {
		return fmt.Sprintf("wasmext: %s: %s", e.Op, e.Message)
	}
	if e.Message != "" {
		return fmt.Sprintf("wasmext: %s", e.Message)
	}
	if e.Op != "" {
		return fmt.Sprintf("wasmext: guest error %d in %s", e.Code, e.Op)
	}
	return fmt.Sprintf("wasmext: guest error %d", e.Code)
}

func (e *GuestError) Is(target error) bool {
	return target == ErrGuestBatchFailure || (e.Code == GuestErrOutputTooSmall && target == ErrOutputBufferTooSmall)
}

// HostCap defines a safe, zero-unsafe host capability callable by guest code
// via vibedb.vibedb_host_call. Request and response slices alias linear memory
// directly for the duration of Fn and must not be retained after Fn returns.
type HostCap struct {
	Name string
	Fn   func(ctx context.Context, req, dst []byte) (int, error)
}

// StaticKV builds a read-only zero-allocation key-value lookup HostCap.
// Missing keys return (0, nil).
func StaticKV(name string, entries map[string]string) HostCap {
	frozen := make(map[string][]byte, len(entries))
	for k, v := range entries {
		frozen[k] = []byte(v)
	}
	return HostCap{
		Name: name,
		Fn: func(_ context.Context, req, dst []byte) (int, error) {
			val, ok := frozen[string(req)]
			if !ok {
				return 0, nil
			}
			if len(val) > len(dst) {
				return 0, ErrOutputBufferTooSmall
			}
			return copy(dst, val), nil
		},
	}
}

// Value is a compact tagged scalar value used by Op.Call and AggregateHandle.Finalize.
type Value struct {
	Type   ColType
	IsNull bool
	I64    int64
	F64    float64
	F32    float32
	Bool   bool
	Bytes  []byte
	VecF32 []float32
}

// NullVal constructs a typed NULL Value.
func NullVal(t ColType) Value { return Value{Type: t, IsNull: true} }

// I64Val constructs a BIGINT Value.
func I64Val(v int64) Value { return Value{Type: ColI64, I64: v} }

// F64Val constructs a DOUBLE Value.
func F64Val(v float64) Value { return Value{Type: ColF64, F64: v} }

// F32Val constructs a REAL Value.
func F32Val(v float32) Value { return Value{Type: ColF32, F32: v} }

// BoolVal constructs a BOOLEAN Value.
func BoolVal(v bool) Value { return Value{Type: ColBool, Bool: v} }

// TextVal constructs a TEXT Value from a string.
func TextVal(v string) Value { return Value{Type: ColText, Bytes: []byte(v)} }

// TextBytesVal constructs a TEXT Value from a byte slice without copying.
func TextBytesVal(v []byte) Value { return Value{Type: ColText, Bytes: v} }

// BytesVal constructs a BYTEA Value without copying.
func BytesVal(v []byte) Value { return Value{Type: ColBytes, Bytes: v} }

// JSONVal constructs a JSON Value from a string.
func JSONVal(v string) Value { return Value{Type: ColJSON, Bytes: []byte(v)} }

// JSONBytesVal constructs a JSON Value from raw UTF-8 JSON bytes without copying.
func JSONBytesVal(v []byte) Value { return Value{Type: ColJSON, Bytes: v} }

// VecF32Val constructs a float32 VECTOR Value without copying.
func VecF32Val(v []float32) Value { return Value{Type: ColVecF32, VecF32: v} }

// Text returns the string view of a Text/Bytes/JSON Value.
func (v Value) Text() string { return string(v.Bytes) }

// Column holds one typed columnar slice (or single-element broadcast constant)
// plus an optional NULL validity bitset (bit r = 1 means row r IS NULL).
type Column struct {
	Type       ColType
	Broadcast  bool
	Nulls      []byte
	I64        []int64
	F64        []float64
	F32        []float32
	Bool       []bool
	Data       []byte
	Offsets    []uint32
	VecF32     []float32
	VecOffsets []uint32
}

func (c *Column) isNull(row int) bool {
	if len(c.Nulls) == 0 {
		return false
	}
	if c.Broadcast {
		row = 0
	}
	byteIdx := row >> 3
	if byteIdx >= len(c.Nulls) {
		return false
	}
	return c.Nulls[byteIdx]&(1<<uint(row&7)) != 0
}

func (c *Column) setNull(row int, isNull bool) {
	if len(c.Nulls) == 0 && !isNull {
		return
	}
	need := (row >> 3) + 1
	if len(c.Nulls) < need {
		grown := make([]byte, need)
		copy(grown, c.Nulls)
		c.Nulls = grown
	}
	if isNull {
		c.Nulls[row>>3] |= 1 << uint(row&7)
	} else {
		c.Nulls[row>>3] &^= 1 << uint(row&7)
	}
}

// ElemBytes returns the byte slice for row i of a Text/Bytes/JSON column.
func (c *Column) ElemBytes(row int) []byte {
	if c.Broadcast {
		row = 0
	}
	if row < 0 || row+1 >= len(c.Offsets) {
		return nil
	}
	return c.Data[c.Offsets[row]:c.Offsets[row+1]]
}

// ElemText returns the string for row i of a Text/Bytes/JSON column.
func (c *Column) ElemText(row int) string {
	return string(c.ElemBytes(row))
}

// ElemVec returns the float32 slice for row i of a VecF32 column.
func (c *Column) ElemVec(row int) []float32 {
	if c.Broadcast {
		row = 0
	}
	if row < 0 || row+1 >= len(c.VecOffsets) {
		return nil
	}
	return c.VecF32[c.VecOffsets[row]:c.VecOffsets[row+1]]
}

// ValueAt returns row i as a Value.
func (c *Column) ValueAt(row int) Value {
	if c.isNull(row) {
		return NullVal(c.Type)
	}
	idx := row
	if c.Broadcast {
		idx = 0
	}
	switch c.Type {
	case ColI64:
		if idx < len(c.I64) {
			return I64Val(c.I64[idx])
		}
	case ColF64:
		if idx < len(c.F64) {
			return F64Val(c.F64[idx])
		}
	case ColF32:
		if idx < len(c.F32) {
			return F32Val(c.F32[idx])
		}
	case ColBool:
		if idx < len(c.Bool) {
			return BoolVal(c.Bool[idx])
		}
	case ColText, ColBytes, ColJSON:
		return Value{Type: c.Type, Bytes: c.ElemBytes(idx)}
	case ColVecF32:
		return Value{Type: ColVecF32, VecF32: c.ElemVec(idx)}
	}
	return NullVal(c.Type)
}

// Batch is a reusable columnar container for Op.EvalBatch, AggregateHandle.Step,
// and table-valued function outputs (with RowMap mapping output rows to input rows).
type Batch struct {
	RowCount int
	Cols     []Column
	RowMap   []uint32
}

// Reset clears row count and column list while retaining slice backing arrays.
func (b *Batch) Reset() {
	b.RowCount = 0
	b.Cols = b.Cols[:0]
	b.RowMap = b.RowMap[:0]
}

// AddI64 appends a BIGINT column.
func (b *Batch) AddI64(vals []int64, nulls ...[]byte) {
	var n []byte
	if len(nulls) > 0 {
		n = nulls[0]
	}
	b.Cols = append(b.Cols, Column{Type: ColI64, I64: vals, Nulls: n})
	if len(vals) > b.RowCount {
		b.RowCount = len(vals)
	}
}

// AddConstI64 appends a broadcast BIGINT constant column.
func (b *Batch) AddConstI64(v int64) {
	b.Cols = append(b.Cols, Column{Type: ColI64, Broadcast: true, I64: []int64{v}})
}

// AddF64 appends a DOUBLE column.
func (b *Batch) AddF64(vals []float64, nulls ...[]byte) {
	var n []byte
	if len(nulls) > 0 {
		n = nulls[0]
	}
	b.Cols = append(b.Cols, Column{Type: ColF64, F64: vals, Nulls: n})
	if len(vals) > b.RowCount {
		b.RowCount = len(vals)
	}
}

// AddConstF64 appends a broadcast DOUBLE constant column.
func (b *Batch) AddConstF64(v float64) {
	b.Cols = append(b.Cols, Column{Type: ColF64, Broadcast: true, F64: []float64{v}})
}

// AddF32 appends a REAL column.
func (b *Batch) AddF32(vals []float32, nulls ...[]byte) {
	var n []byte
	if len(nulls) > 0 {
		n = nulls[0]
	}
	b.Cols = append(b.Cols, Column{Type: ColF32, F32: vals, Nulls: n})
	if len(vals) > b.RowCount {
		b.RowCount = len(vals)
	}
}

// AddBool appends a BOOLEAN column.
func (b *Batch) AddBool(vals []bool, nulls ...[]byte) {
	var n []byte
	if len(nulls) > 0 {
		n = nulls[0]
	}
	b.Cols = append(b.Cols, Column{Type: ColBool, Bool: vals, Nulls: n})
	if len(vals) > b.RowCount {
		b.RowCount = len(vals)
	}
}

// AddConstBool appends a broadcast BOOLEAN constant column.
func (b *Batch) AddConstBool(v bool) {
	b.Cols = append(b.Cols, Column{Type: ColBool, Broadcast: true, Bool: []bool{v}})
}

func (b *Batch) addVarBytes(t ColType, data []byte, offsets []uint32, nulls []byte) {
	b.Cols = append(b.Cols, Column{Type: t, Data: data, Offsets: offsets, Nulls: nulls})
	if len(offsets) > 0 && len(offsets)-1 > b.RowCount {
		b.RowCount = len(offsets) - 1
	}
}

// AddText appends a packed TEXT column.
func (b *Batch) AddText(data []byte, offsets []uint32, nulls ...[]byte) {
	var n []byte
	if len(nulls) > 0 {
		n = nulls[0]
	}
	b.addVarBytes(ColText, data, offsets, n)
}

// AddBytes appends a packed BYTEA column.
func (b *Batch) AddBytes(data []byte, offsets []uint32, nulls ...[]byte) {
	var n []byte
	if len(nulls) > 0 {
		n = nulls[0]
	}
	b.addVarBytes(ColBytes, data, offsets, n)
}

// AddJSON appends a packed JSON column.
func (b *Batch) AddJSON(data []byte, offsets []uint32, nulls ...[]byte) {
	var n []byte
	if len(nulls) > 0 {
		n = nulls[0]
	}
	b.addVarBytes(ColJSON, data, offsets, n)
}

// AddConstText appends a broadcast TEXT constant column.
func (b *Batch) AddConstText(s string) {
	b.Cols = append(b.Cols, Column{
		Type:      ColText,
		Broadcast: true,
		Data:      []byte(s),
		Offsets:   []uint32{0, uint32(len(s))},
	})
}

// AddConstBytes appends a broadcast BYTEA constant column.
func (b *Batch) AddConstBytes(data []byte) {
	b.Cols = append(b.Cols, Column{
		Type:      ColBytes,
		Broadcast: true,
		Data:      data,
		Offsets:   []uint32{0, uint32(len(data))},
	})
}

// AddVecF32 appends a packed float32 VECTOR column.
func (b *Batch) AddVecF32(vals []float32, offsets []uint32, nulls ...[]byte) {
	var n []byte
	if len(nulls) > 0 {
		n = nulls[0]
	}
	b.Cols = append(b.Cols, Column{Type: ColVecF32, VecF32: vals, VecOffsets: offsets, Nulls: n})
	if len(offsets) > 0 && len(offsets)-1 > b.RowCount {
		b.RowCount = len(offsets) - 1
	}
}

// AddConstVecF32 appends a broadcast float32 VECTOR constant column.
func (b *Batch) AddConstVecF32(v []float32) {
	b.Cols = append(b.Cols, Column{
		Type:       ColVecF32,
		Broadcast:  true,
		VecF32:     v,
		VecOffsets: []uint32{0, uint32(len(v))},
	})
}

// RowValue returns the Value at (col, row).
func (b *Batch) RowValue(col, row int) Value {
	return b.Cols[col].ValueAt(row)
}

func alignUpInt(v, align int) int {
	return (v + align - 1) &^ (align - 1)
}

// decodeManifest parses a binary VDBX Extension ABI v1 manifest.
func decodeManifest(buf []byte) (ExtensionInfo, []OpInfo, error) {
	if len(buf) < 12 {
		return ExtensionInfo{}, nil, fmt.Errorf("%w: manifest truncated (%d bytes)", ErrScratchUnavailable, len(buf))
	}
	if string(buf[0:4]) != ManifestMagic {
		return ExtensionInfo{}, nil, fmt.Errorf("%w: bad manifest magic %q", ErrScratchUnavailable, string(buf[0:4]))
	}
	ver := binary.LittleEndian.Uint16(buf[4:6])
	if ver != ABIVersion {
		return ExtensionInfo{}, nil, fmt.Errorf("%w: unsupported ABI version %d (want %d)", ErrScratchUnavailable, ver, ABIVersion)
	}
	opCount := int(binary.LittleEndian.Uint16(buf[6:8]))
	pos := 12

	readStr := func() (string, error) {
		if pos+2 > len(buf) {
			return "", errors.New("truncated string length")
		}
		n := int(binary.LittleEndian.Uint16(buf[pos : pos+2]))
		pos += 2
		if pos+n > len(buf) {
			return "", errors.New("truncated string body")
		}
		s := string(buf[pos : pos+n])
		pos += n
		return s, nil
	}

	var info ExtensionInfo
	var err error
	if info.Name, err = readStr(); err != nil {
		return ExtensionInfo{}, nil, fmt.Errorf("%w: manifest ext name: %v", ErrScratchUnavailable, err)
	}
	if info.Version, err = readStr(); err != nil {
		return ExtensionInfo{}, nil, fmt.Errorf("%w: manifest ext version: %v", ErrScratchUnavailable, err)
	}
	if info.Doc, err = readStr(); err != nil {
		return ExtensionInfo{}, nil, fmt.Errorf("%w: manifest ext doc: %v", ErrScratchUnavailable, err)
	}

	ops := make([]OpInfo, opCount)
	for i := 0; i < opCount; i++ {
		if pos+8 > len(buf) {
			return ExtensionInfo{}, nil, fmt.Errorf("%w: manifest op %d header truncated", ErrScratchUnavailable, i)
		}
		op := OpInfo{
			ID:         binary.LittleEndian.Uint16(buf[pos : pos+2]),
			Kind:       OpKind(buf[pos+2]),
			Flags:      OpFlags(buf[pos+3]),
			StateBytes: binary.LittleEndian.Uint32(buf[pos+4 : pos+8]),
		}
		pos += 8
		if int(op.ID) != i {
			return ExtensionInfo{}, nil, fmt.Errorf("%w: manifest op id mismatch (got %d, want %d)", ErrScratchUnavailable, op.ID, i)
		}
		if op.Name, err = readStr(); err != nil {
			return ExtensionInfo{}, nil, fmt.Errorf("%w: manifest op %d name: %v", ErrScratchUnavailable, i, err)
		}
		if op.Doc, err = readStr(); err != nil {
			return ExtensionInfo{}, nil, fmt.Errorf("%w: manifest op %d doc: %v", ErrScratchUnavailable, i, err)
		}
		if pos >= len(buf) {
			return ExtensionInfo{}, nil, fmt.Errorf("%w: manifest op %d param count truncated", ErrScratchUnavailable, i)
		}
		np := int(buf[pos])
		pos++
		if np > MaxOpParams {
			return ExtensionInfo{}, nil, fmt.Errorf("%w: op %q has %d params (max %d)", ErrScratchUnavailable, op.Name, np, MaxOpParams)
		}
		if np > 0 {
			op.Params = make([]ParamSpec, np)
			for j := 0; j < np; j++ {
				if pos >= len(buf) {
					return ExtensionInfo{}, nil, fmt.Errorf("%w: op %q param %d truncated", ErrScratchUnavailable, op.Name, j)
				}
				ct := ColType(buf[pos])
				pos++
				pname, err := readStr()
				if err != nil {
					return ExtensionInfo{}, nil, fmt.Errorf("%w: op %q param %d name: %v", ErrScratchUnavailable, op.Name, j, err)
				}
				op.Params[j] = ParamSpec{Name: pname, Type: ct}
			}
		}
		if pos >= len(buf) {
			return ExtensionInfo{}, nil, fmt.Errorf("%w: manifest op %d result count truncated", ErrScratchUnavailable, i)
		}
		nr := int(buf[pos])
		pos++
		if nr > MaxOpResults {
			return ExtensionInfo{}, nil, fmt.Errorf("%w: op %q has %d results (max %d)", ErrScratchUnavailable, op.Name, nr, MaxOpResults)
		}
		if nr > 0 {
			op.Results = make([]ParamSpec, nr)
			for j := 0; j < nr; j++ {
				if pos >= len(buf) {
					return ExtensionInfo{}, nil, fmt.Errorf("%w: op %q result %d truncated", ErrScratchUnavailable, op.Name, j)
				}
				ct := ColType(buf[pos])
				pos++
				rname, err := readStr()
				if err != nil {
					return ExtensionInfo{}, nil, fmt.Errorf("%w: op %q result %d name: %v", ErrScratchUnavailable, op.Name, j, err)
				}
				op.Results[j] = ParamSpec{Name: rname, Type: ct}
			}
		}
		ops[i] = op
	}
	return info, ops, nil
}

// decodeGuestError extracts a structured UTF-8 message written as [4B len][utf8]
// from buf when a guest call returns a negative status code.
func decodeGuestError(code int32, opName string, buf []byte) error {
	if code == GuestErrOutputTooSmall {
		return &GuestError{Code: code, Op: opName, Message: "output buffer too small"}
	}
	var msg string
	if len(buf) >= 4 {
		n := int(binary.LittleEndian.Uint32(buf[0:4]))
		if n > 0 && 4+n <= len(buf) {
			msg = string(buf[4 : 4+n])
		}
	}
	return &GuestError{Code: code, Op: opName, Message: msg}
}

// encodeBatchFrame serializes a Batch into dst (assumed 16-byte aligned in WASM
// linear memory) and returns the encoded byte length.
func encodeBatchFrame(dst []byte, rowCount int, cols []Column, packI64 func([]byte, []int64), packF64 func([]byte, []float64), packF32 func([]byte, []float32)) (int, error) {
	if len(dst) < 8 {
		return 0, ErrOutputBufferTooSmall
	}
	binary.LittleEndian.PutUint32(dst[0:4], uint32(rowCount))
	binary.LittleEndian.PutUint16(dst[4:6], uint16(len(cols)))
	binary.LittleEndian.PutUint16(dst[6:8], 0)
	pos := 8

	for i := range cols {
		c := &cols[i]
		var flags uint8
		elemCount := rowCount
		if c.Broadcast {
			flags |= ColFlagBroadcast
			elemCount = 1
		}
		hasNulls := len(c.Nulls) > 0
		if hasNulls {
			flags |= ColFlagHasNulls
		}

		pos = alignUpInt(pos, 8)
		if pos+8 > len(dst) {
			return 0, ErrOutputBufferTooSmall
		}
		hdrPos := pos
		pos += 8

		if hasNulls {
			nullBytes := (elemCount + 7) / 8
			if pos+nullBytes > len(dst) {
				return 0, ErrOutputBufferTooSmall
			}
			n := copy(dst[pos:pos+nullBytes], c.Nulls)
			if n < nullBytes {
				clear(dst[pos+n : pos+nullBytes])
			}
			pos += nullBytes
		}

		var dataCount uint32
		switch c.Type {
		case ColI64:
			if len(c.I64) < elemCount {
				return 0, fmt.Errorf("%w: i64 column %d has %d values, want %d", ErrInvalidBatchLayout, i, len(c.I64), elemCount)
			}
			pos = alignUpInt(pos, 16)
			byteLen := elemCount * 8
			if pos+byteLen > len(dst) {
				return 0, ErrOutputBufferTooSmall
			}
			if elemCount > 0 {
				packI64(dst[pos:pos+byteLen], c.I64[:elemCount])
			}
			pos += byteLen
			dataCount = uint32(elemCount)

		case ColF64:
			if len(c.F64) < elemCount {
				return 0, fmt.Errorf("%w: f64 column %d has %d values, want %d", ErrInvalidBatchLayout, i, len(c.F64), elemCount)
			}
			pos = alignUpInt(pos, 16)
			byteLen := elemCount * 8
			if pos+byteLen > len(dst) {
				return 0, ErrOutputBufferTooSmall
			}
			if elemCount > 0 {
				packF64(dst[pos:pos+byteLen], c.F64[:elemCount])
			}
			pos += byteLen
			dataCount = uint32(elemCount)

		case ColF32:
			if len(c.F32) < elemCount {
				return 0, fmt.Errorf("%w: f32 column %d has %d values, want %d", ErrInvalidBatchLayout, i, len(c.F32), elemCount)
			}
			pos = alignUpInt(pos, 16)
			byteLen := elemCount * 4
			if pos+byteLen > len(dst) {
				return 0, ErrOutputBufferTooSmall
			}
			if elemCount > 0 {
				packF32(dst[pos:pos+byteLen], c.F32[:elemCount])
			}
			pos += byteLen
			dataCount = uint32(elemCount)

		case ColBool:
			if len(c.Bool) < elemCount {
				return 0, fmt.Errorf("%w: bool column %d has %d values, want %d", ErrInvalidBatchLayout, i, len(c.Bool), elemCount)
			}
			pos = alignUpInt(pos, 16)
			if pos+elemCount > len(dst) {
				return 0, ErrOutputBufferTooSmall
			}
			for r := 0; r < elemCount; r++ {
				if c.Bool[r] {
					dst[pos+r] = 1
				} else {
					dst[pos+r] = 0
				}
			}
			pos += elemCount
			dataCount = uint32(elemCount)

		case ColText, ColBytes, ColJSON:
			if len(c.Offsets) < elemCount+1 {
				return 0, fmt.Errorf("%w: varlen column %d has %d offsets, want %d", ErrInvalidBatchLayout, i, len(c.Offsets), elemCount+1)
			}
			baseOff := c.Offsets[0]
			endOff := c.Offsets[elemCount]
			if endOff < baseOff || int(endOff) > len(c.Data) {
				return 0, fmt.Errorf("%w: varlen column %d offsets out of bounds", ErrInvalidBatchLayout, i)
			}
			payloadLen := int(endOff - baseOff)
			pos = alignUpInt(pos, 16)
			offBytes := (elemCount + 1) * 4
			if pos+offBytes+payloadLen > len(dst) {
				return 0, ErrOutputBufferTooSmall
			}
			prev := baseOff
			for r := 0; r <= elemCount; r++ {
				cur := c.Offsets[r]
				if cur < prev || cur > endOff {
					return 0, fmt.Errorf("%w: varlen column %d offsets non-monotonic", ErrInvalidBatchLayout, i)
				}
				binary.LittleEndian.PutUint32(dst[pos+r*4:pos+r*4+4], cur-baseOff)
				prev = cur
			}
			pos += offBytes
			if payloadLen > 0 {
				copy(dst[pos:pos+payloadLen], c.Data[baseOff:endOff])
				pos += payloadLen
			}
			dataCount = uint32(payloadLen)

		case ColVecF32:
			if len(c.VecOffsets) < elemCount+1 {
				return 0, fmt.Errorf("%w: vec_f32 column %d has %d offsets, want %d", ErrInvalidBatchLayout, i, len(c.VecOffsets), elemCount+1)
			}
			baseOff := c.VecOffsets[0]
			endOff := c.VecOffsets[elemCount]
			if endOff < baseOff || int(endOff) > len(c.VecF32) {
				return 0, fmt.Errorf("%w: vec_f32 column %d offsets out of bounds", ErrInvalidBatchLayout, i)
			}
			totalFloats := int(endOff - baseOff)
			pos = alignUpInt(pos, 16)
			offBytes := (elemCount + 1) * 4
			if pos+offBytes > len(dst) {
				return 0, ErrOutputBufferTooSmall
			}
			prev := baseOff
			for r := 0; r <= elemCount; r++ {
				cur := c.VecOffsets[r]
				if cur < prev || cur > endOff {
					return 0, fmt.Errorf("%w: vec_f32 column %d offsets non-monotonic", ErrInvalidBatchLayout, i)
				}
				binary.LittleEndian.PutUint32(dst[pos+r*4:pos+r*4+4], cur-baseOff)
				prev = cur
			}
			pos += offBytes
			pos = alignUpInt(pos, 16)
			byteLen := totalFloats * 4
			if pos+byteLen > len(dst) {
				return 0, ErrOutputBufferTooSmall
			}
			if totalFloats > 0 {
				packF32(dst[pos:pos+byteLen], c.VecF32[baseOff:endOff])
				pos += byteLen
			}
			dataCount = uint32(totalFloats)

		default:
			return 0, fmt.Errorf("%w: unsupported column type %d", ErrInvalidBatchLayout, c.Type)
		}

		dst[hdrPos] = uint8(c.Type)
		dst[hdrPos+1] = flags
		dst[hdrPos+2] = 0
		dst[hdrPos+3] = 0
		binary.LittleEndian.PutUint32(dst[hdrPos+4:hdrPos+8], dataCount)
	}
	return pos, nil
}

// decodeBatchFrame decodes a binary output batch frame into out, reusing
// existing column slice capacities when large enough.
func decodeBatchFrame(src []byte, out *Batch, unpackI64 func([]int64, []byte), unpackF64 func([]float64, []byte), unpackF32 func([]float32, []byte)) error {
	if len(src) < 8 {
		return ErrGuestBatchFailure
	}
	rowCount := int(binary.LittleEndian.Uint32(src[0:4]))
	colCount := int(binary.LittleEndian.Uint16(src[4:6]))
	outFlags := binary.LittleEndian.Uint16(src[6:8])
	pos := 8

	out.RowCount = rowCount
	if outFlags&OutFlagHasRowMap != 0 {
		need := rowCount * 4
		if pos+need > len(src) {
			return ErrGuestBatchFailure
		}
		if cap(out.RowMap) < rowCount {
			out.RowMap = make([]uint32, rowCount)
		} else {
			out.RowMap = out.RowMap[:rowCount]
		}
		for i := 0; i < rowCount; i++ {
			out.RowMap[i] = binary.LittleEndian.Uint32(src[pos+i*4 : pos+i*4+4])
		}
		pos += need
	} else {
		out.RowMap = out.RowMap[:0]
	}

	if cap(out.Cols) < colCount {
		grown := make([]Column, colCount)
		copy(grown, out.Cols)
		out.Cols = grown
	} else {
		out.Cols = out.Cols[:colCount]
	}

	for i := 0; i < colCount; i++ {
		pos = alignUpInt(pos, 8)
		if pos+8 > len(src) {
			return ErrGuestBatchFailure
		}
		ct := ColType(src[pos])
		flags := src[pos+1]
		dataCount := int(binary.LittleEndian.Uint32(src[pos+4 : pos+8]))
		pos += 8

		c := &out.Cols[i]
		c.Type = ct
		c.Broadcast = flags&ColFlagBroadcast != 0
		elemCount := rowCount
		if c.Broadcast {
			elemCount = 1
		}

		if flags&ColFlagHasNulls != 0 {
			nullBytes := (elemCount + 7) / 8
			if pos+nullBytes > len(src) {
				return ErrGuestBatchFailure
			}
			if cap(c.Nulls) < nullBytes {
				c.Nulls = make([]byte, nullBytes)
			} else {
				c.Nulls = c.Nulls[:nullBytes]
			}
			copy(c.Nulls, src[pos:pos+nullBytes])
			pos += nullBytes
		} else {
			c.Nulls = c.Nulls[:0]
		}

		switch ct {
		case ColI64:
			pos = alignUpInt(pos, 16)
			byteLen := elemCount * 8
			if dataCount != elemCount || pos+byteLen > len(src) {
				return ErrGuestBatchFailure
			}
			if cap(c.I64) < elemCount {
				c.I64 = make([]int64, elemCount)
			} else {
				c.I64 = c.I64[:elemCount]
			}
			if elemCount > 0 {
				unpackI64(c.I64, src[pos:pos+byteLen])
			}
			pos += byteLen

		case ColF64:
			pos = alignUpInt(pos, 16)
			byteLen := elemCount * 8
			if dataCount != elemCount || pos+byteLen > len(src) {
				return ErrGuestBatchFailure
			}
			if cap(c.F64) < elemCount {
				c.F64 = make([]float64, elemCount)
			} else {
				c.F64 = c.F64[:elemCount]
			}
			if elemCount > 0 {
				unpackF64(c.F64, src[pos:pos+byteLen])
			}
			pos += byteLen

		case ColF32:
			pos = alignUpInt(pos, 16)
			byteLen := elemCount * 4
			if dataCount != elemCount || pos+byteLen > len(src) {
				return ErrGuestBatchFailure
			}
			if cap(c.F32) < elemCount {
				c.F32 = make([]float32, elemCount)
			} else {
				c.F32 = c.F32[:elemCount]
			}
			if elemCount > 0 {
				unpackF32(c.F32, src[pos:pos+byteLen])
			}
			pos += byteLen

		case ColBool:
			pos = alignUpInt(pos, 16)
			if dataCount != elemCount || pos+elemCount > len(src) {
				return ErrGuestBatchFailure
			}
			if cap(c.Bool) < elemCount {
				c.Bool = make([]bool, elemCount)
			} else {
				c.Bool = c.Bool[:elemCount]
			}
			for r := 0; r < elemCount; r++ {
				c.Bool[r] = src[pos+r] != 0
			}
			pos += elemCount

		case ColText, ColBytes, ColJSON:
			pos = alignUpInt(pos, 16)
			offBytes := (elemCount + 1) * 4
			if pos+offBytes+dataCount > len(src) {
				return ErrGuestBatchFailure
			}
			if cap(c.Offsets) < elemCount+1 {
				c.Offsets = make([]uint32, elemCount+1)
			} else {
				c.Offsets = c.Offsets[:elemCount+1]
			}
			prev := uint32(0)
			for r := 0; r <= elemCount; r++ {
				v := binary.LittleEndian.Uint32(src[pos+r*4 : pos+r*4+4])
				if r == 0 && v != 0 || v < prev || v > uint32(dataCount) {
					return ErrGuestBatchFailure
				}
				c.Offsets[r] = v
				prev = v
			}
			pos += offBytes
			if cap(c.Data) < dataCount {
				c.Data = make([]byte, dataCount)
			} else {
				c.Data = c.Data[:dataCount]
			}
			if dataCount > 0 {
				copy(c.Data, src[pos:pos+dataCount])
				pos += dataCount
			}

		case ColVecF32:
			pos = alignUpInt(pos, 16)
			offBytes := (elemCount + 1) * 4
			if pos+offBytes > len(src) {
				return ErrGuestBatchFailure
			}
			if cap(c.VecOffsets) < elemCount+1 {
				c.VecOffsets = make([]uint32, elemCount+1)
			} else {
				c.VecOffsets = c.VecOffsets[:elemCount+1]
			}
			prev := uint32(0)
			for r := 0; r <= elemCount; r++ {
				v := binary.LittleEndian.Uint32(src[pos+r*4 : pos+r*4+4])
				if r == 0 && v != 0 || v < prev || v > uint32(dataCount) {
					return ErrGuestBatchFailure
				}
				c.VecOffsets[r] = v
				prev = v
			}
			pos += offBytes
			pos = alignUpInt(pos, 16)
			byteLen := dataCount * 4
			if pos+byteLen > len(src) {
				return ErrGuestBatchFailure
			}
			if cap(c.VecF32) < dataCount {
				c.VecF32 = make([]float32, dataCount)
			} else {
				c.VecF32 = c.VecF32[:dataCount]
			}
			if dataCount > 0 {
				unpackF32(c.VecF32, src[pos:pos+byteLen])
				pos += byteLen
			}

		default:
			return ErrGuestBatchFailure
		}
	}
	return nil
}

// copyBytesValue keeps float32 helper referenced cleanly on all build tags.
func appendF32LE(dst []byte, v float32) []byte {
	var b [4]byte
	binary.LittleEndian.PutUint32(b[:], math.Float32bits(v))
	return append(dst, b[:]...)
}

var _ = appendF32LE
