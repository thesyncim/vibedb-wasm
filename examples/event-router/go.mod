module github.com/thesyncim/vibedb-wasm/examples/event-router

go 1.27

require github.com/thesyncim/vibedb-wasm v0.3.0

require (
	github.com/tetratelabs/wazero v1.12.0 // indirect
	golang.org/x/sys v0.51.0 // indirect
)

replace github.com/thesyncim/vibedb-wasm => ../..
