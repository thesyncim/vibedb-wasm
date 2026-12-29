module github.com/thesyncim/vibedb-wasm/examples/fraud-pricing

go 1.27

require (
	github.com/thesyncim/vibedb-wasm v0.3.0
	github.com/thesyncim/vibedb-wasm/vibedbdriver v0.0.0
)

require (
	github.com/cespare/xxhash/v2 v2.3.0 // indirect
	github.com/pierrec/lz4/v4 v4.1.28 // indirect
	github.com/tetratelabs/wazero v1.12.0 // indirect
	github.com/thesyncim/vibedb v0.0.0-20261228221810-4a2e9dfd2ae1 // indirect
	github.com/thesyncim/vibejson v0.11.1 // indirect
	go.etcd.io/raft/v3 v3.7.0 // indirect
	golang.org/x/sys v0.47.0 // indirect
	google.golang.org/protobuf v1.36.11 // indirect
)

replace (
	github.com/thesyncim/vibedb-wasm => ../..
	github.com/thesyncim/vibedb-wasm/vibedbdriver => ../../vibedbdriver
)
