package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/binary"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	wasmext "github.com/thesyncim/vibedb-wasm"
)

func compileTestBatch(t testing.TB, wasm []byte, cfg wasmext.Config) (*wasmext.Module, *wasmext.BatchRunner) {
	t.Helper()
	ctx := context.Background()
	mod, err := wasmext.Compile(ctx, wasm, cfg)
	if err != nil {
		t.Fatalf("compile wasm: %v", err)
	}
	runner, err := wasmext.NewBatchRunner(ctx, mod, wasmext.PoolConfig{MaxInstances: 4, Prewarm: 2})
	if err != nil {
		_ = mod.Close(ctx)
		t.Fatalf("new batch runner: %v", err)
	}
	t.Cleanup(func() {
		runner.Close()
		_ = mod.Close(ctx)
	})
	return mod, runner
}

func evalBatchStrings(t testing.TB, runner *wasmext.BatchRunner, inputs []string) []string {
	t.Helper()
	var inData []byte
	inOffsets := make([]uint32, len(inputs)+1)
	for i, s := range inputs {
		inOffsets[i] = uint32(len(inData))
		inData = append(inData, s...)
	}
	inOffsets[len(inputs)] = uint32(len(inData))

	dstData := make([]byte, max(len(inData)*2+256, 1024))
	dstOffsets := make([]uint32, len(inputs)+1)
	outData, outOffs, err := runner.EvalBytesBatch(context.Background(), inData, inOffsets, dstData, dstOffsets)
	if err != nil {
		t.Fatalf("EvalBytesBatch: %v", err)
	}
	if len(outOffs) != len(inputs)+1 {
		t.Fatalf("outOffs len = %d, want %d", len(outOffs), len(inputs)+1)
	}
	out := make([]string, len(inputs))
	for i := range inputs {
		out[i] = string(outData[outOffs[i]:outOffs[i+1]])
	}
	return out
}

func evalOne(t *testing.T, runner *wasmext.BatchRunner, input string) string {
	t.Helper()
	return evalBatchStrings(t, runner, []string{input})[0]
}

func TestRedactPII(t *testing.T) {
	_, runner := compileTestBatch(t, redactPIIWASM, wasmext.Config{DisableWASI: true})

	cases := []struct {
		name string
		in   string
		want string
	}{
		{"empty", "", ""},
		{"clean text", "Order shipped via UPS ground yesterday.", "Order shipped via UPS ground yesterday."},
		{"email simple", "Contact john.doe@acme.com.", "Contact j***@acme.com."},
		{"email single char local", "a@b.co", "a***@b.co"},
		{"email plus tag uppercase", "Jane+billing@Sub.Example.COM", "J***@Sub.Example.COM"},
		{"email invalid no dot", "not an email foo@bar", "not an email foo@bar"},
		{"email invalid short tld", "foo@bar.c", "foo@bar.c"},
		{"email invalid digit tld", "foo@bar.12", "foo@bar.12"},
		{"email invalid leading dot", ".foo@bar.com", ".foo@bar.com"},
		{"email invalid trailing dot local", "foo.@bar.com", "foo.@bar.com"},
		{"email invalid empty label", "foo@bar..com", "foo@bar..com"},
		{"email invalid leading at", "@acme.com", "@acme.com"},
		{"visa dashed valid", "Visa 4532-0151-1283-0366 charged", "Visa ****-****-****-0366 charged"},
		{"visa spaced valid", "Card 4532 0151 1283 0366 ok", "Card **** **** **** 0366 ok"},
		{"visa plain valid", "4532015112830366", "************0366"},
		{"mastercard spaced valid", "MC 5425 2334 3010 9903", "MC **** **** **** 9903"},
		{"amex 15 digit plain", "378282246310005", "***********0005"},
		{"amex 15 digit spaced", "Amex 3782 822463 10005!", "Amex **** ****** *0005!"},
		{"diners 14 digit", "30569309025904", "**********5904"},
		{"discover 16 digit", "6011111111111117", "************1117"},
		{"13 digit valid luhn", "4000000000006", "*********0006"},
		{"19 digit valid luhn", "4532015112830366005", "***************6005"},
		{"20 digit rejected", "45320151128303660051", "45320151128303660051"},
		{"card invalid luhn untouched", "Order 4532-0151-1283-0367 failed", "Order 4532-0151-1283-0367 failed"},
		{"order id invalid luhn", "Ref 9999-8888-7777-6666", "Ref 9999-8888-7777-6666"},
		{"all zeros rejected", "0000-0000-0000-0000", "0000-0000-0000-0000"},
		{"prefix digits before valid card", "123 4532-0151-1283-0366", "123 ****-****-****-0366"},
		{"ssn simple", "SSN: 123-45-6789", "SSN: ***-**-6789"},
		{"ssn parens", "(123-45-6789)", "(***-**-6789)"},
		{"ssn too many digits", "123-45-67890", "123-45-67890"},
		{"ssn hyphen prefix", "01-123-45-6789", "01-123-45-6789"},
		{"ssn hyphen suffix", "123-45-6789-01", "123-45-6789-01"},
		{"ssn inside longer dashed id", "1234-567-89-0123", "1234-567-89-0123"},
		{"bearer jwt", "Authorization: Bearer eyJhbGciOiJIUzI1NiJ9.payload.sig", "Authorization: Bearer [REDACTED]"},
		{"bearer lowercase", "bearer tok_abc123==", "Bearer [REDACTED]"},
		{"bearer extra spaces", "Bearer   xyz-123", "Bearer [REDACTED]"},
		{"bearer word boundary", "FooBearer secret123", "FooBearer secret123"},
		{"bearer no token", "Bearer. nothing here", "Bearer. nothing here"},
		{"sk live key", "key=sk_live_51Nx9AbCdEfGh", "key=sk_[REDACTED]"},
		{"sk test key", "sk_test_1234", "sk_[REDACTED]"},
		{"sk word boundary", "risk_analysis_1234", "risk_analysis_1234"},
		{"sk too short", "sk_abc", "sk_abc"},
		{"bearer wrapping sk key", "Bearer sk_live_51Nx9", "Bearer [REDACTED]"},
		{"utf8 preservation", "café résumé 日本語 🔒 john@acme.com 4532-0151-1283-0366", "café résumé 日本語 🔒 j***@acme.com ****-****-****-0366"},
		{
			"multiple pii items",
			"From alice@acme.com: card 4532-0151-1283-0366, SSN 123-45-6789, Bearer jwt.abc.def, sk_live_99999",
			"From a***@acme.com: card ****-****-****-0366, SSN ***-**-6789, Bearer [REDACTED], sk_[REDACTED]",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := evalOne(t, runner, tc.in)
			if got != tc.want {
				t.Fatalf("redact_pii(%q)\n got: %q\nwant: %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestRedactPIILongInput(t *testing.T) {
	_, runner := compileTestBatch(t, redactPIIWASM, wasmext.Config{DisableWASI: true})

	prefix := strings.Repeat("log entry ok; ", 1000) // 14,000 bytes
	middle := "email=alice@example.org card=4532-0151-1283-0366 ssn=123-45-6789 key=sk_live_longsecret "
	suffix := strings.Repeat("tail data; ", 1000) // 11,000 bytes
	in := prefix + middle + suffix
	want := prefix + "email=a***@example.org card=****-****-****-0366 ssn=***-**-6789 key=sk_[REDACTED] " + suffix

	got := evalOne(t, runner, in)
	if got != want {
		t.Fatalf("long input mismatch: got len=%d want len=%d", len(got), len(want))
	}
}

func TestExtractDomain(t *testing.T) {
	_, runner := compileTestBatch(t, extractDomainWASM, wasmext.Config{DisableWASI: true})

	cases := []struct {
		in   string
		want string
	}{
		{"", ""},
		{"no email here", ""},
		{"alice@ACME.COM", "acme.com"},
		{"Alice <alice.smith@Payments.Example.ORG>", "payments.example.org"},
		{"Reply to ops@cloud-ops.io. Thanks!", "cloud-ops.io"},
		{"first@ONE.com second@two.net", "one.com"},
		{"invalid@localhost", ""},
		{"bad@.com", ""},
		{"bad@a..com", ""},
	}
	for _, tc := range cases {
		got := evalOne(t, runner, tc.in)
		if got != tc.want {
			t.Fatalf("extract_domain(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestLuhnValid(t *testing.T) {
	_, runner := compileTestBatch(t, luhnValidWASM, wasmext.Config{DisableWASI: true})

	cases := []struct {
		in   string
		want string
	}{
		{"", "0"},
		{"4532-0151-1283-0366", "1"},
		{"4532 0151 1283 0366", "1"},
		{"4532015112830366", "1"},
		{"5425 2334 3010 9903", "1"},
		{"378282246310005", "1"},
		{"3782 822463 10005", "1"},
		{"30569309025904", "1"},
		{"6011111111111117", "1"},
		{"4000000000006", "1"},
		{"4532015112830366005", "1"},
		{"Please charge 4532-0151-1283-0366 ASAP", "1"},
		{"4532-0151-1283-0367", "0"},
		{"9999-8888-7777-6666", "0"},
		{"0000-0000-0000-0000", "0"},
		{"45320151128303660051", "0"},
		{"123456789012", "0"},
		{"123-45-6789", "0"},
		{"Order #12345 shipped", "0"},
	}
	for _, tc := range cases {
		got := evalOne(t, runner, tc.in)
		if got != tc.want {
			t.Fatalf("luhn_valid(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestBatchErrorsAndOutputTooSmall(t *testing.T) {
	_, runner := compileTestBatch(t, redactPIIWASM, wasmext.Config{DisableWASI: true})
	ctx := context.Background()

	// Destination buffer smaller than output triggers ErrOutputBufferTooSmall.
	in := []byte("sk_live_51Nx9AbCdEf")
	inOff := []uint32{0, uint32(len(in))}
	dst := make([]byte, 4)
	dstOff := make([]uint32, 2)
	if _, _, err := runner.EvalBytesBatch(ctx, in, inOff, dst, dstOff); !errors.Is(err, wasmext.ErrOutputBufferTooSmall) {
		t.Fatalf("expected ErrOutputBufferTooSmall, got %v", err)
	}

	// Non-monotonic offsets rejected by host before entering guest.
	if _, _, err := runner.EvalBytesBatch(ctx, in, []uint32{5, 2}, make([]byte, 64), dstOff); !errors.Is(err, wasmext.ErrInvalidBatchLayout) {
		t.Fatalf("expected ErrInvalidBatchLayout, got %v", err)
	}

	// Empty batch succeeds cleanly.
	outData, outOff, err := runner.EvalBytesBatch(ctx, nil, []uint32{0}, nil, make([]uint32, 1))
	if err != nil || len(outData) != 0 || len(outOff) != 1 || outOff[0] != 0 {
		t.Fatalf("empty batch = (%v, %v, %v), want empty nil err", outData, outOff, err)
	}
}

func TestSandboxIsolationAndTrapSafety(t *testing.T) {
	ctx := context.Background()

	// All 3 modules have zero imports (pure math/byte scanning) and run with WASI disabled.
	for name, wasm := range map[string][]byte{
		"redact_pii":     redactPIIWASM,
		"extract_domain": extractDomainWASM,
		"luhn_valid":     luhnValidWASM,
	} {
		t.Run(name, func(t *testing.T) {
			mod, err := wasmext.Compile(ctx, wasm, wasmext.Config{
				DisableWASI:     true,
				DisableHostSIMD: true,
				MaxMemoryPages:  wasmext.DefaultMaxMemoryPages,
			})
			if err != nil {
				t.Fatalf("compile %s with WASI+HostSIMD disabled: %v", name, err)
			}
			_ = mod.Close(ctx)

			// Tiny 1-page (64 KiB) ceiling must reject a module whose static scratch is 256 KiB.
			_, err = wasmext.Compile(ctx, wasm, wasmext.Config{
				DisableWASI:    true,
				MaxMemoryPages: 1,
			})
			if !errors.Is(err, wasmext.ErrMemoryLimitExceeded) {
				t.Fatalf("expected ErrMemoryLimitExceeded for %s with 1 page limit, got %v", name, err)
			}
		})
	}

	// Direct negative count into guest returns ErrInvalidArg (-1) without crashing the pool.
	mod, err := wasmext.Compile(ctx, redactPIIWASM, wasmext.Config{DisableWASI: true})
	if err != nil {
		t.Fatalf("compile: %v", err)
	}
	defer mod.Close(ctx)
	handles, err := mod.ResolveBatchHandles()
	if err != nil {
		t.Fatalf("ResolveBatchHandles: %v", err)
	}
	inst, err := mod.NewInstance(ctx)
	if err != nil {
		t.Fatalf("NewInstance: %v", err)
	}
	defer inst.Close(ctx)

	ptr, err := inst.CallRetI32(ctx, handles.ScratchPtr)
	if err != nil {
		t.Fatalf("scratch_ptr: %v", err)
	}
	rc, err := inst.CallI32_6(ctx, handles.EvalBytes, ptr, ptr, -1, ptr, ptr, 0)
	if err != nil {
		t.Fatalf("unexpected trap on count=-1: %v", err)
	}
	if rc != wasmext.GuestErrInvalidArg {
		t.Fatalf("rc = %d, want %d (GuestErrInvalidArg)", rc, wasmext.GuestErrInvalidArg)
	}

	// Verify instance remains healthy afterwards.
	in := []byte("a@b.com")
	mem := inst.Memory()
	inPtr := uint32(ptr)
	inOffPtr := inPtr + 16
	outOffPtr := inOffPtr + 8
	outPtr := outOffPtr + 8
	buf, _ := mem.Read(inPtr, 7)
	copy(buf, in)
	offBuf, _ := mem.Read(inOffPtr, 8)
	binary.LittleEndian.PutUint32(offBuf[0:4], 0)
	binary.LittleEndian.PutUint32(offBuf[4:8], uint32(len(in)))
	rc, err = inst.CallI32_6(ctx, handles.EvalBytes, int32(inPtr), int32(inOffPtr), 1, int32(outPtr), int32(outOffPtr), 64)
	if err != nil || rc <= 0 {
		t.Fatalf("post-error call failed: rc=%d err=%v", rc, err)
	}
	outBuf, _ := mem.Read(outPtr, uint32(rc))
	if !bytes.Equal(outBuf, []byte("a***@b.com")) {
		t.Fatalf("post-error output = %q, want %q", outBuf, "a***@b.com")
	}
}

func TestSQLEndToEnd(t *testing.T) {
	registerVibeDBWASM()

	db, err := sql.Open("vibedb", filepath.Join(t.TempDir(), "tickets.db"))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer db.Close()

	if err := registerPIIGuardFunctions(db); err != nil {
		t.Fatalf("register functions: %v", err)
	}
	if err := seedTickets(db); err != nil {
		t.Fatalf("seed tickets: %v", err)
	}

	// Projection test covering all three WASM functions (batch path).
	rows, err := db.Query(`SELECT id, extract_domain(contact), redact_pii(body), luhn_valid(body) FROM support_tickets ORDER BY id`)
	if err != nil {
		t.Fatalf("select all: %v", err)
	}
	type gotRow struct {
		id       int64
		domain   string
		redacted string
		luhn     string
	}
	var got []gotRow
	for rows.Next() {
		var r gotRow
		if err := rows.Scan(&r.id, &r.domain, &r.redacted, &r.luhn); err != nil {
			rows.Close()
			t.Fatalf("scan: %v", err)
		}
		got = append(got, r)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		t.Fatalf("rows err: %v", err)
	}
	rows.Close()

	want := []gotRow{
		{
			id:       1,
			domain:   "acme.com",
			redacted: "Charge failed on Visa ****-****-****-0366; receipt sent to j***@acme.com.",
			luhn:     "1",
		},
		{
			id:       2,
			domain:   "payments.example.org",
			redacted: "Order 9999-8888-7777-6666 declined. Escalate with SSN ***-**-6789.",
			luhn:     "0",
		},
		{
			id:       3,
			domain:   "cloud-ops.io",
			redacted: "Auth header: Bearer [REDACTED] and key sk_[REDACTED].",
			luhn:     "0",
		},
		{
			id:       4,
			domain:   "fintech.dev",
			redacted: "Amex **** ****** *0005 and Mastercard **** **** **** 9903 both flagged for review.",
			luhn:     "1",
		},
		{
			id:       5,
			domain:   "",
			redacted: "Invoice #4532-0151-1283-0367 shipped cleanly — café résumé.",
			luhn:     "0",
		},
	}
	if len(got) != len(want) {
		t.Fatalf("row count = %d, want %d", len(got), len(want))
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("row %d:\n got: %+v\nwant: %+v", i, got[i], want[i])
		}
	}

	// Predicate test (scalar path).
	cardRows, err := db.Query(`SELECT id FROM support_tickets WHERE luhn_valid(body) = '1' ORDER BY id`)
	if err != nil {
		t.Fatalf("select cards: %v", err)
	}
	var cardIDs []int64
	for cardRows.Next() {
		var id int64
		if err := cardRows.Scan(&id); err != nil {
			cardRows.Close()
			t.Fatalf("scan card id: %v", err)
		}
		cardIDs = append(cardIDs, id)
	}
	cardRows.Close()
	if len(cardIDs) != 2 || cardIDs[0] != 1 || cardIDs[1] != 4 {
		t.Fatalf("card IDs = %v, want [1 4]", cardIDs)
	}

	// NULL propagation (default STRICT semantics).
	if _, err := db.Exec(`INSERT INTO support_tickets (id, contact, body) VALUES (6, NULL, NULL)`); err != nil {
		t.Fatalf("insert null: %v", err)
	}
	var dom, red, luh sql.NullString
	if err := db.QueryRow(`SELECT extract_domain(contact), redact_pii(body), luhn_valid(body) FROM support_tickets WHERE id = 6`).Scan(&dom, &red, &luh); err != nil {
		t.Fatalf("query null: %v", err)
	}
	if dom.Valid || red.Valid || luh.Valid {
		t.Fatalf("expected NULL outputs for NULL inputs, got dom=%+v red=%+v luh=%+v", dom, red, luh)
	}

	// Insert > 256 rows to exercise VibeDB's multi-chunk batch projection path.
	for i := 7; i <= 310; i++ {
		if _, err := db.Exec(`INSERT INTO support_tickets (id, contact, body) VALUES (?, ?, ?)`,
			i, "user@example.com", "Ticket for card 4532-0151-1283-0366 and SSN 123-45-6789"); err != nil {
			t.Fatalf("insert %d: %v", i, err)
		}
	}
	var count int
	if err := db.QueryRow(`SELECT COUNT(*) FROM (SELECT id, redact_pii(body) FROM support_tickets WHERE luhn_valid(body) = '1') t`).Scan(&count); err != nil {
		t.Fatalf("count batch: %v", err)
	}
	if count != 306 { // tickets 1, 4, plus 7..310 (304 rows)
		t.Fatalf("batch count = %d, want 306", count)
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

func BenchmarkRedactPIIBatch64(b *testing.B) {
	_, runner := compileTestBatch(b, redactPIIWASM, wasmext.Config{DisableWASI: true})
	inData, inOff, dstData, dstOff := makeBenchInputs(64)
	ctx := context.Background()
	b.ReportAllocs()
	b.SetBytes(int64(len(inData)))
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, _, err := runner.EvalBytesBatch(ctx, inData, inOff, dstData, dstOff); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkRedactPIIScalar64(b *testing.B) {
	_, runner := compileTestBatch(b, redactPIIWASM, wasmext.Config{DisableWASI: true})
	ctx := context.Background()
	var totalBytes int64
	rows := make([][]byte, 64)
	for i := range rows {
		rows[i] = []byte(sampleTickets[i%len(sampleTickets)].body)
		totalBytes += int64(len(rows[i]))
	}
	inOff := [2]uint32{}
	dstOff := [2]uint32{}
	dstData := make([]byte, 256)
	b.ReportAllocs()
	b.SetBytes(totalBytes)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		for _, row := range rows {
			inOff[0] = 0
			inOff[1] = uint32(len(row))
			if _, _, err := runner.EvalBytesBatch(ctx, row, inOff[:], dstData, dstOff[:]); err != nil {
				b.Fatal(err)
			}
		}
	}
}

func BenchmarkLuhnValidBatch64(b *testing.B) {
	_, runner := compileTestBatch(b, luhnValidWASM, wasmext.Config{DisableWASI: true})
	inData, inOff, dstData, dstOff := makeBenchInputs(64)
	ctx := context.Background()
	b.ReportAllocs()
	b.SetBytes(int64(len(inData)))
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, _, err := runner.EvalBytesBatch(ctx, inData, inOff, dstData, dstOff); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkLuhnValidScalar64(b *testing.B) {
	_, runner := compileTestBatch(b, luhnValidWASM, wasmext.Config{DisableWASI: true})
	ctx := context.Background()
	var totalBytes int64
	rows := make([][]byte, 64)
	for i := range rows {
		rows[i] = []byte(sampleTickets[i%len(sampleTickets)].body)
		totalBytes += int64(len(rows[i]))
	}
	inOff := [2]uint32{}
	dstOff := [2]uint32{}
	dstData := make([]byte, 16)
	b.ReportAllocs()
	b.SetBytes(totalBytes)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		for _, row := range rows {
			inOff[0] = 0
			inOff[1] = uint32(len(row))
			if _, _, err := runner.EvalBytesBatch(ctx, row, inOff[:], dstData, dstOff[:]); err != nil {
				b.Fatal(err)
			}
		}
	}
}

func BenchmarkRedactPIISQL64(b *testing.B) {
	registerVibeDBWASM()
	db, err := sql.Open("vibedb", filepath.Join(b.TempDir(), "bench.db"))
	if err != nil {
		b.Fatal(err)
	}
	defer db.Close()
	if err := registerPIIGuardFunctions(db); err != nil {
		b.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TABLE support_tickets (id INTEGER PRIMARY KEY, body TEXT)`); err != nil {
		b.Fatal(err)
	}
	var totalBytes int64
	for i := 0; i < 64; i++ {
		body := sampleTickets[i%len(sampleTickets)].body
		totalBytes += int64(len(body))
		if _, err := db.Exec(`INSERT INTO support_tickets (id, body) VALUES (?, ?)`, i+1, body); err != nil {
			b.Fatal(err)
		}
	}
	b.ReportAllocs()
	b.SetBytes(totalBytes)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		rows, err := db.Query(`SELECT redact_pii(body) FROM support_tickets`)
		if err != nil {
			b.Fatal(err)
		}
		var out string
		for rows.Next() {
			if err := rows.Scan(&out); err != nil {
				rows.Close()
				b.Fatal(err)
			}
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			b.Fatal(err)
		}
		rows.Close()
	}
}
