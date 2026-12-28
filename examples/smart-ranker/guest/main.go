package main

import (
	"math"
	"unsafe"
)

const (
	// scratchCapBytes reserves 64 KiB of 16-byte-aligned static linear memory
	// for zero-allocation VibeDB Columnar Batch ABI transfers.
	// It accommodates up to 8,192 float32 dims per vector pair or 4,096 float64
	// values per batch chunk.
	scratchCapBytes = 64 * 1024

	// errInvalidArg is the canonical VibeDB guest error code for invalid inputs.
	errInvalidArg int32 = -1

	// defaultHalfLifeDays is the recency decay half-life used by smart_rank and
	// the columnar vibedb_eval_f64_batch kernel.
	defaultHalfLifeDays = 30.0

	ln2 = math.Ln2

	weightSim       = 0.65
	weightRecency   = 0.25
	weightAuthority = 0.10
	maxAuthority    = 10.0
)

// Static scratch arena plus 16 bytes of alignment slack.
var scratchArena [scratchCapBytes + 16]byte
var scratchBase uint32

// Host SIMD intrinsics exported by github.com/thesyncim/vibedb-wasm ("vibedb").
// Executed on the host CPU (NEON / AVX2 via simd/archsimd) directly over WASM
// linear memory with zero copies and zero heap allocations.

//go:wasmimport vibedb vibedb_simd_dot_f32
func hostDotF32(aPtr, bPtr, count uint32) float32

//go:wasmimport vibedb vibedb_simd_cosine_f32
func hostCosineF32(aPtr, bPtr, count uint32) float32

//go:wasmimport vibedb vibedb_simd_l2_f32
func hostL2F32(aPtr, bPtr, count uint32) float32

func alignedScratchPtr() uint32 {
	if scratchBase != 0 {
		return scratchBase
	}
	base := uint32(uintptr(unsafe.Pointer(&scratchArena[0])))
	return (base + 15) &^ 15
}

//export vibedb_scratch_ptr
func vibedb_scratch_ptr() int32 {
	return int32(alignedScratchPtr())
}

//export vibedb_scratch_cap
func vibedb_scratch_cap() int32 {
	return scratchCapBytes
}

//export vibedb_set_scratch_base
func vibedb_set_scratch_base(base int32) {
	if base > 0 {
		scratchBase = uint32(base)
	}
}

func validF32Pair(aPtr, bPtr, count int32) bool {
	if count < 0 || aPtr < 0 || bPtr < 0 {
		return false
	}
	// Reject 32-bit byte-length overflow.
	if uint64(uint32(count))*4 > math.MaxUint32 {
		return false
	}
	return true
}

func isFinite32(v float32) bool {
	f := float64(v)
	return !math.IsNaN(f) && !math.IsInf(f, 0)
}

//export vibedb_eval_f32_dot
func vibedb_eval_f32_dot(aPtr, bPtr, count int32) float32 {
	if !validF32Pair(aPtr, bPtr, count) {
		return float32(math.NaN())
	}
	if count == 0 {
		return 0
	}
	return hostDotF32(uint32(aPtr), uint32(bPtr), uint32(count))
}

//export vibedb_eval_f32_cosine
func vibedb_eval_f32_cosine(aPtr, bPtr, count int32) float32 {
	if !validF32Pair(aPtr, bPtr, count) {
		return float32(math.NaN())
	}
	if count == 0 {
		return 0
	}
	sim := hostCosineF32(uint32(aPtr), uint32(bPtr), uint32(count))
	if !isFinite32(sim) {
		return 0
	}
	return sim
}

//export vibedb_eval_f32_l2
func vibedb_eval_f32_l2(aPtr, bPtr, count int32) float32 {
	if !validF32Pair(aPtr, bPtr, count) {
		return float32(math.NaN())
	}
	if count == 0 {
		return 0
	}
	return hostL2F32(uint32(aPtr), uint32(bPtr), uint32(count))
}

func recencyDecay(ageDays, halfLife float64) float64 {
	if math.IsNaN(ageDays) {
		return 0
	}
	if ageDays <= 0 {
		return 1
	}
	if math.IsInf(ageDays, 1) {
		return 0
	}
	if math.IsNaN(halfLife) || halfLife <= 0 {
		return 0
	}
	if math.IsInf(halfLife, 1) {
		return 1
	}
	return math.Exp(-ln2 * (ageDays / halfLife))
}

func clampSim(sim float64) float64 {
	if math.IsNaN(sim) {
		return 0
	}
	if sim > 1 {
		return 1
	}
	if sim < -1 {
		return -1
	}
	return sim
}

func normalizeAuthority(authority float64) float64 {
	if math.IsNaN(authority) || authority <= 0 {
		return 0
	}
	if math.IsInf(authority, 1) || authority > maxAuthority {
		authority = maxAuthority
	}
	return authority / (1.0 + authority)
}

func hybridScore(sim, ageDays, authority, halfLife float64) float64 {
	s := clampSim(sim)
	d := recencyDecay(ageDays, halfLife)
	a := normalizeAuthority(authority)
	return weightSim*s + weightRecency*d + weightAuthority*a
}

//export vibedb_eval_f64_batch
func vibedb_eval_f64_batch(inPtr, count, outPtr int32) int32 {
	if count < 0 || inPtr < 0 || outPtr < 0 {
		return errInvalidArg
	}
	if count == 0 {
		return 0
	}
	in := unsafe.Slice((*float64)(unsafe.Pointer(uintptr(uint32(inPtr)))), int(count))
	out := unsafe.Slice((*float64)(unsafe.Pointer(uintptr(uint32(outPtr)))), int(count))
	for i := 0; i < int(count); i++ {
		out[i] = recencyDecay(in[i], defaultHalfLifeDays)
	}
	return count
}

//export vibedb_eval_f32_batch
func vibedb_eval_f32_batch(inPtr, count, outPtr int32) int32 {
	if count < 0 || inPtr < 0 || outPtr < 0 {
		return errInvalidArg
	}
	if count == 0 {
		return 0
	}
	in := unsafe.Slice((*float32)(unsafe.Pointer(uintptr(uint32(inPtr)))), int(count))
	out := unsafe.Slice((*float32)(unsafe.Pointer(uintptr(uint32(outPtr)))), int(count))
	for i := 0; i < int(count); i++ {
		v := float64(in[i])
		if math.IsNaN(v) {
			out[i] = 0
			continue
		}
		if v > 1 {
			v = 1
		} else if v < -1 {
			v = -1
		}
		out[i] = float32(0.5 * (v + 1.0))
	}
	return count
}

//export smart_rank
func smart_rank(sim, ageDays, authority float64) float64 {
	return hybridScore(sim, ageDays, authority, defaultHalfLifeDays)
}

//export hybrid_boost
func hybrid_boost(sim, ageDays, authority, halfLife float64) float64 {
	return hybridScore(sim, ageDays, authority, halfLife)
}

//export recency_decay
func recency_decay(ageDays float64) float64 {
	return recencyDecay(ageDays, defaultHalfLifeDays)
}

func main() {}
