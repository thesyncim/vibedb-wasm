package guest

import (
	"encoding/binary"
	"math"
	"testing"
)

func resetRegistryForTest() {
	extName = ""
	extVersion = ""
	extDoc = ""
	opCount = 0
	arenaBase = 0
	testHostCaps = nil
}

func testEncodeVarCol(dst []byte, pos int, ct ColType, items []string) int {
	pos = alignUp(pos, 8)
	hdrPos := pos
	pos += 8
	pos = alignUp(pos, 16)
	offPos := pos
	offBytes := (len(items) + 1) * 4
	pos += offBytes
	total := 0
	binary.LittleEndian.PutUint32(dst[offPos:offPos+4], 0)
	for i, s := range items {
		copy(dst[pos+total:], s)
		total += len(s)
		binary.LittleEndian.PutUint32(dst[offPos+i*4+4:offPos+i*4+8], uint32(total))
	}
	writeOutColHeader(dst, hdrPos, ct, 0, uint32(total))
	return pos + total
}

func TestGuestAllArchetypesAndHostCall(t *testing.T) {
	resetRegistryForTest()
	Extension("demo", "1.0.0", "all archetypes test")

	I64("inc", "add one", func(x int64) int64 { return x + 1 })
	Text("upper", "ascii upper", func(in []byte, out *BytesWriter) error {
		for _, b := range in {
			if b >= 'a' && b <= 'z' {
				b -= 'a' - 'A'
			}
			if err := out.WriteByte(b); err != nil {
				return err
			}
		}
		return nil
	})
	TextToBool("has_at", "contains @", func(in []byte) bool {
		for _, b := range in {
			if b == '@' {
				return true
			}
		}
		return false
	})
	Func("check_key", Signature{
		Doc:    "lookup tenant policy via host cap",
		Params: []ParamSpec{{Name: "key", Type: ColText}},
		Result: ParamSpec{Name: "allowed", Type: ColBool},
	}, func(c *Call) error {
		var resp [64]byte
		n, err := HostCall("kv", c.ArgBytes(0), resp[:])
		if err != nil {
			return err
		}
		if string(resp[:n]) == "bad" {
			return Err("revoked key")
		}
		c.ReturnBool(string(resp[:n]) == "allow")
		return nil
	})
	Aggregate("sum_i64", AggSignature{
		Doc:        "parallel sum",
		Params:     []ParamSpec{{Name: "x", Type: ColI64}},
		Result:     ParamSpec{Name: "total", Type: ColI64},
		StateBytes: 8,
	}, AggHandlers{
		Init: func(s []byte) { binary.LittleEndian.PutUint64(s, 0) },
		Step: func(s []byte, r *Row) error {
			cur := int64(binary.LittleEndian.Uint64(s))
			binary.LittleEndian.PutUint64(s, uint64(cur+r.ArgI64(0)))
			return nil
		},
		Merge: func(dst, src []byte) error {
			a := int64(binary.LittleEndian.Uint64(dst))
			b := int64(binary.LittleEndian.Uint64(src))
			binary.LittleEndian.PutUint64(dst, uint64(a+b))
			return nil
		},
		Finalize: func(s []byte, out *Call) error {
			out.ReturnI64(int64(binary.LittleEndian.Uint64(s)))
			return nil
		},
	})
	TableFunc("split_csv", TableSignature{
		Doc:     "split comma tokens",
		Params:  []ParamSpec{{Name: "s", Type: ColText}},
		Results: []ParamSpec{{Name: "tok", Type: ColText}, {Name: "idx", Type: ColI64}},
	}, func(r *Row, emit *TableEmitter) error {
		b := r.ArgBytes(0)
		start, idx := 0, int64(0)
		for i := 0; i <= len(b); i++ {
			if i == len(b) || b[i] == ',' {
				if err := emit.Emit(b[start:i], idx); err != nil {
					return err
				}
				idx++
				start = i + 1
			}
		}
		return nil
	})
	VecPairF32("dot", "simd dot", SimdDotF32)

	// Manifest round-trip check.
	mLen := encodeManifest(arena[:4096])
	if mLen <= 12 || string(arena[:4]) != ManifestMagic {
		t.Fatalf("bad manifest len=%d magic=%q", mLen, string(arena[:4]))
	}
	if binary.LittleEndian.Uint16(arena[6:8]) != 7 {
		t.Fatalf("got %d ops, want 7", binary.LittleEndian.Uint16(arena[6:8]))
	}

	// HostCap allow + structured error.
	SetTestHostCap("kv", func(req, dst []byte) (int, error) {
		switch string(req) {
		case "k1":
			return copy(dst, "allow"), nil
		case "k2":
			return copy(dst, "bad"), nil
		default:
			return 0, nil
		}
	})
	inBuf := arena[0:4096]
	outBuf := arena[4096:16384]

	writeOutHeader(inBuf, 2, 1, 0)
	inLen := testEncodeVarCol(inBuf, 8, ColText, []string{"k1", "k3"})
	n := dispatchInvoke(3, 0, inBuf[:inLen], outBuf)
	if n != 18 {
		t.Fatalf("check_key returned %d", n)
	}
	if outBuf[16] != 1 || outBuf[17] != 0 {
		t.Fatalf("check_key outputs = %v, want [1 0]", outBuf[16:18])
	}

	writeOutHeader(inBuf, 1, 1, 0)
	inLen = testEncodeVarCol(inBuf, 8, ColText, []string{"k2"})
	n = dispatchInvoke(3, 0, inBuf[:inLen], outBuf)
	if n != ErrCodeFault || readErrPayload(outBuf) != "revoked key" {
		t.Fatalf("expected structured revoked key fault, got n=%d msg=%q", n, readErrPayload(outBuf))
	}

	// Aggregate Init -> Step -> Merge -> Finalize.
	var st1, st2 [8]byte
	if r := dispatchAgg(4, AggActionInit, st1[:], 0, nil, outBuf); r != 0 {
		t.Fatalf("init st1: %d", r)
	}
	if r := dispatchAgg(4, AggActionInit, st2[:], 0, nil, outBuf); r != 0 {
		t.Fatalf("init st2: %d", r)
	}
	writeOutHeader(inBuf, 2, 1, 0)
	writeOutColHeader(inBuf, 8, ColI64, 0, 2)
	binary.LittleEndian.PutUint64(inBuf[16:24], 10)
	binary.LittleEndian.PutUint64(inBuf[24:32], 20)
	if r := dispatchAgg(4, AggActionStep, st1[:], 0, inBuf[:32], outBuf); r != 0 {
		t.Fatalf("step st1: %d", r)
	}
	binary.LittleEndian.PutUint64(inBuf[16:24], 5)
	binary.LittleEndian.PutUint64(inBuf[24:32], 7)
	if r := dispatchAgg(4, AggActionStep, st2[:], 0, inBuf[:32], outBuf); r != 0 {
		t.Fatalf("step st2: %d", r)
	}
	if r := dispatchAgg(4, AggActionMerge, st1[:], 0, st2[:], outBuf); r != 0 {
		t.Fatalf("merge: %d", r)
	}
	fn := dispatchAgg(4, AggActionFinalize, st1[:], 0, nil, outBuf)
	if fn != 24 || int64(binary.LittleEndian.Uint64(outBuf[16:24])) != 42 {
		t.Fatalf("finalize got n=%d val=%d, want 42", fn, int64(binary.LittleEndian.Uint64(outBuf[16:24])))
	}

	// TableFunc with RowMap.
	writeOutHeader(inBuf, 2, 1, 0)
	inLen = testEncodeVarCol(inBuf, 8, ColText, []string{"a,b", "c"})
	tn := dispatchInvoke(5, 0, inBuf[:inLen], outBuf)
	if tn <= 0 {
		t.Fatalf("tvf failed: %d %q", tn, readErrPayload(outBuf))
	}
	if got := binary.LittleEndian.Uint32(outBuf[0:4]); got != 3 {
		t.Fatalf("tvf rowCount=%d, want 3", got)
	}
	if outBuf[6]&byte(OutFlagHasRowMap) == 0 {
		t.Fatalf("tvf missing RowMap flag")
	}
	if binary.LittleEndian.Uint32(outBuf[8:12]) != 0 || binary.LittleEndian.Uint32(outBuf[12:16]) != 0 || binary.LittleEndian.Uint32(outBuf[16:20]) != 1 {
		t.Fatalf("unexpected rowMap: %v %v %v",
			binary.LittleEndian.Uint32(outBuf[8:12]),
			binary.LittleEndian.Uint32(outBuf[12:16]),
			binary.LittleEndian.Uint32(outBuf[16:20]))
	}

	// VecPairF32 SIMD fallback.
	writeOutHeader(inBuf, 1, 2, 0)
	writeOutColHeader(inBuf, 8, ColVecF32, 0, 2)
	binary.LittleEndian.PutUint32(inBuf[16:20], 0)
	binary.LittleEndian.PutUint32(inBuf[20:24], 2)
	binary.LittleEndian.PutUint32(inBuf[32:36], math.Float32bits(3))
	binary.LittleEndian.PutUint32(inBuf[36:40], math.Float32bits(4))
	writeOutColHeader(inBuf, 40, ColVecF32, 0, 2)
	binary.LittleEndian.PutUint32(inBuf[48:52], 0)
	binary.LittleEndian.PutUint32(inBuf[52:56], 2)
	binary.LittleEndian.PutUint32(inBuf[64:68], math.Float32bits(2))
	binary.LittleEndian.PutUint32(inBuf[68:72], math.Float32bits(5))
	vn := dispatchInvoke(6, 0, inBuf[:72], outBuf)
	if vn != 20 {
		t.Fatalf("dot returned %d", vn)
	}
	if got := math.Float32frombits(binary.LittleEndian.Uint32(outBuf[16:20])); got != 26 {
		t.Fatalf("dot = %v, want 26", got)
	}

	// Classic compat wrapper.
	binary.LittleEndian.PutUint64(arena[0:8], 41)
	if got := RunClassicI64("inc", 0, 1, 16); got != 1 || binary.LittleEndian.Uint64(arena[16:24]) != 42 {
		t.Fatalf("RunClassicI64 failed: ret=%d val=%d", got, binary.LittleEndian.Uint64(arena[16:24]))
	}
}
