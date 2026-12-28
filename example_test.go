//go:build !nowasm

package wasmext_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"

	wasmext "github.com/thesyncim/vibedb-wasm"
)

func ExampleBatchRunner_EvalI64Batch() {
	wasmBytes, err := os.ReadFile(filepath.Join("testdata", "tinygo_math_batch.wasm"))
	if err != nil {
		panic(err)
	}
	ctx := context.Background()
	mod, err := wasmext.Compile(ctx, wasmBytes, wasmext.Config{})
	if err != nil {
		panic(err)
	}
	defer func() { _ = mod.Close(ctx) }()

	runner, err := wasmext.NewBatchRunner(ctx, mod, wasmext.PoolConfig{
		MaxInstances: 2,
		Prewarm:      1,
	})
	if err != nil {
		panic(err)
	}
	defer runner.Close()

	in := []int64{1, 2, 3, 4}
	out := make([]int64, len(in))
	if err := runner.EvalI64Batch(ctx, in, out); err != nil {
		panic(err)
	}
	fmt.Println(out)
	// Output: [10 13 16 19]
}
