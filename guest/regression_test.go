package guest

import (
	"encoding/binary"
	"math"
	"testing"
)

func TestBroadcastFastPathFallback(t *testing.T) {
	resetRegistryForTest()
	Extension("bcast", "1.0.0", "broadcast regression")

	I64("inc_i64", "i64+1", func(x int64) int64 { return x + 1 })
	F64("inc_f64", "f64+1", func(x float64) float64 { return x + 1 })
	F32("inc_f32", "f32+1", func(x float32) float32 { return x + 1 })
	Text("dup_text", "repeat text", func(in []byte, out *BytesWriter) error {
		if err := out.Write(in); err != nil {
			return err
		}
		return out.Write(in)
	})
	TextToBool("is_hi", "eq hi", func(in []byte) bool { return string(in) == "hi" })
	TextToI64("len_i64", "len", func(in []byte) (int64, error) { return int64(len(in)), nil })
	TextToF64("len_f64", "len f64", func(in []byte) (float64, error) { return float64(len(in)), nil })
	VecPairF32("dot_f32", "dot", SimdDotF32)

	inBuf := arena[0:4096]
	outBuf := arena[4096:16384]

	// 3-row broadcast I64
	writeOutHeader(inBuf, 3, 1, 0)
	writeOutColHeader(inBuf, 8, ColI64, ColFlagBroadcast, 1)
	binary.LittleEndian.PutUint64(inBuf[16:24], 41)
	if n := dispatchInvoke(0, 0, inBuf[:24], outBuf); n != 40 {
		t.Fatalf("bcast i64 got n=%d msg=%q, want 40", n, readErrPayload(outBuf))
	}
	for i := range 3 {
		if got := int64(binary.LittleEndian.Uint64(outBuf[16+i*8 : 24+i*8])); got != 42 {
			t.Fatalf("bcast i64 row %d = %d, want 42", i, got)
		}
	}

	// 3-row broadcast F64
	writeOutHeader(inBuf, 3, 1, 0)
	writeOutColHeader(inBuf, 8, ColF64, ColFlagBroadcast, 1)
	binary.LittleEndian.PutUint64(inBuf[16:24], math.Float64bits(2.5))
	if n := dispatchInvoke(1, 0, inBuf[:24], outBuf); n != 40 {
		t.Fatalf("bcast f64 got n=%d msg=%q, want 40", n, readErrPayload(outBuf))
	}
	for i := range 3 {
		if got := math.Float64frombits(binary.LittleEndian.Uint64(outBuf[16+i*8 : 24+i*8])); got != 3.5 {
			t.Fatalf("bcast f64 row %d = %v, want 3.5", i, got)
		}
	}

	// 3-row broadcast F32
	writeOutHeader(inBuf, 3, 1, 0)
	writeOutColHeader(inBuf, 8, ColF32, ColFlagBroadcast, 1)
	binary.LittleEndian.PutUint32(inBuf[16:20], math.Float32bits(1.5))
	if n := dispatchInvoke(2, 0, inBuf[:20], outBuf); n != 28 {
		t.Fatalf("bcast f32 got n=%d msg=%q, want 28", n, readErrPayload(outBuf))
	}
	for i := range 3 {
		if got := math.Float32frombits(binary.LittleEndian.Uint32(outBuf[16+i*4 : 20+i*4])); got != 2.5 {
			t.Fatalf("bcast f32 row %d = %v, want 2.5", i, got)
		}
	}

	// Helper to encode a 1-element broadcast text column with rowCount=3.
	encodeBcastText := func(s string) int {
		writeOutHeader(inBuf, 3, 1, 0)
		writeOutColHeader(inBuf, 8, ColText, ColFlagBroadcast, uint32(len(s)))
		binary.LittleEndian.PutUint32(inBuf[16:20], 0)
		binary.LittleEndian.PutUint32(inBuf[20:24], uint32(len(s)))
		copy(inBuf[24:], s)
		return 24 + len(s)
	}

	// 3-row broadcast Text -> Text
	inLen := encodeBcastText("hi")
	if n := dispatchInvoke(3, 0, inBuf[:inLen], outBuf); n != 16+16+12 {
		t.Fatalf("bcast text got n=%d msg=%q, want 44", n, readErrPayload(outBuf))
	}
	for i := range 3 {
		s := binary.LittleEndian.Uint32(outBuf[16+i*4 : 20+i*4])
		e := binary.LittleEndian.Uint32(outBuf[20+i*4 : 24+i*4])
		if got := string(outBuf[32+s : 32+e]); got != "hihi" {
			t.Fatalf("bcast text row %d = %q, want %q", i, got, "hihi")
		}
	}

	// 3-row broadcast Text -> Bool
	if n := dispatchInvoke(4, 0, inBuf[:inLen], outBuf); n != 19 {
		t.Fatalf("bcast text->bool got n=%d msg=%q, want 19", n, readErrPayload(outBuf))
	}
	for i := range 3 {
		if outBuf[16+i] != 1 {
			t.Fatalf("bcast text->bool row %d = %d, want 1", i, outBuf[16+i])
		}
	}

	// 3-row broadcast Text -> I64
	if n := dispatchInvoke(5, 0, inBuf[:inLen], outBuf); n != 40 {
		t.Fatalf("bcast text->i64 got n=%d msg=%q, want 40", n, readErrPayload(outBuf))
	}
	for i := range 3 {
		if got := int64(binary.LittleEndian.Uint64(outBuf[16+i*8 : 24+i*8])); got != 2 {
			t.Fatalf("bcast text->i64 row %d = %d, want 2", i, got)
		}
	}

	// 3-row broadcast Text -> F64
	if n := dispatchInvoke(6, 0, inBuf[:inLen], outBuf); n != 40 {
		t.Fatalf("bcast text->f64 got n=%d msg=%q, want 40", n, readErrPayload(outBuf))
	}
	for i := range 3 {
		if got := math.Float64frombits(binary.LittleEndian.Uint64(outBuf[16+i*8 : 24+i*8])); got != 2 {
			t.Fatalf("bcast text->f64 row %d = %v, want 2", i, got)
		}
	}

	// 1-row broadcast VecPairF32
	writeOutHeader(inBuf, 1, 2, 0)
	writeOutColHeader(inBuf, 8, ColVecF32, ColFlagBroadcast, 2)
	binary.LittleEndian.PutUint32(inBuf[16:20], 0)
	binary.LittleEndian.PutUint32(inBuf[20:24], 2)
	binary.LittleEndian.PutUint32(inBuf[32:36], math.Float32bits(3))
	binary.LittleEndian.PutUint32(inBuf[36:40], math.Float32bits(4))
	writeOutColHeader(inBuf, 40, ColVecF32, ColFlagBroadcast, 2)
	binary.LittleEndian.PutUint32(inBuf[48:52], 0)
	binary.LittleEndian.PutUint32(inBuf[52:56], 2)
	binary.LittleEndian.PutUint32(inBuf[64:68], math.Float32bits(2))
	binary.LittleEndian.PutUint32(inBuf[68:72], math.Float32bits(5))
	if n := dispatchInvoke(7, 0, inBuf[:72], outBuf); n != 20 {
		t.Fatalf("bcast vec got n=%d msg=%q, want 20", n, readErrPayload(outBuf))
	}
	if got := math.Float32frombits(binary.LittleEndian.Uint32(outBuf[16:20])); got != 26 {
		t.Fatalf("bcast vec dot = %v, want 26", got)
	}
}

func TestDecodeInputFrameOverflowAndOffsets(t *testing.T) {
	var views [MaxOpParams]inColView
	var buf [128]byte

	// rowCount > MaxInt32
	binary.LittleEndian.PutUint32(buf[0:4], math.MaxUint32)
	binary.LittleEndian.PutUint16(buf[4:6], 1)
	if _, _, ok := decodeInputFrame(0, buf[:], views[:]); ok {
		t.Fatal("expected rowCount=MaxUint32 to be rejected")
	}

	// Non-monotonic varlen offsets [0, 3, 2]
	writeOutHeader(buf[:], 2, 1, 0)
	writeOutColHeader(buf[:], 8, ColText, 0, 4)
	binary.LittleEndian.PutUint32(buf[16:20], 0)
	binary.LittleEndian.PutUint32(buf[20:24], 3)
	binary.LittleEndian.PutUint32(buf[24:28], 2)
	if _, _, ok := decodeInputFrame(0, buf[:32], views[:]); ok {
		t.Fatal("expected non-monotonic text offsets to be rejected")
	}

	// Offset > dataCount [0, 2, 5] with dataCount=4
	binary.LittleEndian.PutUint32(buf[20:24], 2)
	binary.LittleEndian.PutUint32(buf[24:28], 5)
	if _, _, ok := decodeInputFrame(0, buf[:32], views[:]); ok {
		t.Fatal("expected text offset > dataCount to be rejected")
	}

	// Non-zero initial offset [1, 2, 4]
	binary.LittleEndian.PutUint32(buf[16:20], 1)
	binary.LittleEndian.PutUint32(buf[20:24], 2)
	binary.LittleEndian.PutUint32(buf[24:28], 4)
	if _, _, ok := decodeInputFrame(0, buf[:32], views[:]); ok {
		t.Fatal("expected non-zero initial offset to be rejected")
	}

	// Non-monotonic ColVecF32 offsets [0, 2, 1]
	writeOutHeader(buf[:], 2, 1, 0)
	writeOutColHeader(buf[:], 8, ColVecF32, 0, 2)
	binary.LittleEndian.PutUint32(buf[16:20], 0)
	binary.LittleEndian.PutUint32(buf[20:24], 2)
	binary.LittleEndian.PutUint32(buf[24:28], 1)
	if _, _, ok := decodeInputFrame(0, buf[:48], views[:]); ok {
		t.Fatal("expected non-monotonic vec offsets to be rejected")
	}
}

func TestRunClassicBytesCountOverflow(t *testing.T) {
	resetRegistryForTest()
	Extension("classic", "1.0.0", "classic overflow regression")
	Text("id", "identity", func(in []byte, out *BytesWriter) error { return out.Write(in) })

	if got := RunClassicBytes("id", 0, 0, math.MaxInt32, 0, 0, 16); got != ErrCodeInvalidArg {
		t.Fatalf("RunClassicBytes(MaxInt32) = %d, want ErrCodeInvalidArg", got)
	}
}

func TestTableEmitterBeginRowCap(t *testing.T) {
	resetRegistryForTest()
	Extension("tvfcap", "1.0.0", "tvf cap regression")
	TableFunc("overflow_tvf", TableSignature{
		Doc:     "emits maxTVFRows+1 rows via BeginRow",
		Params:  []ParamSpec{{Name: "n", Type: ColI64}},
		Results: []ParamSpec{{Name: "v", Type: ColI64}},
	}, func(r *Row, emit *TableEmitter) error {
		for range maxTVFRows + 1 {
			if emit.BeginRow() < 0 {
				return emit.err
			}
			if err := emit.SetI64(0, 1); err != nil {
				return err
			}
		}
		return nil
	})

	inBuf := arena[0:64]
	outBuf := arena[64 : 64+65536]
	writeOutHeader(inBuf, 1, 1, 0)
	writeOutColHeader(inBuf, 8, ColI64, 0, 1)
	binary.LittleEndian.PutUint64(inBuf[16:24], 1)
	if n := dispatchInvoke(0, 0, inBuf[:24], outBuf); n != ErrCodeOutputTooSmall {
		t.Fatalf("overflow_tvf returned %d, want ErrCodeOutputTooSmall (%d)", n, ErrCodeOutputTooSmall)
	}

	// Verify BeginRow cap also triggers dispatchTable error even when fnTable ignores -1.
	resetRegistryForTest()
	Extension("tvfcap2", "1.0.0", "tvf cap regression 2")
	TableFunc("overflow_tvf_ignore", TableSignature{
		Doc:     "ignores BeginRow return",
		Params:  []ParamSpec{{Name: "n", Type: ColI64}},
		Results: []ParamSpec{{Name: "v", Type: ColI64}},
	}, func(r *Row, emit *TableEmitter) error {
		for range maxTVFRows + 1 {
			emit.BeginRow()
			_ = emit.SetI64(0, 1)
		}
		return nil
	})
	if n := dispatchInvoke(0, 0, inBuf[:24], outBuf); n != ErrCodeOutputTooSmall {
		t.Fatalf("overflow_tvf_ignore returned %d, want ErrCodeOutputTooSmall (%d)", n, ErrCodeOutputTooSmall)
	}
}
