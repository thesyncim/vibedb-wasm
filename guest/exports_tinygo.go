//go:build tinygo.wasm

package guest

//export vibedb_scratch_ptr
func vibedbScratchPtr() *byte {
	return &arena[0]
}

//export vibedb_scratch_cap
func vibedbScratchCap() int32 {
	return BatchArenaCap
}

//export vibedb_set_scratch_base
func vibedbSetScratchBase(base int32) {
	arenaBase = base
}

//export vibedb_manifest
func vibedbManifest(outPtr, outCap int32) int32 {
	out, ok := arenaSlice(outPtr, outCap)
	if !ok {
		return ErrCodeInvalidArg
	}
	return encodeManifest(out)
}

//export vibedb_invoke
func vibedbInvoke(opID, inPtr, inLen, outPtr, outCap int32) int32 {
	inBuf, ok := arenaSlice(inPtr, inLen)
	if !ok {
		return ErrCodeInvalidArg
	}
	outBuf, ok := arenaSlice(outPtr, outCap)
	if !ok {
		return ErrCodeInvalidArg
	}
	return dispatchInvoke(opID, inPtr, inBuf, outBuf)
}

//export vibedb_agg
func vibedbAgg(opID, action, statePtr, stateLen, inPtr, inLen, outPtr, outCap int32) int32 {
	stateBuf, ok := arenaSlice(statePtr, stateLen)
	if !ok {
		return ErrCodeInvalidArg
	}
	var inBuf []byte
	if inLen > 0 {
		inBuf, ok = arenaSlice(inPtr, inLen)
		if !ok {
			return ErrCodeInvalidArg
		}
	}
	var outBuf []byte
	if outCap > 0 {
		outBuf, ok = arenaSlice(outPtr, outCap)
		if !ok {
			return ErrCodeInvalidArg
		}
	}
	return dispatchAgg(opID, action, stateBuf, inPtr, inBuf, outBuf)
}

//go:wasmimport vibedb vibedb_simd_dot_f32
func hostSimdDotF32(aPtr, bPtr, count int32) float32

//go:wasmimport vibedb vibedb_simd_cosine_f32
func hostSimdCosineF32(aPtr, bPtr, count int32) float32

//go:wasmimport vibedb vibedb_simd_l2_f32
func hostSimdL2F32(aPtr, bPtr, count int32) float32

//go:wasmimport vibedb vibedb_host_call
func hostCapCall(namePtr, nameLen, reqPtr, reqLen, respPtr, respCap int32) int32
