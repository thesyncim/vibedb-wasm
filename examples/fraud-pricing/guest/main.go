package main

import (
	"math"
	"math/bits"
	"unsafe"
)

// Static 64 KiB linear-memory scratch buffer (1 WASM page) reused across all
// columnar batch invocations with zero guest heap allocation.
var scratch [64 * 1024]byte

//export vibedb_scratch_ptr
func vibedb_scratch_ptr() uint32 {
	return uint32(uintptr(unsafe.Pointer(&scratch[0])))
}

//export vibedb_scratch_cap
func vibedb_scratch_cap() uint32 {
	return uint32(len(scratch))
}

func clampI64(v, lo, hi int64) int64 {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

func clampF64(v, lo, hi float64) float64 {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

func validRange(ptr, byteLen uint32) bool {
	base := vibedb_scratch_ptr()
	end := uint64(base) + uint64(len(scratch))
	p := uint64(ptr)
	return p >= uint64(base) && p+uint64(byteLen) <= end
}

//export risk_score_bps
func risk_score_bps(amountCents, velocity24h int64) int64 {
	if amountCents <= 0 {
		// Refunds/zero amounts carry only velocity signal (never amount risk).
		v := clampI64(velocity24h, 0, 500)
		return clampI64(v*policyVelocityOnlyBps, 0, 10000)
	}

	// Integer log2 tier on amount cents (overflow-safe, deterministic across CPUs).
	logTier := int64(bits.Len64(uint64(amountCents)))
	score := policyBaseBps + logTier*policyLogTierBps

	vel := clampI64(velocity24h, 0, 500)
	if vel > policyVelocityFree {
		excess := vel - policyVelocityFree
		score += excess * policyVelocityStepBps
		if vel >= policyVelocitySpikeAt {
			score += policyVelocitySpikeBonusBps
		}
	}

	// Compound risk when high-value tickets arrive in a burst.
	if amountCents >= policyHighAmountCents && vel >= policyHighAmountVel {
		extra := (vel - policyHighAmountVel + 1) * policyHighAmountVelBps
		if amountCents >= policyVeryHighAmountCents {
			extra += policyVeryHighBonusBps
		}
		score += extra
	}

	return clampI64(score, 0, 10000)
}

//export tiered_fee_cents
func tiered_fee_cents(amountCents int64) int64 {
	if amountCents <= 0 {
		return 0
	}

	const (
		tier1Limit int64 = 10_000  // first $100
		tier2Limit int64 = 100_000 // next $900 ($100..$1,000)
	)

	var fee int64 = policyFixedFeeCents

	t1 := amountCents
	if t1 > tier1Limit {
		t1 = tier1Limit
	}
	fee += (t1 * policyTier1Bps) / 10000

	if amountCents > tier1Limit {
		t2 := amountCents - tier1Limit
		if t2 > tier2Limit-tier1Limit {
			t2 = tier2Limit - tier1Limit
		}
		fee += (t2 * policyTier2Bps) / 10000
	}

	if amountCents > tier2Limit {
		// Overflow-safe tier3 calculation: cap before multiplying if huge.
		t3 := amountCents - tier2Limit
		maxT3 := (policyMaxFeeCents*10000)/policyTier3Bps + 1
		if t3 > maxT3 {
			return policyMaxFeeCents
		}
		fee += (t3 * policyTier3Bps) / 10000
	}

	return clampI64(fee, 0, policyMaxFeeCents)
}

//export ewma_anomaly_score
func ewma_anomaly_score(value, mean, stddev float64) float64 {
	if math.IsNaN(value) || math.IsNaN(mean) || math.IsNaN(stddev) ||
		math.IsInf(value, 0) || math.IsInf(mean, 0) || math.IsInf(stddev, 0) {
		return 0
	}
	if stddev <= 0 {
		return 0
	}
	z := (value - mean) / stddev
	return clampF64(z, -policyMaxZScore, policyMaxZScore)
}

//export vibedb_eval_i64_binary_batch
func vibedb_eval_i64_binary_batch(aPtr, bPtr, count, outPtr uint32) int32 {
	if count == 0 {
		return 0
	}
	byteLen := uint64(count) * 8
	if byteLen > uint64(len(scratch)) {
		return -1
	}
	bl := uint32(byteLen)
	if !validRange(aPtr, bl) || !validRange(bPtr, bl) || !validRange(outPtr, bl) {
		return -1
	}
	a := unsafe.Slice((*int64)(unsafe.Pointer(uintptr(aPtr))), count)
	b := unsafe.Slice((*int64)(unsafe.Pointer(uintptr(bPtr))), count)
	out := unsafe.Slice((*int64)(unsafe.Pointer(uintptr(outPtr))), count)
	for i := uint32(0); i < count; i++ {
		out[i] = risk_score_bps(a[i], b[i])
	}
	return int32(count)
}

//export vibedb_eval_i64_batch
func vibedb_eval_i64_batch(inPtr, count, outPtr uint32) int32 {
	if count == 0 {
		return 0
	}
	byteLen := uint64(count) * 8
	if byteLen > uint64(len(scratch)) {
		return -1
	}
	bl := uint32(byteLen)
	if !validRange(inPtr, bl) || !validRange(outPtr, bl) {
		return -1
	}
	in := unsafe.Slice((*int64)(unsafe.Pointer(uintptr(inPtr))), count)
	out := unsafe.Slice((*int64)(unsafe.Pointer(uintptr(outPtr))), count)
	for i := uint32(0); i < count; i++ {
		out[i] = tiered_fee_cents(in[i])
	}
	return int32(count)
}

//export vibedb_eval_f64_batch
func vibedb_eval_f64_batch(inPtr, count, outPtr uint32) int32 {
	if count == 0 {
		return 0
	}
	byteLen := uint64(count) * 8
	if byteLen > uint64(len(scratch)) {
		return -1
	}
	bl := uint32(byteLen)
	if !validRange(inPtr, bl) || !validRange(outPtr, bl) {
		return -1
	}
	in := unsafe.Slice((*float64)(unsafe.Pointer(uintptr(inPtr))), count)
	out := unsafe.Slice((*float64)(unsafe.Pointer(uintptr(outPtr))), count)
	for i := uint32(0); i < count; i++ {
		out[i] = ewma_anomaly_score(in[i], policyRefMeanDollars, policyRefStddevDollars)
	}
	return int32(count)
}

func main() {}
