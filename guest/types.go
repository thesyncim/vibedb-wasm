// Package guest provides a zero-unsafe, zero-dependency SDK for authoring
// self-describing, multi-operation VibeDB WebAssembly extensions (ABI v1 / VDBX)
// in TinyGo, while keeping full native `go test` compatibility.
//
// Extensions call Extension(...) and register any combination of scalar UDFs,
// text/bytes/JSON transforms, typed predicates, host-SIMD vector kernels,
// parallel aggregates, and table-valued functions — all inside a single .wasm
// module with zero "unsafe" imports and zero guest heap allocations on warm calls.
package guest

// Extension ABI v1 constants matching github.com/thesyncim/vibedb-wasm.
const (
	ManifestMagic    = "VDBX"
	ABIVersion       = uint16(1)
	ColFlagHasNulls  = uint8(1 << 0)
	ColFlagBroadcast = uint8(1 << 1)
	OutFlagHasRowMap = uint16(1 << 0)

	AggActionInit     int32 = 0
	AggActionStep     int32 = 1
	AggActionMerge    int32 = 2
	AggActionFinalize int32 = 3

	ErrCodeInvalidArg     int32 = -1
	ErrCodeOutputTooSmall int32 = -2
	ErrCodeFault          int32 = -3

	MaxOpParams  = 8
	MaxOpResults = 8
	MaxOps       = 64
)

// ColType identifies a column or value type in VibeDB Extension ABI v1.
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

// OpKind distinguishes scalar, aggregate, and table-valued operations.
type OpKind uint8

const (
	OpScalar    OpKind = 1
	OpAggregate OpKind = 2
	OpTable     OpKind = 3
)

// OpFlags encodes SQL metadata flags declared in the manifest.
type OpFlags uint8

const (
	OpFlagStrict        OpFlags = 1 << 0
	OpFlagDeterministic OpFlags = 1 << 1
	OpFlagVolatile      OpFlags = 1 << 2
)

// ParamSpec describes one typed parameter or result column.
type ParamSpec struct {
	Name string
	Type ColType
}

// Signature describes a multi-arg scalar function registered via Func.
type Signature struct {
	Doc    string
	Params []ParamSpec
	Result ParamSpec
	Flags  OpFlags
}

// AggSignature describes a mergeable parallel aggregate registered via Aggregate.
type AggSignature struct {
	Doc        string
	Params     []ParamSpec
	Result     ParamSpec
	StateBytes int
	Flags      OpFlags
}

// AggHandlers implements the four lifecycle hooks of a parallel aggregate.
// state and src are fixed-size caller-owned byte slices of length StateBytes.
type AggHandlers struct {
	Init     func(state []byte)
	Step     func(state []byte, row *Row) error
	Merge    func(dst, src []byte) error
	Finalize func(state []byte, out *Call) error
}

// TableSignature describes a table-valued (set-returning) function registered via TableFunc.
type TableSignature struct {
	Doc     string
	Params  []ParamSpec
	Results []ParamSpec
	Flags   OpFlags
}

// Error is a lightweight allocation-free error value safe for TinyGo without
// pulling in fmt or reflect.
type Error struct {
	Code int32
	Msg  string
}

func (e *Error) Error() string { return e.Msg }

// Sentinel errors recognized directly by the ABI dispatcher (pointer receivers
// ensure zero heap allocation when returned as error interfaces in TinyGo).
var (
	ErrInvalidArg     = &Error{Code: ErrCodeInvalidArg, Msg: "invalid argument"}
	ErrOutputTooSmall = &Error{Code: ErrCodeOutputTooSmall, Msg: "output buffer too small"}
)

// Err constructs a structured guest fault error with a UTF-8 message returned
// cleanly to the host as *wasmext.GuestError.
func Err(msg string) error {
	return &Error{Code: ErrCodeFault, Msg: msg}
}

// InvalidArg constructs a structured invalid-argument error.
func InvalidArg(msg string) error {
	return &Error{Code: ErrCodeInvalidArg, Msg: msg}
}
