package guest

import (
	"encoding/binary"
	"math"
)

// Zero-unsafe classic VibeDB Columnar Batch ABI wrappers. Extensions that also
// wish to bind directly to VibeDB SQL's classic vibedb_eval_* symbols can export
// one-line wrappers delegating here — with zero "unsafe" imports.

func validClassicSpan(ptr, byteLen int32) (int, bool) {
	if byteLen < 0 {
		return 0, false
	}
	return arenaOffset(ptr, byteLen)
}

// RunClassicI64 evaluates a registered unary I64 op using classic ABI pointers.
func RunClassicI64(opName string, inPtr, count, outPtr int32) int32 {
	op := findOpByName(opName)
	if op == nil || op.fnI64 == nil || count < 0 {
		return ErrCodeInvalidArg
	}
	if count == 0 {
		return 0
	}
	byteLen := int64(count) * 8
	if byteLen > int64(len(arena)) {
		return ErrCodeInvalidArg
	}
	inOff, ok := validClassicSpan(inPtr, int32(byteLen))
	if !ok {
		return ErrCodeInvalidArg
	}
	outOff, ok := validClassicSpan(outPtr, int32(byteLen))
	if !ok {
		return ErrCodeInvalidArg
	}
	for i := 0; i < int(count); i++ {
		o := i * 8
		v := int64(binary.LittleEndian.Uint64(arena[inOff+o : inOff+o+8]))
		binary.LittleEndian.PutUint64(arena[outOff+o:outOff+o+8], uint64(op.fnI64(v)))
	}
	return count
}

// RunClassicF64 evaluates a registered unary F64 op using classic ABI pointers.
func RunClassicF64(opName string, inPtr, count, outPtr int32) int32 {
	op := findOpByName(opName)
	if op == nil || op.fnF64 == nil || count < 0 {
		return ErrCodeInvalidArg
	}
	if count == 0 {
		return 0
	}
	byteLen := int64(count) * 8
	if byteLen > int64(len(arena)) {
		return ErrCodeInvalidArg
	}
	inOff, ok := validClassicSpan(inPtr, int32(byteLen))
	if !ok {
		return ErrCodeInvalidArg
	}
	outOff, ok := validClassicSpan(outPtr, int32(byteLen))
	if !ok {
		return ErrCodeInvalidArg
	}
	for i := 0; i < int(count); i++ {
		o := i * 8
		v := math.Float64frombits(binary.LittleEndian.Uint64(arena[inOff+o : inOff+o+8]))
		binary.LittleEndian.PutUint64(arena[outOff+o:outOff+o+8], math.Float64bits(op.fnF64(v)))
	}
	return count
}

// RunClassicF32 evaluates a registered unary F32 op using classic ABI pointers.
func RunClassicF32(opName string, inPtr, count, outPtr int32) int32 {
	op := findOpByName(opName)
	if op == nil || op.fnF32 == nil || count < 0 {
		return ErrCodeInvalidArg
	}
	if count == 0 {
		return 0
	}
	byteLen := int64(count) * 4
	if byteLen > int64(len(arena)) {
		return ErrCodeInvalidArg
	}
	inOff, ok := validClassicSpan(inPtr, int32(byteLen))
	if !ok {
		return ErrCodeInvalidArg
	}
	outOff, ok := validClassicSpan(outPtr, int32(byteLen))
	if !ok {
		return ErrCodeInvalidArg
	}
	for i := 0; i < int(count); i++ {
		o := i * 4
		v := math.Float32frombits(binary.LittleEndian.Uint32(arena[inOff+o : inOff+o+4]))
		binary.LittleEndian.PutUint32(arena[outOff+o:outOff+o+4], math.Float32bits(op.fnF32(v)))
	}
	return count
}

// RunClassicI64Binary evaluates a registered binary I64 op using classic ABI pointers.
func RunClassicI64Binary(opName string, aPtr, bPtr, count, outPtr int32) int32 {
	op := findOpByName(opName)
	if op == nil || op.fnI64Binary == nil || count < 0 {
		return ErrCodeInvalidArg
	}
	if count == 0 {
		return 0
	}
	byteLen := int64(count) * 8
	if byteLen > int64(len(arena)) {
		return ErrCodeInvalidArg
	}
	aOff, ok := validClassicSpan(aPtr, int32(byteLen))
	if !ok {
		return ErrCodeInvalidArg
	}
	bOff, ok := validClassicSpan(bPtr, int32(byteLen))
	if !ok {
		return ErrCodeInvalidArg
	}
	outOff, ok := validClassicSpan(outPtr, int32(byteLen))
	if !ok {
		return ErrCodeInvalidArg
	}
	for i := 0; i < int(count); i++ {
		o := i * 8
		a := int64(binary.LittleEndian.Uint64(arena[aOff+o : aOff+o+8]))
		b := int64(binary.LittleEndian.Uint64(arena[bOff+o : bOff+o+8]))
		binary.LittleEndian.PutUint64(arena[outOff+o:outOff+o+8], uint64(op.fnI64Binary(a, b)))
	}
	return count
}

// RunClassicBytes evaluates a registered Text/Bytes/JSON op using classic ABI pointers.
func RunClassicBytes(opName string, inDataPtr, inOffsetsPtr, count, outDataPtr, outOffsetsPtr, outCap int32) int32 {
	op := findOpByName(opName)
	if op == nil || op.fnBytes == nil || count < 0 || outCap < 0 {
		return ErrCodeInvalidArg
	}
	offBytes := (int64(count) + 1) * 4
	if offBytes > int64(len(arena)) {
		return ErrCodeInvalidArg
	}
	inOffBase, ok := validClassicSpan(inOffsetsPtr, int32(offBytes))
	if !ok {
		return ErrCodeInvalidArg
	}
	outOffBase, ok := validClassicSpan(outOffsetsPtr, int32(offBytes))
	if !ok {
		return ErrCodeInvalidArg
	}
	outDataBase, ok := validClassicSpan(outDataPtr, outCap)
	if !ok {
		return ErrCodeInvalidArg
	}
	binary.LittleEndian.PutUint32(arena[outOffBase:outOffBase+4], 0)
	if count == 0 {
		return 0
	}
	totalIn := binary.LittleEndian.Uint32(arena[inOffBase+int(count)*4 : inOffBase+int(count)*4+4])
	if uint64(totalIn) > uint64(len(arena)) {
		return ErrCodeInvalidArg
	}
	inDataBase, ok := validClassicSpan(inDataPtr, int32(totalIn))
	if !ok {
		return ErrCodeInvalidArg
	}
	var w BytesWriter
	outPos := 0
	prev := uint32(0)
	for i := 0; i < int(count); i++ {
		s := binary.LittleEndian.Uint32(arena[inOffBase+i*4 : inOffBase+i*4+4])
		e := binary.LittleEndian.Uint32(arena[inOffBase+i*4+4 : inOffBase+i*4+8])
		if s < prev || e < s || e > totalIn {
			return ErrCodeInvalidArg
		}
		prev = e
		w.reset(arena[outDataBase+outPos : outDataBase+int(outCap)])
		if err := op.fnBytes(arena[inDataBase+int(s):inDataBase+int(e)], &w); err != nil {
			if ge, ok := err.(*Error); ok && ge.Code == ErrCodeOutputTooSmall {
				return ErrCodeOutputTooSmall
			}
			return ErrCodeFault
		}
		outPos += w.pos
		binary.LittleEndian.PutUint32(arena[outOffBase+i*4+4:outOffBase+i*4+8], uint32(outPos))
	}
	return int32(outPos)
}

// RunClassicF32Dot evaluates host SIMD dot product over classic ABI pointers.
func RunClassicF32Dot(aPtr, bPtr, count int32) float32 {
	if count < 0 || int64(count)*4 > int64(len(arena)) {
		return float32(math.NaN())
	}
	if count == 0 {
		return 0
	}
	if _, ok := validClassicSpan(aPtr, count*4); !ok {
		return float32(math.NaN())
	}
	if _, ok := validClassicSpan(bPtr, count*4); !ok {
		return float32(math.NaN())
	}
	return hostSimdDotF32(aPtr, bPtr, count)
}

// RunClassicF32Cosine evaluates host SIMD cosine similarity over classic ABI pointers.
func RunClassicF32Cosine(aPtr, bPtr, count int32) float32 {
	if count < 0 || int64(count)*4 > int64(len(arena)) {
		return float32(math.NaN())
	}
	if count == 0 {
		return 0
	}
	if _, ok := validClassicSpan(aPtr, count*4); !ok {
		return float32(math.NaN())
	}
	if _, ok := validClassicSpan(bPtr, count*4); !ok {
		return float32(math.NaN())
	}
	return hostSimdCosineF32(aPtr, bPtr, count)
}

// RunClassicF32L2 evaluates host SIMD squared L2 distance over classic ABI pointers.
func RunClassicF32L2(aPtr, bPtr, count int32) float32 {
	if count < 0 || int64(count)*4 > int64(len(arena)) {
		return float32(math.NaN())
	}
	if count == 0 {
		return 0
	}
	if _, ok := validClassicSpan(aPtr, count*4); !ok {
		return float32(math.NaN())
	}
	if _, ok := validClassicSpan(bPtr, count*4); !ok {
		return float32(math.NaN())
	}
	return hostSimdL2F32(aPtr, bPtr, count)
}
