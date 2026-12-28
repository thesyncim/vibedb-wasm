//go:build v2

package main

// Policy v2: tightened peak-traffic fraud controls & revised cap schedule.
// Swapped live into VibeDB via CREATE OR REPLACE FUNCTION with zero downtime.
const (
	policyBaseBps               int64 = 250
	policyLogTierBps            int64 = 125
	policyVelocityOnlyBps       int64 = 180
	policyVelocityFree          int64 = 2
	policyVelocityStepBps       int64 = 480
	policyVelocitySpikeAt       int64 = 8
	policyVelocitySpikeBonusBps int64 = 2200
	policyHighAmountCents       int64 = 25_000  // $250
	policyVeryHighAmountCents   int64 = 150_000 // $1,500
	policyHighAmountVel         int64 = 3
	policyHighAmountVelBps      int64 = 650
	policyVeryHighBonusBps      int64 = 1800

	policyFixedFeeCents int64 = 35     // $0.35
	policyTier1Bps      int64 = 310    // 3.10% up to $100
	policyTier2Bps      int64 = 245    // 2.45% for $100..$1,000
	policyTier3Bps      int64 = 175    // 1.75% above $1,000
	policyMaxFeeCents   int64 = 35_000 // $350 cap

	policyRefMeanDollars   float64 = 240.0
	policyRefStddevDollars float64 = 180.0
	policyMaxZScore        float64 = 10.0
)
