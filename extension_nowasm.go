//go:build nowasm

package wasmext

import "context"

// Extension is a stub Extension ABI v1 handle returned when built with -tags nowasm.
type Extension struct{}

// Op is a stub operation handle when built with -tags nowasm.
type Op struct{}

// AggregateHandle is a stub aggregate handle when built with -tags nowasm.
type AggregateHandle struct{}

// LoadExtension always returns ErrDisabled when built with -tags nowasm.
func LoadExtension(_ context.Context, _ []byte, _ Config, _ PoolConfig) (*Extension, error) {
	return nil, ErrDisabled
}

// NewExtension always returns ErrDisabled when built with -tags nowasm.
func NewExtension(_ context.Context, _ *Module, _ PoolConfig) (*Extension, error) {
	return nil, ErrDisabled
}

func (*Extension) Info() ExtensionInfo           { return ExtensionInfo{} }
func (*Extension) Ops() []*Op                    { return nil }
func (*Extension) Op(_ string) (*Op, bool)       { return nil, false }
func (*Extension) Module() *Module               { return nil }
func (*Extension) Pool() *InstancePool           { return nil }
func (*Extension) Close(_ context.Context) error { return nil }
func (*Extension) Drain(_ context.Context) error { return nil }
func (*Extension) Call(context.Context, string, ...Value) (Value, error) {
	return Value{}, ErrDisabled
}

func (*Op) Info() OpInfo                                        { return OpInfo{} }
func (*Op) Name() string                                        { return "" }
func (*Op) Kind() OpKind                                        { return 0 }
func (*Op) Call(context.Context, ...Value) (Value, error)       { return Value{}, ErrDisabled }
func (*Op) EvalBatch(context.Context, *Batch, *Batch) error     { return ErrDisabled }
func (*Op) EvalI64(context.Context, []int64, []int64) error     { return ErrDisabled }
func (*Op) EvalF64(context.Context, []float64, []float64) error { return ErrDisabled }
func (*Op) EvalF32(context.Context, []float32, []float32) error { return ErrDisabled }
func (*Op) EvalI64Binary(context.Context, []int64, []int64, []int64) error {
	return ErrDisabled
}
func (*Op) EvalF64Binary(context.Context, []float64, []float64, []float64) error {
	return ErrDisabled
}
func (*Op) EvalBytes(_ context.Context, _ []byte, _ []uint32, dstData []byte, dstOffsets []uint32) ([]byte, []uint32, error) {
	return dstData, dstOffsets, ErrDisabled
}
func (*Op) EvalBytesToBool(context.Context, []byte, []uint32, []bool) error {
	return ErrDisabled
}
func (*Op) EvalBytesToI64(context.Context, []byte, []uint32, []int64) error {
	return ErrDisabled
}
func (*Op) EvalBytesToF64(context.Context, []byte, []uint32, []float64) error {
	return ErrDisabled
}
func (*Op) EvalVecPairF32(context.Context, []float32, []float32) (float32, error) {
	return 0, ErrDisabled
}
func (*Op) NewAggregate(context.Context) (*AggregateHandle, error) {
	return nil, ErrDisabled
}

func (*AggregateHandle) StateBytes() []byte                 { return nil }
func (*AggregateHandle) Reset(context.Context) error        { return ErrDisabled }
func (*AggregateHandle) Step(context.Context, *Batch) error { return ErrDisabled }
func (*AggregateHandle) Merge(context.Context, *AggregateHandle) error {
	return ErrDisabled
}
func (*AggregateHandle) Finalize(context.Context) (Value, error) {
	return Value{}, ErrDisabled
}
