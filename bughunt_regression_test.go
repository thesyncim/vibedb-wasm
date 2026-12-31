//go:build !nowasm

package wasmext

import (
	"context"
	"encoding/binary"
	"errors"
	"math"
	"testing"

	"github.com/tetratelabs/wazero/sys"
)

func TestClassifyWazeroErrorNilContext(t *testing.T) {
	if err := classifyWazeroError(nil, nil); err != nil {
		t.Fatalf("expected nil, got %v", err)
	}
	if err := classifyWazeroError(nil, context.Canceled); !errors.Is(err, ErrCanceled) {
		t.Fatalf("expected ErrCanceled, got %v", err)
	}
	if err := classifyWazeroError(nil, sys.NewExitError(7)); !errors.Is(err, ErrProcExit) {
		t.Fatalf("expected ErrProcExit, got %v", err)
	}
	if err := classifyWazeroError(nil, errors.New("integer divide by zero")); !errors.Is(err, ErrIntegerDivideByZero) {
		t.Fatalf("expected ErrIntegerDivideByZero, got %v", err)
	}
}

func TestValidateOutFrameHeader(t *testing.T) {
	makeHdr := func(rows uint32, cols, outFlags uint16, ct ColType, colFlags uint8, dataCount uint32) []byte {
		buf := make([]byte, 24)
		binary.LittleEndian.PutUint32(buf[0:4], rows)
		binary.LittleEndian.PutUint16(buf[4:6], cols)
		binary.LittleEndian.PutUint16(buf[6:8], outFlags)
		buf[8] = uint8(ct)
		buf[9] = colFlags
		binary.LittleEndian.PutUint32(buf[12:16], dataCount)
		return buf
	}

	if err := validateOutFrameHeader(makeHdr(2, 1, 0, ColI64, 0, 2), 2, ColI64, 2, true); err != nil {
		t.Fatalf("valid header rejected: %v", err)
	}
	cases := []struct {
		name string
		buf  []byte
	}{
		{"truncated", make([]byte, 12)},
		{"row_mismatch", makeHdr(3, 1, 0, ColI64, 0, 2)},
		{"col_mismatch", makeHdr(2, 2, 0, ColI64, 0, 2)},
		{"out_flags", makeHdr(2, 1, OutFlagHasRowMap, ColI64, 0, 2)},
		{"type_mismatch", makeHdr(2, 1, 0, ColF64, 0, 2)},
		{"col_flags_null", makeHdr(2, 1, 0, ColI64, ColFlagHasNulls, 2)},
		{"col_flags_bcast", makeHdr(2, 1, 0, ColI64, ColFlagBroadcast, 1)},
		{"datacount_mismatch", makeHdr(2, 1, 0, ColI64, 0, 1)},
	}
	for _, tc := range cases {
		if err := validateOutFrameHeader(tc.buf, 2, ColI64, 2, true); !errors.Is(err, ErrGuestBatchFailure) {
			t.Fatalf("%s: err = %v, want ErrGuestBatchFailure", tc.name, err)
		}
	}
}

func TestHostCapLengthBoundsOverflow(t *testing.T) {
	if int64(math.MaxUint32)+1 > int64(math.MaxInt) {
		t.Skip("32-bit platform cannot represent n > math.MaxUint32")
	}

	var b wasmBuilder
	b.addMemory(1, false, 0)
	b.addExportMemory("memory", 0)
	impType := b.addType([]ValType{ValI32, ValI32, ValI32, ValI32, ValI32, ValI32}, []ValType{ValI32})
	fnHost := b.addFuncImport("vibedb", HostCallExport, impType)
	// invoke() calls vibedb_host_call("cap", 3, 0, 0, 64, 32)
	fnType := b.addType(nil, []ValType{ValI32})
	fnCall := b.addFunc(fnType, nil, []byte{
		0x41, 0x00, // namePtr = 0
		0x41, 0x03, // nameLen = 3
		0x41, 0x00, // reqPtr = 0
		0x41, 0x00, // reqLen = 0
		0x41, 0xc0, 0x00, // respPtr = 64
		0x41, 0x20, // respCap = 32
		0x10, byte(fnHost),
	})
	b.addExportFunc("invoke", fnCall)
	b.addActiveData(0, []byte("cap"))

	ctx := context.Background()
	mod, err := Compile(ctx, b.build(), Config{
		HostCaps: []HostCap{{
			Name: "cap",
			Fn: func(_ context.Context, _, _ []byte) (int, error) {
				return int(uint64(1) << 32), nil
			},
		}},
	})
	if err != nil {
		t.Fatalf("compile: %v", err)
	}
	defer func() { _ = mod.Close(ctx) }()

	fn, err := mod.ResolveFunc("invoke")
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	pool, err := NewInstancePool(ctx, mod, PoolConfig{MaxInstances: 1, Prewarm: 1})
	if err != nil {
		t.Fatalf("pool: %v", err)
	}
	defer pool.Close()

	inst, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}
	defer pool.Release(inst)

	stack := []uint64{0}
	if err := inst.CallWithStack(ctx, fn, stack); err != nil {
		t.Fatalf("call: %v", err)
	}
	if got := int32(stack[0]); got != GuestErrFault {
		t.Fatalf("host cap returning 1<<32 yielded status %d, want GuestErrFault (%d)", got, GuestErrFault)
	}
}
