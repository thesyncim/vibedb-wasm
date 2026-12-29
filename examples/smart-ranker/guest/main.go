package main

import (
	"math"

	"github.com/thesyncim/vibedb-wasm/guest"
)

const (
	defaultHalfLifeDays = 30.0
	weightSim           = 0.65
	weightRecency       = 0.25
	weightAuthority     = 0.10
	maxAuthority        = 10.0
)

func init() {
	guest.Extension("smart-ranker", "2.0.0", "Host-SIMD vector similarity, recency decay, and hybrid ranking")

	guest.VecPairF32("cosine_sim", "Host-SIMD float32 cosine similarity", func(a, b guest.F32Vec) float32 {
		s := guest.SimdCosineF32(a, b)
		if math.IsNaN(float64(s)) || math.IsInf(float64(s), 0) {
			return 0
		}
		return s
	})
	guest.VecPairF32("dot_product", "Host-SIMD float32 dot product", guest.SimdDotF32)
	guest.VecPairF32("l2_sq", "Host-SIMD float32 squared L2 distance", guest.SimdL2F32)
	guest.F64("recency_decay", "Exponential recency decay with 30-day half-life", func(ageDays float64) float64 {
		return recencyDecay(ageDays, defaultHalfLifeDays)
	})
	guest.F32("normalize_sim", "Map cosine similarity [-1,1] to [0,1]", normalizeSim)
	guest.Func("hybrid_rank", guest.Signature{
		Doc: "Fuse host-SIMD cosine similarity, recency decay, and domain authority",
		Params: []guest.ParamSpec{
			{Name: "query_vec", Type: guest.ColVecF32},
			{Name: "doc_vec", Type: guest.ColVecF32},
			{Name: "age_days", Type: guest.ColF64},
			{Name: "authority", Type: guest.ColF64},
			{Name: "half_life_days", Type: guest.ColF64},
		},
		Result: guest.ParamSpec{Name: "score", Type: guest.ColF64},
	}, func(c *guest.Call) error {
		sim := float64(guest.SimdCosineF32(c.ArgVecF32(0), c.ArgVecF32(1)))
		c.ReturnF64(hybridScore(sim, c.ArgF64(2), c.ArgF64(3), c.ArgF64(4)))
		return nil
	})
}

func recencyDecay(ageDays, halfLife float64) float64 {
	if math.IsNaN(ageDays) {
		return 0
	}
	if ageDays <= 0 {
		return 1
	}
	if math.IsInf(ageDays, 1) || math.IsNaN(halfLife) || halfLife <= 0 {
		return 0
	}
	if math.IsInf(halfLife, 1) {
		return 1
	}
	return math.Exp(-math.Ln2 * (ageDays / halfLife))
}

func normalizeSim(v float32) float32 {
	f := float64(v)
	if math.IsNaN(f) {
		return 0
	}
	if f > 1 {
		f = 1
	} else if f < -1 {
		f = -1
	}
	return float32(0.5 * (f + 1.0))
}

func hybridScore(sim, ageDays, authority, halfLife float64) float64 {
	if math.IsNaN(sim) {
		sim = 0
	} else if sim > 1 {
		sim = 1
	} else if sim < -1 {
		sim = -1
	}
	if math.IsNaN(authority) || authority <= 0 {
		authority = 0
	} else if math.IsInf(authority, 1) || authority > maxAuthority {
		authority = maxAuthority
	}
	return weightSim*sim + weightRecency*recencyDecay(ageDays, halfLife) + weightAuthority*(authority/(1.0+authority))
}

// Optional zero-unsafe direct & classic VibeDB SQL exports.

//export smart_rank
func exportSmartRank(sim, ageDays, authority float64) float64 {
	return hybridScore(sim, ageDays, authority, defaultHalfLifeDays)
}

//export hybrid_boost
func exportHybridBoost(sim, ageDays, authority, halfLife float64) float64 {
	return hybridScore(sim, ageDays, authority, halfLife)
}

//export recency_decay
func exportRecencyDecay(ageDays float64) float64 {
	return recencyDecay(ageDays, defaultHalfLifeDays)
}

//export vibedb_eval_f32_dot
func exportEvalF32Dot(aPtr, bPtr, count int32) float32 {
	return guest.RunClassicF32Dot(aPtr, bPtr, count)
}

//export vibedb_eval_f32_cosine
func exportEvalF32Cosine(aPtr, bPtr, count int32) float32 {
	if count < 0 || aPtr < 0 || bPtr < 0 {
		return float32(math.NaN())
	}
	if count == 0 {
		return 0
	}
	s := guest.RunClassicF32Cosine(aPtr, bPtr, count)
	if math.IsNaN(float64(s)) || math.IsInf(float64(s), 0) {
		return 0
	}
	return s
}

//export vibedb_eval_f32_l2
func exportEvalF32L2(aPtr, bPtr, count int32) float32 {
	return guest.RunClassicF32L2(aPtr, bPtr, count)
}

//export vibedb_eval_f64_batch
func exportEvalF64Batch(inPtr, count, outPtr int32) int32 {
	return guest.RunClassicF64("recency_decay", inPtr, count, outPtr)
}

//export vibedb_eval_f32_batch
func exportEvalF32Batch(inPtr, count, outPtr int32) int32 {
	return guest.RunClassicF32("normalize_sim", inPtr, count, outPtr)
}

func main() {}
