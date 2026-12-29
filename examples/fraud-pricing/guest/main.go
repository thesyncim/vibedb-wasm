package main

import (
	"encoding/binary"
	"math"
	"math/bits"

	"github.com/thesyncim/vibedb-wasm/guest"
)

func init() {
	guest.Extension("fraud-pricing", "2.0.0", "Real-time payment risk scoring, tiered fees, anomaly Z-score, and weighted risk aggregate")

	guest.I64Binary("risk_score_bps", "Compute payment risk score in basis points [0..10000]", riskScoreBps)
	guest.I64("tiered_fee_cents", "Compute tiered interchange fee in cents", tieredFeeCents)
	guest.F64("amount_anomaly_z", "Compute Z-score vs reference merchant mean/stddev", func(amountDollars float64) float64 {
		return ewmaAnomalyScore(amountDollars, policyRefMeanDollars, policyRefStddevDollars)
	})
	guest.Func("ewma_anomaly_score", guest.Signature{
		Doc: "Compute clamped Z-score (value - mean) / stddev",
		Params: []guest.ParamSpec{
			{Name: "value", Type: guest.ColF64},
			{Name: "mean", Type: guest.ColF64},
			{Name: "stddev", Type: guest.ColF64},
		},
		Result: guest.ParamSpec{Name: "z_score", Type: guest.ColF64},
	}, func(c *guest.Call) error {
		c.ReturnF64(ewmaAnomalyScore(c.ArgF64(0), c.ArgF64(1), c.ArgF64(2)))
		return nil
	})
	guest.Aggregate("weighted_risk_avg", guest.AggSignature{
		Doc: "Amount-weighted average risk score across shards (bps)",
		Params: []guest.ParamSpec{
			{Name: "risk_bps", Type: guest.ColI64},
			{Name: "amount_cents", Type: guest.ColI64},
		},
		Result:     guest.ParamSpec{Name: "weighted_bps", Type: guest.ColF64},
		StateBytes: 16, // [0:8] weightedSum uint64, [8:16] totalWeight uint64
	}, guest.AggHandlers{
		Init: func(s []byte) {
			binary.LittleEndian.PutUint64(s[0:8], 0)
			binary.LittleEndian.PutUint64(s[8:16], 0)
		},
		Step: func(s []byte, r *guest.Row) error {
			risk := r.ArgI64(0)
			amt := r.ArgI64(1)
			if amt <= 0 {
				return nil
			}
			wSum := binary.LittleEndian.Uint64(s[0:8])
			wTot := binary.LittleEndian.Uint64(s[8:16])
			binary.LittleEndian.PutUint64(s[0:8], wSum+uint64(risk)*uint64(amt))
			binary.LittleEndian.PutUint64(s[8:16], wTot+uint64(amt))
			return nil
		},
		Merge: func(dst, src []byte) error {
			wSum := binary.LittleEndian.Uint64(dst[0:8]) + binary.LittleEndian.Uint64(src[0:8])
			wTot := binary.LittleEndian.Uint64(dst[8:16]) + binary.LittleEndian.Uint64(src[8:16])
			binary.LittleEndian.PutUint64(dst[0:8], wSum)
			binary.LittleEndian.PutUint64(dst[8:16], wTot)
			return nil
		},
		Finalize: func(s []byte, out *guest.Call) error {
			wSum := binary.LittleEndian.Uint64(s[0:8])
			wTot := binary.LittleEndian.Uint64(s[8:16])
			if wTot == 0 {
				out.ReturnF64(0)
				return nil
			}
			out.ReturnF64(float64(wSum) / float64(wTot))
			return nil
		},
	})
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

func riskScoreBps(amountCents, velocity24h int64) int64 {
	if amountCents <= 0 {
		v := clampI64(velocity24h, 0, 500)
		return clampI64(v*policyVelocityOnlyBps, 0, 10000)
	}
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
	if amountCents >= policyHighAmountCents && vel >= policyHighAmountVel {
		extra := (vel - policyHighAmountVel + 1) * policyHighAmountVelBps
		if amountCents >= policyVeryHighAmountCents {
			extra += policyVeryHighBonusBps
		}
		score += extra
	}
	return clampI64(score, 0, 10000)
}

func tieredFeeCents(amountCents int64) int64 {
	if amountCents <= 0 {
		return 0
	}
	const (
		tier1Limit int64 = 10_000
		tier2Limit int64 = 100_000
	)
	fee := policyFixedFeeCents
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
		t3 := amountCents - tier2Limit
		maxT3 := (policyMaxFeeCents*10000)/policyTier3Bps + 1
		if t3 > maxT3 {
			return policyMaxFeeCents
		}
		fee += (t3 * policyTier3Bps) / 10000
	}
	return clampI64(fee, 0, policyMaxFeeCents)
}

func ewmaAnomalyScore(value, mean, stddev float64) float64 {
	if math.IsNaN(value) || math.IsNaN(mean) || math.IsNaN(stddev) ||
		math.IsInf(value, 0) || math.IsInf(mean, 0) || math.IsInf(stddev, 0) || stddev <= 0 {
		return 0
	}
	return clampF64((value-mean)/stddev, -policyMaxZScore, policyMaxZScore)
}

// Optional zero-unsafe direct & classic VibeDB SQL exports.

//export risk_score_bps
func exportRiskScoreBps(amountCents, velocity24h int64) int64 {
	return riskScoreBps(amountCents, velocity24h)
}

//export tiered_fee_cents
func exportTieredFeeCents(amountCents int64) int64 {
	return tieredFeeCents(amountCents)
}

//export ewma_anomaly_score
func exportEWMAAnomalyScore(value, mean, stddev float64) float64 {
	return ewmaAnomalyScore(value, mean, stddev)
}

//export vibedb_eval_i64_binary_batch
func exportEvalI64BinaryBatch(aPtr, bPtr, count, outPtr int32) int32 {
	return guest.RunClassicI64Binary("risk_score_bps", aPtr, bPtr, count, outPtr)
}

//export vibedb_eval_i64_batch
func exportEvalI64Batch(inPtr, count, outPtr int32) int32 {
	return guest.RunClassicI64("tiered_fee_cents", inPtr, count, outPtr)
}

//export vibedb_eval_f64_batch
func exportEvalF64Batch(inPtr, count, outPtr int32) int32 {
	return guest.RunClassicF64("amount_anomaly_z", inPtr, count, outPtr)
}

func main() {}
