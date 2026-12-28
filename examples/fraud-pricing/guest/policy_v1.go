//go:build !v2

package main

// Policy v1: standard merchant risk & interchange schedule.
const (
	policyBaseBps               int64 = 150
	policyLogTierBps            int64 = 95
	policyVelocityOnlyBps       int64 = 120
	policyVelocityFree          int64 = 3
	policyVelocityStepBps       int64 = 320
	policyVelocitySpikeAt       int64 = 12
	policyVelocitySpikeBonusBps int64 = 1400
	policyHighAmountCents       int64 = 50_000  // $500
	policyVeryHighAmountCents   int64 = 250_000 // $2,500
	policyHighAmountVel         int64 = 4
	policyHighAmountVelBps      int64 = 450
	policyVeryHighBonusBps      int64 = 1200

	policyFixedFeeCents int64 = 30     // $0.30
	policyTier1Bps      int64 = 290    // 2.90% up to $100
	policyTier2Bps      int64 = 220    // 2.20% for $100..$1,000
	policyTier3Bps      int64 = 150    // 1.50% above $1,000
	policyMaxFeeCents   int64 = 25_000 // $250 cap

	policyRefMeanDollars   float64 = 240.0
	policyRefStddevDollars float64 = 180.0
	policyMaxZScore        float64 = 10.0
)
