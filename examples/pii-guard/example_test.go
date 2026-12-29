package main

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	wasmext "github.com/thesyncim/vibedb-wasm"
)

func loadPIIGuard(t testing.TB) *wasmext.Extension {
	t.Helper()
	ctx := context.Background()
	ext, err := wasmext.LoadExtension(ctx, piiGuardWASM, wasmext.Config{
		DisableWASI:     true,
		DisableHostSIMD: true,
	}, wasmext.PoolConfig{MaxInstances: 4, Prewarm: 2})
	if err != nil {
		t.Fatalf("LoadExtension(pii_guard.wasm): %v", err)
	}
	t.Cleanup(func() { _ = ext.Close(ctx) })
	return ext
}

func TestPIIGuardManifestAndOps(t *testing.T) {
	ctx := context.Background()
	ext := loadPIIGuard(t)

	if ext.Info().Name != "pii-guard" || len(ext.Ops()) != 5 {
		t.Fatalf("unexpected manifest: info=%+v ops=%d", ext.Info(), len(ext.Ops()))
	}

	redactOp, ok := ext.Op("redact_pii")
	if !ok {
		t.Fatal("missing redact_pii op")
	}
	domOp, ok := ext.Op("extract_domain")
	if !ok {
		t.Fatal("missing extract_domain op")
	}
	luhnOp, ok := ext.Op("luhn_valid")
	if !ok {
		t.Fatal("missing luhn_valid op")
	}
	modeOp, ok := ext.Op("redact_pii_mode")
	if !ok {
		t.Fatal("missing redact_pii_mode op")
	}
	tokOp, ok := ext.Op("extract_pii_tokens")
	if !ok {
		t.Fatal("missing extract_pii_tokens op")
	}

	// 1. Redact PII cases (including UTF-8 and multiple tokens).
	cases := []struct{ in, want string }{
		{"", ""},
		{"Order shipped cleanly.", "Order shipped cleanly."},
		{"Contact john.doe@acme.com.", "Contact j***@acme.com."},
		{"Visa 4532-0151-1283-0366 charged", "Visa ****-****-****-0366 charged"},
		{"Order 4532-0151-1283-0367 failed", "Order 4532-0151-1283-0367 failed"},
		{"SSN: 123-45-6789", "SSN: ***-**-6789"},
		{"Authorization: Bearer eyJhbGciOiJIUzI1NiJ9.payload.sig", "Authorization: Bearer [REDACTED]"},
		{"key=sk_live_51Nx9AbCdEfGh", "key=sk_[REDACTED]"},
		{"café résumé 日本語 🔒 john@acme.com 4532-0151-1283-0366", "café résumé 日本語 🔒 j***@acme.com ****-****-****-0366"},
	}
	for _, tc := range cases {
		got, err := redactOp.Call(ctx, wasmext.TextVal(tc.in))
		if err != nil {
			t.Fatalf("redact_pii(%q): %v", tc.in, err)
		}
		if got.Text() != tc.want {
			t.Fatalf("redact_pii(%q)\n got: %q\nwant: %q", tc.in, got.Text(), tc.want)
		}
	}

	// 2. Domain extraction.
	if got, err := domOp.Call(ctx, wasmext.TextVal("Alice <alice@Payments.Example.ORG>")); err != nil || got.Text() != "payments.example.org" {
		t.Fatalf("extract_domain = %q (err=%v)", got.Text(), err)
	}

	// 3. Real BOOLEAN return for luhn_valid (no '1'/'0' TEXT hack!).
	var inData []byte
	inOff := []uint32{0}
	for _, s := range []string{"4532-0151-1283-0366", "4532-0151-1283-0367", "3782 822463 10005", "no card"} {
		inData = append(inData, s...)
		inOff = append(inOff, uint32(len(inData)))
	}
	gotBool := make([]bool, 4)
	if err := luhnOp.EvalBytesToBool(ctx, inData, inOff, gotBool); err != nil {
		t.Fatalf("EvalBytesToBool: %v", err)
	}
	wantBool := []bool{true, false, true, false}
	for i := range wantBool {
		if gotBool[i] != wantBool[i] {
			t.Fatalf("luhn_valid[%d] = %v, want %v", i, gotBool[i], wantBool[i])
		}
	}

	// 4. Multi-arg broadcast mode + structured UTF-8 error message.
	var modeIn, modeOut wasmext.Batch
	s1, s2 := "email john@acme.com card 4532-0151-1283-0366", "clean text"
	modeIn.AddText([]byte(s1+s2), []uint32{0, uint32(len(s1)), uint32(len(s1) + len(s2))})
	modeIn.AddConstText("audit")
	if err := modeOp.EvalBatch(ctx, &modeIn, &modeOut); err != nil {
		t.Fatalf("redact_pii_mode audit: %v", err)
	}
	if modeOut.RowValue(0, 0).Text() != "pii_count=2" || modeOut.RowValue(0, 1).Text() != "pii_count=0" {
		t.Fatalf("audit got (%q, %q)", modeOut.RowValue(0, 0).Text(), modeOut.RowValue(0, 1).Text())
	}
	if _, err := modeOp.Call(ctx, wasmext.TextVal(s1), wasmext.TextVal("bogus")); err == nil || !strings.Contains(err.Error(), "unknown redact mode") {
		t.Fatalf("expected structured guest error for bogus mode, got %v", err)
	}

	// 5. Table-valued function extract_pii_tokens with RowMap.
	var tvfIn, tvfOut wasmext.Batch
	row0 := "a@b.com and 123-45-6789"
	row1 := "sk_live_abcd1234"
	tvfIn.AddText([]byte(row0+row1), []uint32{0, uint32(len(row0)), uint32(len(row0) + len(row1))})
	if err := tokOp.EvalBatch(ctx, &tvfIn, &tvfOut); err != nil {
		t.Fatalf("extract_pii_tokens: %v", err)
	}
	if tvfOut.RowCount != 3 || len(tvfOut.RowMap) != 3 {
		t.Fatalf("tvf rows=%d rowMap=%v", tvfOut.RowCount, tvfOut.RowMap)
	}
	if tvfOut.RowValue(0, 0).Text() != "email" || tvfOut.RowMap[0] != 0 ||
		tvfOut.RowValue(0, 1).Text() != "ssn" || tvfOut.RowMap[1] != 0 ||
		tvfOut.RowValue(0, 2).Text() != "secret" || tvfOut.RowMap[2] != 1 {
		t.Fatalf("unexpected tvf tokens: row0=(%s,%d) row1=(%s,%d) row2=(%s,%d)",
			tvfOut.RowValue(0, 0).Text(), tvfOut.RowMap[0],
			tvfOut.RowValue(0, 1).Text(), tvfOut.RowMap[1],
			tvfOut.RowValue(0, 2).Text(), tvfOut.RowMap[2])
	}

	// 6. Memory ceiling enforced.
	if _, err := wasmext.Compile(ctx, piiGuardWASM, wasmext.Config{DisableWASI: true, MaxMemoryPages: 1}); !errors.Is(err, wasmext.ErrMemoryLimitExceeded) {
		t.Fatalf("expected ErrMemoryLimitExceeded, got %v", err)
	}
}

func TestPIIGuardSQLEndToEnd(t *testing.T) {
	db, err := sql.Open("vibedb", filepath.Join(t.TempDir(), "tickets.db"))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer db.Close()

	if err := registerPIIGuardFunctions(db); err != nil {
		t.Fatalf("register: %v", err)
	}
	if err := seedTickets(db); err != nil {
		t.Fatalf("seed: %v", err)
	}
	var redacted string
	if err := db.QueryRow(`SELECT redact_pii(body) FROM support_tickets WHERE id = 1`).Scan(&redacted); err != nil {
		t.Fatalf("query: %v", err)
	}
	want := "Charge failed on Visa ****-****-****-0366; receipt sent to j***@acme.com."
	if redacted != want {
		t.Fatalf("SQL redact_pii = %q, want %q", redacted, want)
	}
}

func makeBenchInputs(n int) ([]byte, []uint32, []byte, []uint32) {
	var inData []byte
	inOff := make([]uint32, n+1)
	for i := 0; i < n; i++ {
		inOff[i] = uint32(len(inData))
		inData = append(inData, sampleTickets[i%len(sampleTickets)].body...)
	}
	inOff[n] = uint32(len(inData))
	dstData := make([]byte, len(inData)*2+256)
	dstOff := make([]uint32, n+1)
	return inData, inOff, dstData, dstOff
}

func BenchmarkRedactPIIExtensionBatch64(b *testing.B) {
	ext := loadPIIGuard(b)
	op, _ := ext.Op("redact_pii")
	inData, inOff, dstData, dstOff := makeBenchInputs(64)
	ctx := context.Background()
	b.ReportAllocs()
	b.SetBytes(int64(len(inData)))
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, _, err := op.EvalBytes(ctx, inData, inOff, dstData, dstOff); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkLuhnValidExtensionBatch64(b *testing.B) {
	ext := loadPIIGuard(b)
	op, _ := ext.Op("luhn_valid")
	inData, inOff, _, _ := makeBenchInputs(64)
	dst := make([]bool, 64)
	ctx := context.Background()
	b.ReportAllocs()
	b.SetBytes(int64(len(inData)))
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if err := op.EvalBytesToBool(ctx, inData, inOff, dst); err != nil {
			b.Fatal(err)
		}
	}
}
