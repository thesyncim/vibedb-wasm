package main

import (
	"unsafe"

	"github.com/thesyncim/vibedb-wasm/examples/pii-guard/guest/piiguard"
)

const scratchCap = 256 * 1024

var scratch [scratchCap]byte

//export vibedb_scratch_ptr
func vibedbScratchPtr() int32 {
	return int32(uintptr(unsafe.Pointer(&scratch[0])))
}

//export vibedb_scratch_cap
func vibedbScratchCap() int32 {
	return scratchCap
}

//export vibedb_eval_bytes_batch
func vibedbEvalBytesBatch(inDataPtr, inOffsetsPtr, count, outDataPtr, outOffsetsPtr, outCap int32) int32 {
	return piiguard.EvalBytesBatch(inDataPtr, inOffsetsPtr, count, outDataPtr, outOffsetsPtr, outCap, piiguard.WriteLuhnValid)
}

func main() {}
