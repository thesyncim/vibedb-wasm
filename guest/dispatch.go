package guest

import (
	"encoding/binary"
	"math"
)

func putStr(dst []byte, pos int, s string) (int, bool) {
	if pos+2+len(s) > len(dst) {
		return pos, false
	}
	binary.LittleEndian.PutUint16(dst[pos:pos+2], uint16(len(s)))
	copy(dst[pos+2:], s)
	return pos + 2 + len(s), true
}

func encodeManifest(out []byte) int32 {
	if len(out) < 12 {
		return ErrCodeOutputTooSmall
	}
	copy(out[0:4], ManifestMagic)
	binary.LittleEndian.PutUint16(out[4:6], ABIVersion)
	binary.LittleEndian.PutUint16(out[6:8], uint16(opCount))
	binary.LittleEndian.PutUint32(out[8:12], 0)
	pos := 12

	var ok bool
	if pos, ok = putStr(out, pos, extName); !ok {
		return ErrCodeOutputTooSmall
	}
	if pos, ok = putStr(out, pos, extVersion); !ok {
		return ErrCodeOutputTooSmall
	}
	if pos, ok = putStr(out, pos, extDoc); !ok {
		return ErrCodeOutputTooSmall
	}

	for i := 0; i < opCount; i++ {
		op := &ops[i]
		if pos+8 > len(out) {
			return ErrCodeOutputTooSmall
		}
		binary.LittleEndian.PutUint16(out[pos:pos+2], op.id)
		out[pos+2] = uint8(op.kind)
		out[pos+3] = uint8(op.flags)
		binary.LittleEndian.PutUint32(out[pos+4:pos+8], op.stateBytes)
		pos += 8

		if pos, ok = putStr(out, pos, op.name); !ok {
			return ErrCodeOutputTooSmall
		}
		if pos, ok = putStr(out, pos, op.doc); !ok {
			return ErrCodeOutputTooSmall
		}
		if pos >= len(out) {
			return ErrCodeOutputTooSmall
		}
		out[pos] = uint8(len(op.params))
		pos++
		for j := range op.params {
			if pos >= len(out) {
				return ErrCodeOutputTooSmall
			}
			out[pos] = uint8(op.params[j].Type)
			pos++
			if pos, ok = putStr(out, pos, op.params[j].Name); !ok {
				return ErrCodeOutputTooSmall
			}
		}
		if pos >= len(out) {
			return ErrCodeOutputTooSmall
		}
		out[pos] = uint8(len(op.results))
		pos++
		for j := range op.results {
			if pos >= len(out) {
				return ErrCodeOutputTooSmall
			}
			out[pos] = uint8(op.results[j].Type)
			pos++
			if pos, ok = putStr(out, pos, op.results[j].Name); !ok {
				return ErrCodeOutputTooSmall
			}
		}
	}
	return int32(pos)
}

func alignUp64(v, align uint64) uint64 {
	return (v + align - 1) &^ (align - 1)
}

func validateVarOffsets(offs []byte, elemCount, dataCount uint64) bool {
	prev := uint32(0)
	for r := uint64(0); r <= elemCount; r++ {
		i := int(r * 4)
		cur := binary.LittleEndian.Uint32(offs[i : i+4])
		if (r == 0 && cur != 0) || cur < prev || uint64(cur) > dataCount {
			return false
		}
		prev = cur
	}
	return true
}

func decodeInputFrame(inPtr int32, inBuf []byte, views []inColView) (rowCount int, colCount int, ok bool) {
	inLen := uint64(len(inBuf))
	if inLen < 8 {
		return 0, 0, false
	}
	rowCountU := uint64(binary.LittleEndian.Uint32(inBuf[0:4]))
	if rowCountU > uint64(math.MaxInt32) {
		return 0, 0, false
	}
	rowCount = int(rowCountU)
	colCount = int(binary.LittleEndian.Uint16(inBuf[4:6]))
	if colCount > len(views) {
		return 0, 0, false
	}
	pos := uint64(8)
	for i := 0; i < colCount; i++ {
		pos = alignUp64(pos, 8)
		if pos > inLen || 8 > inLen-pos {
			return 0, 0, false
		}
		p := int(pos)
		ct := ColType(inBuf[p])
		flags := inBuf[p+1]
		dataCountU := uint64(binary.LittleEndian.Uint32(inBuf[p+4 : p+8]))
		pos += 8

		v := &views[i]
		v.typ = ct
		v.broadcast = flags&ColFlagBroadcast != 0
		v.nulls = nil
		v.offs = nil
		v.vecData = nil
		v.vecBase = 0

		elemCount := rowCountU
		if v.broadcast {
			elemCount = 1
		}
		if flags&ColFlagHasNulls != 0 {
			nullBytes := (elemCount + 7) / 8
			if nullBytes > inLen-pos {
				return 0, 0, false
			}
			v.nulls = inBuf[int(pos):int(pos+nullBytes)]
			pos += nullBytes
		}
		pos = alignUp64(pos, 16)
		if pos > inLen {
			return 0, 0, false
		}
		switch ct {
		case ColI64, ColF64:
			if dataCountU != elemCount || elemCount > (inLen-pos)/8 {
				return 0, 0, false
			}
			byteLen := elemCount * 8
			v.data = inBuf[int(pos):int(pos+byteLen)]
			pos += byteLen
		case ColF32:
			if dataCountU != elemCount || elemCount > (inLen-pos)/4 {
				return 0, 0, false
			}
			byteLen := elemCount * 4
			v.data = inBuf[int(pos):int(pos+byteLen)]
			pos += byteLen
		case ColBool:
			if dataCountU != elemCount || elemCount > inLen-pos {
				return 0, 0, false
			}
			v.data = inBuf[int(pos):int(pos+elemCount)]
			pos += elemCount
		case ColText, ColBytes, ColJSON:
			offBytes := (elemCount + 1) * 4
			if offBytes > inLen-pos || dataCountU > inLen-pos-offBytes {
				return 0, 0, false
			}
			offs := inBuf[int(pos):int(pos+offBytes)]
			if !validateVarOffsets(offs, elemCount, dataCountU) {
				return 0, 0, false
			}
			v.offs = offs
			pos += offBytes
			v.data = inBuf[int(pos):int(pos+dataCountU)]
			pos += dataCountU
		case ColVecF32:
			offBytes := (elemCount + 1) * 4
			if offBytes > inLen-pos {
				return 0, 0, false
			}
			offs := inBuf[int(pos):int(pos+offBytes)]
			if !validateVarOffsets(offs, elemCount, dataCountU) {
				return 0, 0, false
			}
			v.offs = offs
			pos += offBytes
			pos = alignUp64(pos, 16)
			if pos > inLen || dataCountU > (inLen-pos)/4 {
				return 0, 0, false
			}
			byteLen := dataCountU * 4
			v.vecData = inBuf[int(pos):int(pos+byteLen)]
			v.vecBase = inPtr + int32(pos)
			pos += byteLen
		default:
			return 0, 0, false
		}
	}
	return rowCount, colCount, true
}

func failWithErr(outBuf []byte, err error) int32 {
	if ge, ok := err.(*Error); ok {
		if ge.Code == ErrCodeOutputTooSmall {
			return ErrCodeOutputTooSmall
		}
		writeErrPayload(outBuf, ge.Msg)
		return ge.Code
	}
	writeErrPayload(outBuf, err.Error())
	return ErrCodeFault
}

func writeOutHeader(outBuf []byte, rowCount, colCount int, outFlags uint16) {
	binary.LittleEndian.PutUint32(outBuf[0:4], uint32(rowCount))
	binary.LittleEndian.PutUint16(outBuf[4:6], uint16(colCount))
	binary.LittleEndian.PutUint16(outBuf[6:8], outFlags)
}

func writeOutColHeader(outBuf []byte, pos int, ct ColType, flags uint8, dataCount uint32) {
	outBuf[pos] = uint8(ct)
	outBuf[pos+1] = flags
	outBuf[pos+2] = 0
	outBuf[pos+3] = 0
	binary.LittleEndian.PutUint32(outBuf[pos+4:pos+8], dataCount)
}

// Package-level reusable scratch for single-threaded WASM instances so
// dispatchInvoke and dispatchAgg perform ZERO guest heap allocations
// (critical under TinyGo -gc=leaking across millions of invocations).
var (
	invokeViewsBuf [MaxOpParams]inColView
	invokeCall     Call
	invokeWriter   BytesWriter
	aggViewsBuf    [MaxOpParams]inColView
	aggCall        Call
	aggRow         Row
	tvfRow         Row
)

func dispatchInvoke(opID, inPtr int32, inBuf, outBuf []byte) int32 {
	if opID < 0 || int(opID) >= opCount {
		writeErrPayload(outBuf, "unknown op id")
		return ErrCodeInvalidArg
	}
	op := &ops[opID]
	rowCount, colCount, ok := decodeInputFrame(inPtr, inBuf, invokeViewsBuf[:])
	if !ok || colCount != len(op.params) {
		writeErrPayload(outBuf, "invalid input batch frame")
		return ErrCodeInvalidArg
	}
	views := invokeViewsBuf[:colCount]

	if op.kind == OpTable {
		return dispatchTable(op, rowCount, views, outBuf)
	}
	if op.kind != OpScalar {
		writeErrPayload(outBuf, "op is not scalar or table")
		return ErrCodeInvalidArg
	}

	// Fast paths for unary/binary typed registrations (zero per-row overhead).
	switch {
	case op.fnI64 != nil && len(views[0].nulls) == 0 && !views[0].broadcast:
		need := 16 + rowCount*8
		if need > len(outBuf) {
			return ErrCodeOutputTooSmall
		}
		writeOutHeader(outBuf, rowCount, 1, 0)
		writeOutColHeader(outBuf, 8, ColI64, 0, uint32(rowCount))
		src := views[0].data
		dst := outBuf[16:need]
		for i := 0; i < rowCount; i++ {
			off := i * 8
			v := int64(binary.LittleEndian.Uint64(src[off : off+8]))
			binary.LittleEndian.PutUint64(dst[off:off+8], uint64(op.fnI64(v)))
		}
		return int32(need)

	case op.fnF64 != nil && len(views[0].nulls) == 0 && !views[0].broadcast:
		need := 16 + rowCount*8
		if need > len(outBuf) {
			return ErrCodeOutputTooSmall
		}
		writeOutHeader(outBuf, rowCount, 1, 0)
		writeOutColHeader(outBuf, 8, ColF64, 0, uint32(rowCount))
		src := views[0].data
		dst := outBuf[16:need]
		for i := 0; i < rowCount; i++ {
			off := i * 8
			v := math.Float64frombits(binary.LittleEndian.Uint64(src[off : off+8]))
			binary.LittleEndian.PutUint64(dst[off:off+8], math.Float64bits(op.fnF64(v)))
		}
		return int32(need)

	case op.fnF32 != nil && len(views[0].nulls) == 0 && !views[0].broadcast:
		need := 16 + rowCount*4
		if need > len(outBuf) {
			return ErrCodeOutputTooSmall
		}
		writeOutHeader(outBuf, rowCount, 1, 0)
		writeOutColHeader(outBuf, 8, ColF32, 0, uint32(rowCount))
		src := views[0].data
		dst := outBuf[16:need]
		for i := 0; i < rowCount; i++ {
			off := i * 4
			v := math.Float32frombits(binary.LittleEndian.Uint32(src[off : off+4]))
			binary.LittleEndian.PutUint32(dst[off:off+4], math.Float32bits(op.fnF32(v)))
		}
		return int32(need)

	case op.fnI64Binary != nil && len(views[0].nulls) == 0 && len(views[1].nulls) == 0 && !views[0].broadcast && !views[1].broadcast:
		need := 16 + rowCount*8
		if need > len(outBuf) {
			return ErrCodeOutputTooSmall
		}
		writeOutHeader(outBuf, rowCount, 1, 0)
		writeOutColHeader(outBuf, 8, ColI64, 0, uint32(rowCount))
		aSrc := views[0].data
		bSrc := views[1].data
		dst := outBuf[16:need]
		for i := 0; i < rowCount; i++ {
			off := i * 8
			a := int64(binary.LittleEndian.Uint64(aSrc[off : off+8]))
			b := int64(binary.LittleEndian.Uint64(bSrc[off : off+8]))
			binary.LittleEndian.PutUint64(dst[off:off+8], uint64(op.fnI64Binary(a, b)))
		}
		return int32(need)

	case op.fnF64Binary != nil && len(views[0].nulls) == 0 && len(views[1].nulls) == 0 && !views[0].broadcast && !views[1].broadcast:
		need := 16 + rowCount*8
		if need > len(outBuf) {
			return ErrCodeOutputTooSmall
		}
		writeOutHeader(outBuf, rowCount, 1, 0)
		writeOutColHeader(outBuf, 8, ColF64, 0, uint32(rowCount))
		aSrc := views[0].data
		bSrc := views[1].data
		dst := outBuf[16:need]
		for i := 0; i < rowCount; i++ {
			off := i * 8
			a := math.Float64frombits(binary.LittleEndian.Uint64(aSrc[off : off+8]))
			b := math.Float64frombits(binary.LittleEndian.Uint64(bSrc[off : off+8]))
			binary.LittleEndian.PutUint64(dst[off:off+8], math.Float64bits(op.fnF64Binary(a, b)))
		}
		return int32(need)

	case op.fnBytes != nil && len(views[0].nulls) == 0 && !views[0].broadcast:
		offBytes := (rowCount + 1) * 4
		dataStart := 16 + offBytes
		if dataStart > len(outBuf) {
			return ErrCodeOutputTooSmall
		}
		inOff := views[0].offs
		inData := views[0].data
		outOff := outBuf[16:dataStart]
		binary.LittleEndian.PutUint32(outOff[0:4], 0)
		wPos := 0
		for i := 0; i < rowCount; i++ {
			s := binary.LittleEndian.Uint32(inOff[i*4 : i*4+4])
			e := binary.LittleEndian.Uint32(inOff[i*4+4 : i*4+8])
			invokeWriter.reset(outBuf[dataStart+wPos:])
			if err := op.fnBytes(inData[s:e], &invokeWriter); err != nil {
				return failWithErr(outBuf, err)
			}
			wPos += invokeWriter.pos
			binary.LittleEndian.PutUint32(outOff[i*4+4:i*4+8], uint32(wPos))
		}
		writeOutHeader(outBuf, rowCount, 1, 0)
		writeOutColHeader(outBuf, 8, op.results[0].Type, 0, uint32(wPos))
		return int32(dataStart + wPos)

	case op.fnBytesToBool != nil && len(views[0].nulls) == 0 && !views[0].broadcast:
		need := 16 + rowCount
		if need > len(outBuf) {
			return ErrCodeOutputTooSmall
		}
		writeOutHeader(outBuf, rowCount, 1, 0)
		writeOutColHeader(outBuf, 8, ColBool, 0, uint32(rowCount))
		inOff := views[0].offs
		inData := views[0].data
		dst := outBuf[16:need]
		for i := 0; i < rowCount; i++ {
			s := binary.LittleEndian.Uint32(inOff[i*4 : i*4+4])
			e := binary.LittleEndian.Uint32(inOff[i*4+4 : i*4+8])
			if op.fnBytesToBool(inData[s:e]) {
				dst[i] = 1
			} else {
				dst[i] = 0
			}
		}
		return int32(need)

	case op.fnBytesToI64 != nil && len(views[0].nulls) == 0 && !views[0].broadcast:
		need := 16 + rowCount*8
		if need > len(outBuf) {
			return ErrCodeOutputTooSmall
		}
		inOff := views[0].offs
		inData := views[0].data
		dst := outBuf[16:need]
		for i := 0; i < rowCount; i++ {
			s := binary.LittleEndian.Uint32(inOff[i*4 : i*4+4])
			e := binary.LittleEndian.Uint32(inOff[i*4+4 : i*4+8])
			v, err := op.fnBytesToI64(inData[s:e])
			if err != nil {
				return failWithErr(outBuf, err)
			}
			binary.LittleEndian.PutUint64(dst[i*8:i*8+8], uint64(v))
		}
		writeOutHeader(outBuf, rowCount, 1, 0)
		writeOutColHeader(outBuf, 8, ColI64, 0, uint32(rowCount))
		return int32(need)

	case op.fnBytesToF64 != nil && len(views[0].nulls) == 0 && !views[0].broadcast:
		need := 16 + rowCount*8
		if need > len(outBuf) {
			return ErrCodeOutputTooSmall
		}
		inOff := views[0].offs
		inData := views[0].data
		dst := outBuf[16:need]
		for i := 0; i < rowCount; i++ {
			s := binary.LittleEndian.Uint32(inOff[i*4 : i*4+4])
			e := binary.LittleEndian.Uint32(inOff[i*4+4 : i*4+8])
			v, err := op.fnBytesToF64(inData[s:e])
			if err != nil {
				return failWithErr(outBuf, err)
			}
			binary.LittleEndian.PutUint64(dst[i*8:i*8+8], math.Float64bits(v))
		}
		writeOutHeader(outBuf, rowCount, 1, 0)
		writeOutColHeader(outBuf, 8, ColF64, 0, uint32(rowCount))
		return int32(need)

	case op.fnVecPairF32 != nil && rowCount == 1 && len(views[0].nulls) == 0 && len(views[1].nulls) == 0 && !views[0].broadcast && !views[1].broadcast:
		if len(outBuf) < 20 {
			return ErrCodeOutputTooSmall
		}
		r := Row{cols: views, rowIdx: 0}
		val := op.fnVecPairF32(r.ArgVecF32(0), r.ArgVecF32(1))
		writeOutHeader(outBuf, 1, 1, 0)
		writeOutColHeader(outBuf, 8, ColF32, 0, 1)
		binary.LittleEndian.PutUint32(outBuf[16:20], math.Float32bits(val))
		return 20
	}

	return dispatchGeneralScalar(op, rowCount, views, outBuf)
}

func invokeOpRow(op *opEntry, c *Call) error {
	switch {
	case op.fnFunc != nil:
		return op.fnFunc(c)
	case op.fnI64 != nil:
		c.ReturnI64(op.fnI64(c.ArgI64(0)))
	case op.fnF64 != nil:
		c.ReturnF64(op.fnF64(c.ArgF64(0)))
	case op.fnF32 != nil:
		c.ReturnF32(op.fnF32(c.ArgF32(0)))
	case op.fnI64Binary != nil:
		c.ReturnI64(op.fnI64Binary(c.ArgI64(0), c.ArgI64(1)))
	case op.fnF64Binary != nil:
		c.ReturnF64(op.fnF64Binary(c.ArgF64(0), c.ArgF64(1)))
	case op.fnBytes != nil:
		return op.fnBytes(c.ArgBytes(0), c.ReturnWriter())
	case op.fnBytesToBool != nil:
		c.ReturnBool(op.fnBytesToBool(c.ArgBytes(0)))
	case op.fnBytesToI64 != nil:
		v, err := op.fnBytesToI64(c.ArgBytes(0))
		if err != nil {
			return err
		}
		c.ReturnI64(v)
	case op.fnBytesToF64 != nil:
		v, err := op.fnBytesToF64(c.ArgBytes(0))
		if err != nil {
			return err
		}
		c.ReturnF64(v)
	case op.fnVecPairF32 != nil:
		c.ReturnF32(op.fnVecPairF32(c.ArgVecF32(0), c.ArgVecF32(1)))
	default:
		return InvalidArg("op has no handler")
	}
	return nil
}

func dispatchGeneralScalar(op *opEntry, rowCount int, views []inColView, outBuf []byte) int32 {
	retType := op.results[0].Type
	strict := op.flags&OpFlagStrict != 0
	nullBytes := (rowCount + 7) / 8

	// Compute layout reserving space for a NULL bitmap if any row may be null.
	hasAnyNull := false
	dataOff := 16
	if isVarBytesCol(retType) {
		offBytes := (rowCount + 1) * 4
		dataStart := alignUp(16+nullBytes, 16) + offBytes
		if dataStart > len(outBuf) {
			return ErrCodeOutputTooSmall
		}
		// Write offsets + payload at dataStart; if no nulls appear, compact header
		// only if needed (or simply emit ColFlagHasNulls when hasAnyNull is true).
		nullSlice := outBuf[16 : 16+nullBytes]
		clear(nullSlice)
		offBase := alignUp(16+nullBytes, 16)
		outOff := outBuf[offBase : offBase+offBytes]
		binary.LittleEndian.PutUint32(outOff[0:4], 0)

		invokeCall.cols = views
		wPos := 0
		for i := 0; i < rowCount; i++ {
			invokeCall.rowIdx = i
			invokeCall.resetResult(retType, outBuf[dataStart+wPos:])
			if strict && anyArgNull(&invokeCall.Row) {
				invokeCall.hasNull = true
			} else if err := invokeOpRow(op, &invokeCall); err != nil {
				return failWithErr(outBuf, err)
			}
			if invokeCall.hasNull {
				hasAnyNull = true
				nullSlice[i>>3] |= 1 << uint(i&7)
			} else if invokeCall.wroteW {
				wPos += invokeCall.retWriter.pos
			}
			binary.LittleEndian.PutUint32(outOff[i*4+4:i*4+8], uint32(wPos))
		}
		if hasAnyNull {
			writeOutHeader(outBuf, rowCount, 1, 0)
			writeOutColHeader(outBuf, 8, retType, ColFlagHasNulls, uint32(wPos))
			return int32(dataStart + wPos)
		}
		// Compact out the empty null bitmap so offsets start immediately at byte 16.
		if offBase != 16 {
			copy(outBuf[16:16+offBytes+wPos], outBuf[offBase:offBase+offBytes+wPos])
		}
		writeOutHeader(outBuf, rowCount, 1, 0)
		writeOutColHeader(outBuf, 8, retType, 0, uint32(wPos))
		return int32(16 + offBytes + wPos)
	}

	elemSize := 8
	switch retType {
	case ColF32:
		elemSize = 4
	case ColBool:
		elemSize = 1
	}
	payloadStart := alignUp(16+nullBytes, 16)
	need := payloadStart + rowCount*elemSize
	if need > len(outBuf) {
		return ErrCodeOutputTooSmall
	}
	nullSlice := outBuf[16 : 16+nullBytes]
	clear(nullSlice)
	dst := outBuf[payloadStart:need]
	invokeCall.cols = views
	for i := 0; i < rowCount; i++ {
		invokeCall.rowIdx = i
		invokeCall.resetResult(retType, nil)
		if strict && anyArgNull(&invokeCall.Row) {
			invokeCall.hasNull = true
		} else if err := invokeOpRow(op, &invokeCall); err != nil {
			return failWithErr(outBuf, err)
		}
		if invokeCall.hasNull {
			hasAnyNull = true
			nullSlice[i>>3] |= 1 << uint(i&7)
			continue
		}
		writeFixedCell(dst, i, retType, &invokeCall)
	}
	if hasAnyNull {
		writeOutHeader(outBuf, rowCount, 1, 0)
		writeOutColHeader(outBuf, 8, retType, ColFlagHasNulls, uint32(rowCount))
		return int32(need)
	}
	if payloadStart != dataOff {
		copy(outBuf[16:16+rowCount*elemSize], dst)
	}
	writeOutHeader(outBuf, rowCount, 1, 0)
	writeOutColHeader(outBuf, 8, retType, 0, uint32(rowCount))
	return int32(16 + rowCount*elemSize)
}

func anyArgNull(r *Row) bool {
	for i := range r.cols {
		if r.cols[i].isNull(r.rowIdx) {
			return true
		}
	}
	return false
}

func writeFixedCell(dst []byte, row int, t ColType, c *Call) {
	switch t {
	case ColI64:
		binary.LittleEndian.PutUint64(dst[row*8:row*8+8], uint64(c.retI64))
	case ColF64:
		binary.LittleEndian.PutUint64(dst[row*8:row*8+8], math.Float64bits(c.retF64))
	case ColF32:
		binary.LittleEndian.PutUint32(dst[row*4:row*4+4], math.Float32bits(c.retF32))
	case ColBool:
		if c.retBool {
			dst[row] = 1
		} else {
			dst[row] = 0
		}
	}
}

// Reusable scratch for TVF encoding (uses tail of outBuf).
var tvfEmitter TableEmitter

func dispatchTable(op *opEntry, rowCount int, views []inColView, outBuf []byte) int32 {
	// Use second half of outBuf as temporary emitter staging so we can encode the
	// final contiguous output frame cleanly into outBuf[0:...].
	stageStart := alignUp(len(outBuf)/2, 16)
	if stageStart >= len(outBuf) {
		return ErrCodeOutputTooSmall
	}
	tvfEmitter.reset(op.results, outBuf[stageStart:])
	tvfRow.cols = views
	for i := 0; i < rowCount; i++ {
		tvfRow.rowIdx = i
		tvfEmitter.inputRow = uint32(i)
		if err := op.fnTable(&tvfRow, &tvfEmitter); err != nil {
			return failWithErr(outBuf, err)
		}
		if tvfEmitter.err != nil {
			return failWithErr(outBuf, tvfEmitter.err)
		}
	}

	outRows := tvfEmitter.rowCount
	nCols := len(op.results)
	pos := 8
	if pos+outRows*4 > stageStart {
		return ErrCodeOutputTooSmall
	}
	writeOutHeader(outBuf, outRows, nCols, OutFlagHasRowMap)
	for i := 0; i < outRows; i++ {
		binary.LittleEndian.PutUint32(outBuf[pos+i*4:pos+i*4+4], tvfEmitter.rowMap[i])
	}
	pos += outRows * 4

	for ci := 0; ci < nCols; ci++ {
		cb := &tvfEmitter.cols[ci]
		pos = alignUp(pos, 8)
		if pos+8 > stageStart {
			return ErrCodeOutputTooSmall
		}
		hdrPos := pos
		pos += 8
		var flags uint8
		if cb.hasNull {
			flags |= ColFlagHasNulls
			nullBytes := (outRows + 7) / 8
			if pos+nullBytes > stageStart {
				return ErrCodeOutputTooSmall
			}
			copy(outBuf[pos:pos+nullBytes], cb.nulls[:nullBytes])
			pos += nullBytes
		}
		pos = alignUp(pos, 16)
		var dataCount uint32
		if isVarBytesCol(cb.typ) {
			offBytes := (outRows + 1) * 4
			if pos+offBytes+len(cb.vals) > stageStart {
				return ErrCodeOutputTooSmall
			}
			for r := 0; r <= outRows; r++ {
				binary.LittleEndian.PutUint32(outBuf[pos+r*4:pos+r*4+4], cb.offs[r])
			}
			pos += offBytes
			copy(outBuf[pos:pos+len(cb.vals)], cb.vals)
			pos += len(cb.vals)
			dataCount = uint32(len(cb.vals))
		} else {
			if pos+len(cb.vals) > stageStart {
				return ErrCodeOutputTooSmall
			}
			copy(outBuf[pos:pos+len(cb.vals)], cb.vals)
			pos += len(cb.vals)
			dataCount = uint32(outRows)
		}
		writeOutColHeader(outBuf, hdrPos, cb.typ, flags, dataCount)
	}
	return int32(pos)
}

func dispatchAgg(opID, action int32, stateBuf []byte, inPtr int32, inBuf, outBuf []byte) int32 {
	if opID < 0 || int(opID) >= opCount {
		writeErrPayload(outBuf, "unknown op id")
		return ErrCodeInvalidArg
	}
	op := &ops[opID]
	if op.kind != OpAggregate {
		writeErrPayload(outBuf, "op is not an aggregate")
		return ErrCodeInvalidArg
	}
	if uint32(len(stateBuf)) != op.stateBytes {
		writeErrPayload(outBuf, "aggregate state size mismatch")
		return ErrCodeInvalidArg
	}
	switch action {
	case AggActionInit:
		clear(stateBuf)
		if op.agg.Init != nil {
			op.agg.Init(stateBuf)
		}
		return 0

	case AggActionStep:
		rowCount, colCount, ok := decodeInputFrame(inPtr, inBuf, aggViewsBuf[:])
		if !ok || colCount != len(op.params) {
			writeErrPayload(outBuf, "invalid aggregate input frame")
			return ErrCodeInvalidArg
		}
		aggRow.cols = aggViewsBuf[:colCount]
		for i := 0; i < rowCount; i++ {
			aggRow.rowIdx = i
			if err := op.agg.Step(stateBuf, &aggRow); err != nil {
				return failWithErr(outBuf, err)
			}
		}
		return 0

	case AggActionMerge:
		if len(inBuf) != int(op.stateBytes) {
			writeErrPayload(outBuf, "aggregate merge state size mismatch")
			return ErrCodeInvalidArg
		}
		if err := op.agg.Merge(stateBuf, inBuf); err != nil {
			return failWithErr(outBuf, err)
		}
		return 0

	case AggActionFinalize:
		retType := op.results[0].Type
		if isVarBytesCol(retType) {
			if len(outBuf) < 24 {
				return ErrCodeOutputTooSmall
			}
			aggCall.resetResult(retType, outBuf[24:])
			if err := op.agg.Finalize(stateBuf, &aggCall); err != nil {
				return failWithErr(outBuf, err)
			}
			if aggCall.hasNull {
				writeOutHeader(outBuf, 0, 1, 0)
				writeOutColHeader(outBuf, 8, retType, 0, 0)
				return 16
			}
			wLen := aggCall.retWriter.pos
			writeOutHeader(outBuf, 1, 1, 0)
			writeOutColHeader(outBuf, 8, retType, 0, uint32(wLen))
			binary.LittleEndian.PutUint32(outBuf[16:20], 0)
			binary.LittleEndian.PutUint32(outBuf[20:24], uint32(wLen))
			return int32(24 + wLen)
		}
		elemSize := 8
		if retType == ColF32 {
			elemSize = 4
		} else if retType == ColBool {
			elemSize = 1
		}
		if len(outBuf) < 16+elemSize {
			return ErrCodeOutputTooSmall
		}
		aggCall.resetResult(retType, nil)
		if err := op.agg.Finalize(stateBuf, &aggCall); err != nil {
			return failWithErr(outBuf, err)
		}
		if aggCall.hasNull {
			writeOutHeader(outBuf, 0, 1, 0)
			writeOutColHeader(outBuf, 8, retType, 0, 0)
			return 16
		}
		writeOutHeader(outBuf, 1, 1, 0)
		writeOutColHeader(outBuf, 8, retType, 0, 1)
		writeFixedCell(outBuf[16:16+elemSize], 0, retType, &aggCall)
		return int32(16 + elemSize)

	default:
		writeErrPayload(outBuf, "unknown aggregate action")
		return ErrCodeInvalidArg
	}
}
