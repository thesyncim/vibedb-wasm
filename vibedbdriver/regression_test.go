//go:build !nowasm

package vibedbdriver_test

import (
	"context"
	stdsql "database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/thesyncim/vibedb-ext"
	wasmext "github.com/thesyncim/vibedb-wasm"
	"github.com/thesyncim/vibedb-wasm/vibedbdriver"
	"github.com/thesyncim/vibedb/sql/driver"
)

func TestRegisterSQLValidationAndEscaping(t *testing.T) {
	db, err := stdsql.Open("vibedb", filepath.Join(t.TempDir(), "reg_val.db"))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer db.Close()

	wasmBytes := loadTinyGoMathFixture(t)

	badSpecs := []struct {
		name string
		spec vibedbdriver.SQLFuncSpec
	}{
		{"bad_name_sql_injection", vibedbdriver.SQLFuncSpec{Name: "f() RETURNS BIGINT; DROP TABLE x; --", ReturnType: "BIGINT"}},
		{"bad_name_digit_start", vibedbdriver.SQLFuncSpec{Name: "1fn", ReturnType: "BIGINT"}},
		{"bad_return_type", vibedbdriver.SQLFuncSpec{Name: "ok_fn", ReturnType: "BIGINT); DROP TABLE x; --"}},
		{"bad_param_type", vibedbdriver.SQLFuncSpec{Name: "ok_fn", ParamTypes: []string{"TEXT); DROP TABLE x; --"}, ReturnType: "BIGINT"}},
		{"nul_symbol", vibedbdriver.SQLFuncSpec{Name: "ok_fn", ReturnType: "BIGINT", Symbol: "sym\x00bad"}},
	}
	for _, tc := range badSpecs {
		if err := vibedbdriver.RegisterSQL(db, wasmBytes, tc.spec); err == nil {
			t.Fatalf("%s: expected validation error, got nil", tc.name)
		}
	}

	// Single quote in SYMBOL must be escaped (not cause a SQL syntax error).
	err = vibedbdriver.RegisterSQL(db, wasmBytes, vibedbdriver.SQLFuncSpec{
		Name:       "quoted_sym",
		ParamTypes: []string{"bigint"},
		ReturnType: "bigint",
		Symbol:     "bad'sym",
	})
	if err == nil {
		t.Fatal("expected missing export error for bad'sym")
	}
	if strings.Contains(strings.ToLower(err.Error()), "syntax") {
		t.Fatalf("expected escaped symbol literal (no SQL syntax error), got: %v", err)
	}

	// Valid case-insensitive types succeed.
	if err := vibedbdriver.RegisterSQL(db, wasmBytes, vibedbdriver.SQLFuncSpec{
		Name:       "valid_i64",
		ParamTypes: []string{"bigint"},
		ReturnType: "BIGINT",
		Symbol:     "vibedb_eval_i64_batch",
	}); err != nil {
		t.Fatalf("valid RegisterSQL failed: %v", err)
	}
}

func TestOpRunnerOutputBufferRetryErrorsIs(t *testing.T) {
	// Ensure *wasmext.GuestError with GuestErrOutputTooSmall matches errors.Is.
	ge := &wasmext.GuestError{Code: wasmext.GuestErrOutputTooSmall, Op: "test", Message: "output buffer too small"}
	if !errors.Is(ge, wasmext.ErrOutputBufferTooSmall) {
		t.Fatal("expected GuestError(OutputTooSmall) to match ErrOutputBufferTooSmall via errors.Is")
	}

	// Exercise the TEXT->TEXT opRunnerAdapter path with a large input to verify clean handling.
	piiRaw, err := os.ReadFile(filepath.Join("..", "examples", "pii-guard", "wasm", "pii_guard.wasm"))
	if err != nil {
		t.Fatalf("read pii_guard.wasm: %v", err)
	}
	ctx := context.Background()
	rt := vibedbdriver.NewRuntime()
	mod, err := rt.Compile(ctx, piiRaw, driver.WASMRuntimeConfig{})
	if err != nil {
		t.Fatalf("compile pii_guard.wasm: %v", err)
	}
	defer func() { _ = mod.Close(ctx) }()

	extMod := mod.(driver.WASMExtensionModule)
	runner, err := extMod.NewOpRunner(ctx, "redact_pii", driver.WASMRuntimeConfig{MaxInstances: 1, Prewarm: 1})
	if err != nil {
		t.Fatalf("NewOpRunner redact_pii: %v", err)
	}
	defer runner.Close()

	input := []byte(strings.Repeat("email bob@acme.org ", 60))
	out, kind, isNull, err := runner.Call(ctx, []ext.Arg{ext.TextArg(input)}, nil)
	if err != nil || isNull || kind != ext.KindText || !strings.Contains(string(out), "b***@acme.org") {
		t.Fatalf("redact_pii large Call failed: len=%d kind=%s isNull=%v err=%v", len(out), kind, isNull, err)
	}
}
