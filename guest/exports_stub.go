//go:build !tinygo.wasm

package guest

import (
	"encoding/binary"
	"math"
)

// Pure-Go fallbacks for native `go test` execution outside TinyGo WASM.

var testHostCaps map[string]func(req, dst []byte) (int, error)

// SetTestHostCap registers a mock host capability used by HostCall when running
// guest code directly under `go test` (non-WASM builds). Passing nil clears it.
func SetTestHostCap(name string, fn func(req, dst []byte) (int, error)) {
	if fn == nil {
		delete(testHostCaps, name)
		return
	}
	if testHostCaps == nil {
		testHostCaps = make(map[string]func(req, dst []byte) (int, error))
	}
	testHostCaps[name] = fn
}

func hostSimdDotF32(aPtr, bPtr, count int32) float32 {
	if count <= 0 {
		return 0
	}
	byteLen := int32(count) * 4
	a, ok := arenaSlice(aPtr, byteLen)
	if !ok {
		return float32(math.NaN())
	}
	b, ok := arenaSlice(bPtr, byteLen)
	if !ok {
		return float32(math.NaN())
	}
	var sum float32
	for i := 0; i+4 <= len(a); i += 4 {
		af := math.Float32frombits(binary.LittleEndian.Uint32(a[i : i+4]))
		bf := math.Float32frombits(binary.LittleEndian.Uint32(b[i : i+4]))
		sum += af * bf
	}
	return sum
}

func hostSimdCosineF32(aPtr, bPtr, count int32) float32 {
	if count <= 0 {
		return 0
	}
	byteLen := int32(count) * 4
	a, ok := arenaSlice(aPtr, byteLen)
	if !ok {
		return float32(math.NaN())
	}
	b, ok := arenaSlice(bPtr, byteLen)
	if !ok {
		return float32(math.NaN())
	}
	var dot, na, nb float32
	for i := 0; i+4 <= len(a); i += 4 {
		af := math.Float32frombits(binary.LittleEndian.Uint32(a[i : i+4]))
		bf := math.Float32frombits(binary.LittleEndian.Uint32(b[i : i+4]))
		dot += af * bf
		na += af * af
		nb += bf * bf
	}
	denom := float32(math.Sqrt(float64(na) * float64(nb)))
	if denom == 0 {
		return 0
	}
	return dot / denom
}

func hostSimdL2F32(aPtr, bPtr, count int32) float32 {
	if count <= 0 {
		return 0
	}
	byteLen := int32(count) * 4
	a, ok := arenaSlice(aPtr, byteLen)
	if !ok {
		return float32(math.NaN())
	}
	b, ok := arenaSlice(bPtr, byteLen)
	if !ok {
		return float32(math.NaN())
	}
	var sum float32
	for i := 0; i+4 <= len(a); i += 4 {
		d := math.Float32frombits(binary.LittleEndian.Uint32(a[i:i+4])) -
			math.Float32frombits(binary.LittleEndian.Uint32(b[i:i+4]))
		sum += d * d
	}
	return sum
}

func hostCapCall(namePtr, nameLen, reqPtr, reqLen, respPtr, respCap int32) int32 {
	nameBuf, ok := arenaSlice(namePtr, nameLen)
	if !ok {
		return ErrCodeInvalidArg
	}
	reqBuf, ok := arenaSlice(reqPtr, reqLen)
	if !ok {
		return ErrCodeInvalidArg
	}
	respBuf, ok := arenaSlice(respPtr, respCap)
	if !ok {
		return ErrCodeInvalidArg
	}
	fn, found := testHostCaps[string(nameBuf)]
	if !found {
		writeErrPayload(respBuf, "unknown host capability")
		return ErrCodeInvalidArg
	}
	n, err := fn(reqBuf, respBuf)
	if err != nil {
		if ge, ok := err.(*Error); ok && ge.Code == ErrCodeOutputTooSmall {
			return ErrCodeOutputTooSmall
		}
		writeErrPayload(respBuf, err.Error())
		return ErrCodeFault
	}
	if n < 0 || n > len(respBuf) {
		writeErrPayload(respBuf, "host capability returned invalid length")
		return ErrCodeFault
	}
	return int32(n)
}
