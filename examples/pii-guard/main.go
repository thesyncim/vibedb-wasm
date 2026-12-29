package main

import (
	"context"
	"database/sql"
	_ "embed"
	"fmt"
	"log"
	"os"
	"path/filepath"

	wasmext "github.com/thesyncim/vibedb-wasm"
	"github.com/thesyncim/vibedb-wasm/vibedbdriver"
)

//go:embed wasm/pii_guard.wasm
var piiGuardWASM []byte

type ticketRow struct {
	id      int64
	contact string
	body    string
}

var sampleTickets = []ticketRow{
	{
		id:      1,
		contact: "John.Doe@ACME.COM",
		body:    "Charge failed on Visa 4532-0151-1283-0366; receipt sent to john.doe@acme.com.",
	},
	{
		id:      2,
		contact: "Alice <alice.smith@Payments.Example.org>",
		body:    "Order 9999-8888-7777-6666 declined. Escalate with SSN 123-45-6789.",
	},
	{
		id:      3,
		contact: "ops@cloud-ops.io",
		body:    "Auth header: Bearer eyJhbGciOiJIUzI1NiJ9.payload.sig and key sk_live_51Nx9AbCdEfGhIjKlMn.",
	},
	{
		id:      4,
		contact: "support@fintech.dev",
		body:    "Amex 3782 822463 10005 and Mastercard 5425 2334 3010 9903 both flagged for review.",
	},
	{
		id:      5,
		contact: "no-email-provided",
		body:    "Invoice #4532-0151-1283-0367 shipped cleanly — café résumé.",
	},
}

func registerPIIGuardFunctions(db *sql.DB) error {
	return vibedbdriver.RegisterExtension(db, piiGuardWASM)
}

func seedTickets(db *sql.DB) error {
	if _, err := db.Exec(`CREATE TABLE support_tickets (id INTEGER PRIMARY KEY, contact TEXT, body TEXT)`); err != nil {
		return fmt.Errorf("create table: %w", err)
	}
	for _, row := range sampleTickets {
		if _, err := db.Exec(`INSERT INTO support_tickets (id, contact, body) VALUES (?, ?, ?)`,
			row.id, row.contact, row.body); err != nil {
			return fmt.Errorf("insert ticket %d: %w", row.id, err)
		}
	}
	return nil
}

func main() {
	ctx := context.Background()
	ext, err := wasmext.LoadExtension(ctx, piiGuardWASM, wasmext.Config{DisableWASI: true}, wasmext.PoolConfig{MaxInstances: 4, Prewarm: 2})
	if err != nil {
		log.Fatalf("load extension: %v", err)
	}
	defer ext.Close(ctx)

	info := ext.Info()
	fmt.Printf("Loaded SINGLE module pii_guard.wasm (%d B): %s v%s\n", len(piiGuardWASM), info.Name, info.Version)
	for _, op := range ext.Ops() {
		fmt.Printf("  - %-20s [%s] %s\n", op.Name(), op.Kind(), op.Info().Doc)
	}
	fmt.Println()

	// Run all 5 ops directly via the zero-unsafe Extension ABI v1 interface.
	luhnOp, _ := ext.Op("luhn_valid")
	domOp, _ := ext.Op("extract_domain")
	modeOp, _ := ext.Op("redact_pii_mode")
	tokOp, _ := ext.Op("extract_pii_tokens")

	fmt.Println("=== Extension ABI v1: Multi-Op Inspection ===")
	for _, row := range sampleTickets {
		dom, err := domOp.Call(ctx, wasmext.TextVal(row.contact))
		if err != nil {
			log.Fatalf("extract_domain: %v", err)
		}
		hasCard, err := luhnOp.Call(ctx, wasmext.TextVal(row.body))
		if err != nil {
			log.Fatalf("luhn_valid: %v", err)
		}
		audit, err := modeOp.Call(ctx, wasmext.TextVal(row.body), wasmext.TextVal("audit"))
		if err != nil {
			log.Fatalf("redact_pii_mode: %v", err)
		}
		fmt.Printf("[#%d] domain=%-20s luhn=%-5v %s\n", row.id, dom.Text(), hasCard.Bool, audit.Text())

		var in, out wasmext.Batch
		in.AddText([]byte(row.body), []uint32{0, uint32(len(row.body))})
		if err := tokOp.EvalBatch(ctx, &in, &out); err != nil {
			log.Fatalf("extract_pii_tokens: %v", err)
		}
		for r := 0; r < out.RowCount; r++ {
			fmt.Printf("      token kind=%-6s masked=%-18s offset=%d\n",
				out.RowValue(0, r).Text(), out.RowValue(1, r).Text(), out.RowValue(2, r).I64)
		}
	}

	// Also demonstrate classic VibeDB SQL execution from the exact same .wasm binary.
	tmpDir, err := os.MkdirTemp("", "vibedb-pii-guard-*")
	if err != nil {
		log.Fatalf("temp dir: %v", err)
	}
	defer os.RemoveAll(tmpDir)

	db, err := sql.Open("vibedb", filepath.Join(tmpDir, "tickets.db"))
	if err != nil {
		log.Fatalf("open db: %v", err)
	}
	defer db.Close()

	if err := registerPIIGuardFunctions(db); err != nil {
		log.Fatalf("register functions: %v", err)
	}
	if err := seedTickets(db); err != nil {
		log.Fatalf("seed tickets: %v", err)
	}

	fmt.Println("\n=== VibeDB SQL (single pii_guard.wasm): extract_domain, luhn_valid, redact_pii ===")
	rows, err := db.Query(`SELECT id, extract_domain(contact), luhn_valid(body), redact_pii(body) FROM support_tickets ORDER BY id`)
	if err != nil {
		log.Fatalf("query redacted: %v", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var domain string
		var validCard bool
		var after string
		if err := rows.Scan(&id, &domain, &validCard, &after); err != nil {
			log.Fatalf("scan redacted: %v", err)
		}
		fmt.Printf("[#%d] domain=%-20s luhn=%-5v %s\n", id, domain, validCard, after)
	}
}
