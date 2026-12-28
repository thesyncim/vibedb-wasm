package main

import (
	"database/sql"
	_ "embed"
	"encoding/base64"
	"fmt"
	"log"
	"os"
	"path/filepath"

	_ "github.com/thesyncim/vibedb-wasm/vibedbdriver"
)

//go:embed fraud_pricing_v1.wasm
var policyV1WASM []byte

//go:embed fraud_pricing_v2.wasm
var policyV2WASM []byte

type payment struct {
	id          int
	merchant    string
	amountCents int64
	velocity24h int64
	histMean    float64
	histStddev  float64
}

type scoredRow struct {
	id          int
	merchant    string
	amountCents int64
	velocity24h int64
	riskBps     int64
	decision    string
	feeCents    int64
	zScore      float64
}

type summary struct {
	totalTx    int64
	totalFee   int64
	avgRiskBps float64
	approved   int64
	reviewed   int64
	blocked    int64
}

var samplePayments = []payment{
	{1, "Blue Bottle Coffee", 475, 1, 8.50, 4.00},
	{2, "StreamBox Monthly", 1999, 1, 19.99, 0.00}, // stddev=0 edge case
	{3, "FreshMart Grocery", 8450, 2, 72.00, 25.00},
	{4, "Harbor Hotel", 32000, 3, 210.00, 90.00},
	{5, "SkyJet Airlines", 68000, 4, 420.00, 150.00},
	{6, "Apex Electronics", 125000, 3, 350.00, 220.00},
	{7, "CloudCompute SaaS", 180000, 5, 600.00, 300.00},
	{8, "RapidGift Cards", 1200, 14, 25.00, 15.00},
	{9, "CryptoRamp EU", 320000, 6, 400.00, 350.00},
	{10, "Refund: FreshMart", -4500, 1, 0.00, 10.00},  // negative refund edge case
	{11, "ZeroAuth Check", 0, 2, 0.00, 5.00},          // zero amount edge case
	{12, "Enterprise Annual", 5000000, 1, 5000.0, 0.}, // fee cap + huge ticket
}

func registerPolicy(db *sql.DB, wasmBytes []byte, replace bool) error {
	verb := "CREATE"
	if replace {
		verb = "CREATE OR REPLACE"
	}
	b64 := base64.StdEncoding.EncodeToString(wasmBytes)
	ddls := []string{
		fmt.Sprintf(`%s FUNCTION risk_score_bps(amount_cents BIGINT, velocity_24h BIGINT) RETURNS BIGINT LANGUAGE wasm AS '%s' SYMBOL 'vibedb_eval_i64_binary_batch'`, verb, b64),
		fmt.Sprintf(`%s FUNCTION tiered_fee_cents(amount_cents BIGINT) RETURNS BIGINT LANGUAGE wasm AS '%s' SYMBOL 'vibedb_eval_i64_batch'`, verb, b64),
		fmt.Sprintf(`%s FUNCTION ewma_anomaly_score(val DOUBLE, mean DOUBLE, stddev DOUBLE) RETURNS DOUBLE LANGUAGE wasm AS '%s'`, verb, b64),
		fmt.Sprintf(`%s FUNCTION amount_anomaly_z(amount_dollars DOUBLE) RETURNS DOUBLE LANGUAGE wasm AS '%s' SYMBOL 'vibedb_eval_f64_batch'`, verb, b64),
	}
	for _, ddl := range ddls {
		if _, err := db.Exec(ddl); err != nil {
			return err
		}
	}
	return nil
}

func triageSQL() string {
	return `
SELECT
	id,
	merchant,
	amount_cents,
	velocity_24h,
	risk_score_bps(amount_cents, velocity_24h) AS risk_bps,
	CASE
		WHEN risk_score_bps(amount_cents, velocity_24h) >= 6500 THEN 'BLOCK'
		WHEN risk_score_bps(amount_cents, velocity_24h) >= 3000 THEN 'REVIEW'
		ELSE 'APPROVE'
	END AS decision,
	tiered_fee_cents(amount_cents) AS fee_cents,
	ewma_anomaly_score(amount_cents / 100.0, hist_mean, hist_stddev) AS z_score
FROM payments
ORDER BY id`
}

func evaluate(db *sql.DB) ([]scoredRow, summary, error) {
	rows, err := db.Query(triageSQL())
	if err != nil {
		return nil, summary{}, err
	}
	defer rows.Close()

	var out []scoredRow
	for rows.Next() {
		var r scoredRow
		if err := rows.Scan(&r.id, &r.merchant, &r.amountCents, &r.velocity24h, &r.riskBps, &r.decision, &r.feeCents, &r.zScore); err != nil {
			return nil, summary{}, err
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, summary{}, err
	}

	var s summary
	if err := db.QueryRow(`
		SELECT
			COUNT(*),
			SUM(tiered_fee_cents(amount_cents)),
			AVG(risk_score_bps(amount_cents, velocity_24h)),
			SUM(CASE WHEN risk_score_bps(amount_cents, velocity_24h) < 3000 THEN 1 ELSE 0 END),
			SUM(CASE WHEN risk_score_bps(amount_cents, velocity_24h) >= 3000 AND risk_score_bps(amount_cents, velocity_24h) < 6500 THEN 1 ELSE 0 END),
			SUM(CASE WHEN risk_score_bps(amount_cents, velocity_24h) >= 6500 THEN 1 ELSE 0 END)
		FROM payments`).Scan(&s.totalTx, &s.totalFee, &s.avgRiskBps, &s.approved, &s.reviewed, &s.blocked); err != nil {
		return nil, summary{}, err
	}
	return out, s, nil
}

func seedPayments(db *sql.DB) error {
	if _, err := db.Exec(`
		CREATE TABLE payments (
			id INTEGER PRIMARY KEY,
			merchant TEXT,
			amount_cents BIGINT,
			velocity_24h BIGINT,
			hist_mean DOUBLE,
			hist_stddev DOUBLE
		)`); err != nil {
		return err
	}
	for _, p := range samplePayments {
		if _, err := db.Exec(
			`INSERT INTO payments (id, merchant, amount_cents, velocity_24h, hist_mean, hist_stddev) VALUES (?, ?, ?, ?, ?, ?)`,
			p.id, p.merchant, p.amountCents, p.velocity24h, p.histMean, p.histStddev,
		); err != nil {
			return err
		}
	}
	return nil
}

func fmtUSD(cents int64) string {
	sign := ""
	if cents < 0 {
		sign = "-"
		cents = -cents
	}
	return fmt.Sprintf("%s$%d.%02d", sign, cents/100, cents%100)
}

func main() {
	dir, err := os.MkdirTemp("", "vibedb-fraud-pricing-*")
	if err != nil {
		log.Fatal(err)
	}
	defer os.RemoveAll(dir)

	db, err := sql.Open("vibedb", filepath.Join(dir, "payments.db"))
	if err != nil {
		log.Fatal(err)
	}
	defer db.Close()

	if err := seedPayments(db); err != nil {
		log.Fatal(err)
	}
	if err := registerPolicy(db, policyV1WASM, false); err != nil {
		log.Fatal(err)
	}

	v1Rows, v1Sum, err := evaluate(db)
	if err != nil {
		log.Fatal(err)
	}

	fmt.Println("=== Policy v1 (standard) ===")
	fmt.Printf("%-3s %-20s %10s %4s %6s %-8s %8s %6s\n", "ID", "MERCHANT", "AMOUNT", "VEL", "RISK", "DECISION", "FEE", "Z")
	for _, r := range v1Rows {
		fmt.Printf("%-3d %-20s %10s %4d %6d %-8s %8s %6.2f\n",
			r.id, r.merchant, fmtUSD(r.amountCents), r.velocity24h, r.riskBps, r.decision, fmtUSD(r.feeCents), r.zScore)
	}
	fmt.Printf("Summary v1: tx=%d approve=%d review=%d block=%d avg_risk=%.1fbps total_fee=%s\n\n",
		v1Sum.totalTx, v1Sum.approved, v1Sum.reviewed, v1Sum.blocked, v1Sum.avgRiskBps, fmtUSD(v1Sum.totalFee))

	// Zero-downtime live hot-swap to policy v2 via CREATE OR REPLACE FUNCTION.
	if err := registerPolicy(db, policyV2WASM, true); err != nil {
		log.Fatal(err)
	}

	v2Rows, v2Sum, err := evaluate(db)
	if err != nil {
		log.Fatal(err)
	}

	fmt.Println("=== Hot-swap delta: Policy v1 -> v2 (CREATE OR REPLACE FUNCTION) ===")
	fmt.Printf("%-3s %-20s %14s %-18s %14s\n", "ID", "MERCHANT", "RISK (v1->v2)", "DECISION", "FEE (v1->v2)")
	changedDecisions := 0
	for i := range v1Rows {
		a, b := v1Rows[i], v2Rows[i]
		dec := a.decision
		if a.decision != b.decision {
			dec = fmt.Sprintf("%s -> %s", a.decision, b.decision)
			changedDecisions++
		}
		if a.riskBps != b.riskBps || a.feeCents != b.feeCents || a.decision != b.decision {
			fmt.Printf("%-3d %-20s %6d -> %-5d %-18s %6s -> %-6s\n",
				a.id, a.merchant, a.riskBps, b.riskBps, dec, fmtUSD(a.feeCents), fmtUSD(b.feeCents))
		}
	}
	fmt.Printf("Summary v2: tx=%d approve=%d review=%d block=%d avg_risk=%.1fbps total_fee=%s\n",
		v2Sum.totalTx, v2Sum.approved, v2Sum.reviewed, v2Sum.blocked, v2Sum.avgRiskBps, fmtUSD(v2Sum.totalFee))
	fmt.Printf("Delta: decision_changes=%d fee_delta=%s\n", changedDecisions, fmtUSD(v2Sum.totalFee-v1Sum.totalFee))
}
