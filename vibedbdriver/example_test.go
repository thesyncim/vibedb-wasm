//go:build !nowasm

package vibedbdriver_test

import (
	"database/sql"
	"encoding/base64"
	"fmt"
	"os"
	"path/filepath"

	_ "github.com/thesyncim/vibedb-wasm/vibedbdriver"
)

func Example() {
	dir, err := os.MkdirTemp("", "vibedbdriver-example-*")
	if err != nil {
		panic(err)
	}
	defer os.RemoveAll(dir)

	db, err := sql.Open("vibedb", filepath.Join(dir, "example.db"))
	if err != nil {
		panic(err)
	}
	defer db.Close()

	raw, err := os.ReadFile(filepath.Join("..", "testdata", "tinygo_math_batch.wasm"))
	if err != nil {
		panic(err)
	}
	ddl := fmt.Sprintf(
		`CREATE FUNCTION scale_i64(x BIGINT) RETURNS BIGINT LANGUAGE wasm AS '%s' SYMBOL 'vibedb_eval_i64_batch'`,
		base64.StdEncoding.EncodeToString(raw),
	)
	if _, err := db.Exec(ddl); err != nil {
		panic(err)
	}

	var got int64
	if err := db.QueryRow(`SELECT scale_i64(10)`).Scan(&got); err != nil {
		panic(err)
	}
	fmt.Println(got)
	// Output: 37
}
