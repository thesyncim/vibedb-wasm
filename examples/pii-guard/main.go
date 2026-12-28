package main

import (
	"database/sql"
	_ "embed"
	"encoding/base64"
	"fmt"
	"log"
	"os"
	"path/filepath"

	_ "github.com/thesyncim/vibedb/sql/driver"
)

//go:embed wasm/redact_pii.wasm
var redactPIIWASM []byte

//go:embed wasm/extract_domain.wasm
var extractDomainWASM []byte

//go:embed wasm/luhn_valid.wasm
var luhnValidWASM []byte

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
	defs := []struct {
		name    string
		retType string
		wasm    []byte
	}{
		{name: "redact_pii", retType: "TEXT", wasm: redactPIIWASM},
		{name: "extract_domain", retType: "TEXT", wasm: extractDomainWASM},
		{name: "luhn_valid", retType: "TEXT", wasm: luhnValidWASM},
	}
	for _, d := range defs {
		b64 := base64.StdEncoding.EncodeToString(d.wasm)
		ddl := fmt.Sprintf(
			`CREATE OR REPLACE FUNCTION %s(s TEXT) RETURNS %s LANGUAGE wasm AS '%s' SYMBOL 'vibedb_eval_bytes_batch'`,
			d.name, d.retType, b64,
		)
		if _, err := db.Exec(ddl); err != nil {
			return fmt.Errorf("register %s: %w", d.name, err)
		}
	}
	return nil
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
	registerVibeDBWASM()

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

	fmt.Printf("Loaded WASM modules: redact_pii=%d B, extract_domain=%d B, luhn_valid=%d B\n\n",
		len(redactPIIWASM), len(extractDomainWASM), len(luhnValidWASM))

	fmt.Println("=== Redacted Support Tickets ===")
	rows, err := db.Query(`SELECT id, extract_domain(contact), body, redact_pii(body) FROM support_tickets ORDER BY id`)
	if err != nil {
		log.Fatalf("query redacted: %v", err)
	}
	for rows.Next() {
		var id int64
		var domain, before, after string
		if err := rows.Scan(&id, &domain, &before, &after); err != nil {
			rows.Close()
			log.Fatalf("scan redacted: %v", err)
		}
		if domain == "" {
			domain = "(none)"
		}
		fmt.Printf("[#%d] domain=%s\n  BEFORE: %s\n  AFTER:  %s\n", id, domain, before, after)
	}
	if err := rows.Err(); err != nil {
		log.Fatalf("rows redacted: %v", err)
	}
	rows.Close()

	fmt.Println("\n=== Tickets Containing Luhn-Valid Card Numbers ===")
	cardRows, err := db.Query(`SELECT id, extract_domain(contact), redact_pii(body) FROM support_tickets WHERE luhn_valid(body) = '1' ORDER BY id`)
	if err != nil {
		log.Fatalf("query cards: %v", err)
	}
	defer cardRows.Close()
	for cardRows.Next() {
		var id int64
		var domain, redacted string
		if err := cardRows.Scan(&id, &domain, &redacted); err != nil {
			log.Fatalf("scan cards: %v", err)
		}
		fmt.Printf("[#%d] domain=%s | %s\n", id, domain, redacted)
	}
	if err := cardRows.Err(); err != nil {
		log.Fatalf("rows cards: %v", err)
	}
}
