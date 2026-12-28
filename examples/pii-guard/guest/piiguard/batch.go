package piiguard

import (
	"encoding/binary"
	"unsafe"
)

// EvalBytesBatch executes fn across an Arrow-style packed byte column in WASM
// linear memory with zero heap allocations.
func EvalBytesBatch(
	inDataPtr, inOffsetsPtr, count,
	outDataPtr, outOffsetsPtr, outCap int32,
	fn func(in, dst []byte) int,
) int32 {
	if count < 0 || count > (1<<28) || outCap < 0 || inDataPtr < 0 || inOffsetsPtr <= 0 || outDataPtr < 0 || outOffsetsPtr <= 0 {
		return ErrInvalidArg
	}
	if count == 0 {
		outOff := unsafe.Slice((*byte)(unsafe.Pointer(uintptr(outOffsetsPtr))), 4)
		binary.LittleEndian.PutUint32(outOff, 0)
		return 0
	}

	offBytes := int(count+1) * 4
	inOff := unsafe.Slice((*byte)(unsafe.Pointer(uintptr(inOffsetsPtr))), offBytes)
	outOff := unsafe.Slice((*byte)(unsafe.Pointer(uintptr(outOffsetsPtr))), offBytes)
	var outData []byte
	if outCap > 0 {
		if outDataPtr == 0 {
			return ErrInvalidArg
		}
		outData = unsafe.Slice((*byte)(unsafe.Pointer(uintptr(outDataPtr))), int(outCap))
	}

	totalIn := binary.LittleEndian.Uint32(inOff[int(count)*4 : int(count)*4+4])
	var inData []byte
	if totalIn > 0 {
		if inDataPtr == 0 {
			return ErrInvalidArg
		}
		inData = unsafe.Slice((*byte)(unsafe.Pointer(uintptr(inDataPtr))), int(totalIn))
	}

	binary.LittleEndian.PutUint32(outOff[0:4], 0)
	outPos := 0
	prev := uint32(0)
	for i := int32(0); i < count; i++ {
		offIdx := int(i) * 4
		start := binary.LittleEndian.Uint32(inOff[offIdx : offIdx+4])
		end := binary.LittleEndian.Uint32(inOff[offIdx+4 : offIdx+8])
		if start < prev || end < start || end > totalIn {
			return ErrInvalidArg
		}
		prev = end

		var elem []byte
		if end > start {
			elem = inData[start:end]
		}
		written := fn(elem, outData[outPos:])
		if written < 0 {
			return int32(written)
		}
		outPos += written
		binary.LittleEndian.PutUint32(outOff[offIdx+4:offIdx+8], uint32(outPos))
	}
	return int32(outPos)
}
