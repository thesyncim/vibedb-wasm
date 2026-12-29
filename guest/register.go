package guest

// Global extension metadata and operation table (populated in package init()).
var (
	extName    string
	extVersion string
	extDoc     string
	opCount    int
	ops        [MaxOps]opEntry
)

type opEntry struct {
	id         uint16
	kind       OpKind
	flags      OpFlags
	stateBytes uint32
	name       string
	doc        string
	params     []ParamSpec
	results    []ParamSpec

	// Fast-path typed scalar kernels (zero per-row abstraction overhead).
	fnI64         func(int64) int64
	fnF64         func(float64) float64
	fnF32         func(float32) float32
	fnI64Binary   func(int64, int64) int64
	fnF64Binary   func(float64, float64) float64
	fnBytes       func(in []byte, out *BytesWriter) error
	fnBytesToBool func(in []byte) bool
	fnBytesToI64  func(in []byte) (int64, error)
	fnBytesToF64  func(in []byte) (float64, error)
	fnVecPairF32  func(a, b F32Vec) float32

	// General multi-arg scalar, aggregate, and TVF handlers.
	fnFunc  func(*Call) error
	agg     AggHandlers
	fnTable func(row *Row, emit *TableEmitter) error
}

// Extension declares the self-describing metadata for this WebAssembly extension.
func Extension(name, version, doc string) {
	extName = name
	extVersion = version
	extDoc = doc
}

func addOp(e opEntry) {
	if opCount >= MaxOps {
		return
	}
	e.id = uint16(opCount)
	ops[opCount] = e
	opCount++
}

func findOpByName(name string) *opEntry {
	for i := 0; i < opCount; i++ {
		if ops[i].name == name {
			return &ops[i]
		}
	}
	return nil
}

// I64 registers a unary BIGINT -> BIGINT vectorized scalar UDF.
func I64(name, doc string, fn func(int64) int64) {
	addOp(opEntry{
		kind:    OpScalar,
		flags:   OpFlagStrict | OpFlagDeterministic,
		name:    name,
		doc:     doc,
		params:  []ParamSpec{{Name: "x", Type: ColI64}},
		results: []ParamSpec{{Name: "result", Type: ColI64}},
		fnI64:   fn,
	})
}

// F64 registers a unary DOUBLE -> DOUBLE vectorized scalar UDF.
func F64(name, doc string, fn func(float64) float64) {
	addOp(opEntry{
		kind:    OpScalar,
		flags:   OpFlagStrict | OpFlagDeterministic,
		name:    name,
		doc:     doc,
		params:  []ParamSpec{{Name: "x", Type: ColF64}},
		results: []ParamSpec{{Name: "result", Type: ColF64}},
		fnF64:   fn,
	})
}

// F32 registers a unary REAL -> REAL vectorized scalar UDF.
func F32(name, doc string, fn func(float32) float32) {
	addOp(opEntry{
		kind:    OpScalar,
		flags:   OpFlagStrict | OpFlagDeterministic,
		name:    name,
		doc:     doc,
		params:  []ParamSpec{{Name: "x", Type: ColF32}},
		results: []ParamSpec{{Name: "result", Type: ColF32}},
		fnF32:   fn,
	})
}

// I64Binary registers a binary (BIGINT, BIGINT) -> BIGINT vectorized scalar UDF.
func I64Binary(name, doc string, fn func(int64, int64) int64) {
	addOp(opEntry{
		kind:        OpScalar,
		flags:       OpFlagStrict | OpFlagDeterministic,
		name:        name,
		doc:         doc,
		params:      []ParamSpec{{Name: "a", Type: ColI64}, {Name: "b", Type: ColI64}},
		results:     []ParamSpec{{Name: "result", Type: ColI64}},
		fnI64Binary: fn,
	})
}

// F64Binary registers a binary (DOUBLE, DOUBLE) -> DOUBLE vectorized scalar UDF.
func F64Binary(name, doc string, fn func(float64, float64) float64) {
	addOp(opEntry{
		kind:        OpScalar,
		flags:       OpFlagStrict | OpFlagDeterministic,
		name:        name,
		doc:         doc,
		params:      []ParamSpec{{Name: "a", Type: ColF64}, {Name: "b", Type: ColF64}},
		results:     []ParamSpec{{Name: "result", Type: ColF64}},
		fnF64Binary: fn,
	})
}

// Text registers a unary TEXT -> TEXT vectorized transform.
func Text(name, doc string, fn func(in []byte, out *BytesWriter) error) {
	addOp(opEntry{
		kind:    OpScalar,
		flags:   OpFlagStrict | OpFlagDeterministic,
		name:    name,
		doc:     doc,
		params:  []ParamSpec{{Name: "s", Type: ColText}},
		results: []ParamSpec{{Name: "result", Type: ColText}},
		fnBytes: fn,
	})
}

// Bytes registers a unary BYTEA -> BYTEA vectorized transform.
func Bytes(name, doc string, fn func(in []byte, out *BytesWriter) error) {
	addOp(opEntry{
		kind:    OpScalar,
		flags:   OpFlagStrict | OpFlagDeterministic,
		name:    name,
		doc:     doc,
		params:  []ParamSpec{{Name: "b", Type: ColBytes}},
		results: []ParamSpec{{Name: "result", Type: ColBytes}},
		fnBytes: fn,
	})
}

// JSON registers a unary JSON -> JSON vectorized transform.
func JSON(name, doc string, fn func(in []byte, out *BytesWriter) error) {
	addOp(opEntry{
		kind:    OpScalar,
		flags:   OpFlagStrict | OpFlagDeterministic,
		name:    name,
		doc:     doc,
		params:  []ParamSpec{{Name: "doc", Type: ColJSON}},
		results: []ParamSpec{{Name: "result", Type: ColJSON}},
		fnBytes: fn,
	})
}

// TextToBool registers a unary TEXT -> BOOLEAN vectorized predicate.
func TextToBool(name, doc string, fn func(in []byte) bool) {
	addOp(opEntry{
		kind:          OpScalar,
		flags:         OpFlagStrict | OpFlagDeterministic,
		name:          name,
		doc:           doc,
		params:        []ParamSpec{{Name: "s", Type: ColText}},
		results:       []ParamSpec{{Name: "result", Type: ColBool}},
		fnBytesToBool: fn,
	})
}

// TextToI64 registers a unary TEXT -> BIGINT vectorized parser/metric.
func TextToI64(name, doc string, fn func(in []byte) (int64, error)) {
	addOp(opEntry{
		kind:         OpScalar,
		flags:        OpFlagStrict | OpFlagDeterministic,
		name:         name,
		doc:          doc,
		params:       []ParamSpec{{Name: "s", Type: ColText}},
		results:      []ParamSpec{{Name: "result", Type: ColI64}},
		fnBytesToI64: fn,
	})
}

// TextToF64 registers a unary TEXT -> DOUBLE vectorized metric.
func TextToF64(name, doc string, fn func(in []byte) (float64, error)) {
	addOp(opEntry{
		kind:         OpScalar,
		flags:        OpFlagStrict | OpFlagDeterministic,
		name:         name,
		doc:          doc,
		params:       []ParamSpec{{Name: "s", Type: ColText}},
		results:      []ParamSpec{{Name: "result", Type: ColF64}},
		fnBytesToF64: fn,
	})
}

// VecPairF32 registers a (VECTOR, VECTOR) -> REAL function (zero-copy SIMD capable).
func VecPairF32(name, doc string, fn func(a, b F32Vec) float32) {
	addOp(opEntry{
		kind:         OpScalar,
		flags:        OpFlagStrict | OpFlagDeterministic,
		name:         name,
		doc:          doc,
		params:       []ParamSpec{{Name: "a", Type: ColVecF32}, {Name: "b", Type: ColVecF32}},
		results:      []ParamSpec{{Name: "result", Type: ColF32}},
		fnVecPairF32: fn,
	})
}

// Func registers a general multi-arg (0..8 mixed types) vectorized scalar UDF.
func Func(name string, sig Signature, fn func(*Call) error) {
	flags := sig.Flags
	if flags == 0 {
		flags = OpFlagStrict | OpFlagDeterministic
	}
	res := sig.Result
	if res.Name == "" {
		res.Name = "result"
	}
	addOp(opEntry{
		kind:    OpScalar,
		flags:   flags,
		name:    name,
		doc:     sig.Doc,
		params:  sig.Params,
		results: []ParamSpec{res},
		fnFunc:  fn,
	})
}

// Aggregate registers a stateful, mergeable parallel aggregate operation.
func Aggregate(name string, sig AggSignature, h AggHandlers) {
	flags := sig.Flags
	if flags == 0 {
		flags = OpFlagDeterministic
	}
	res := sig.Result
	if res.Name == "" {
		res.Name = "result"
	}
	addOp(opEntry{
		kind:       OpAggregate,
		flags:      flags,
		stateBytes: uint32(sig.StateBytes),
		name:       name,
		doc:        sig.Doc,
		params:     sig.Params,
		results:    []ParamSpec{res},
		agg:        h,
	})
}

// TableFunc registers a table-valued (set-returning) function emitting 0..K
// multi-column output rows per input row.
func TableFunc(name string, sig TableSignature, fn func(row *Row, emit *TableEmitter) error) {
	flags := sig.Flags
	if flags == 0 {
		flags = OpFlagDeterministic
	}
	addOp(opEntry{
		kind:    OpTable,
		flags:   flags,
		name:    name,
		doc:     sig.Doc,
		params:  sig.Params,
		results: sig.Results,
		fnTable: fn,
	})
}
