package main

import (
	"database/sql"
	_ "embed"
	"encoding/base64"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	_ "github.com/thesyncim/vibedb-wasm/vibedbdriver"
)

// SmartRankerWASM is the prebuilt TinyGo WebAssembly SIMD module compiled from
// ./guest via ./build.sh.
//
//go:embed smart_ranker.wasm
var SmartRankerWASM []byte

type docEntry struct {
	id        int
	title     string
	category  string
	ageDays   float64
	authority float64
	embedding []float32
}

// queryEmbedding represents a query asking about "HNSW vector search and WASM SIMD ranking".
var queryEmbedding = []float32{
	0.92, 0.85, 0.78, 0.65, 0.15, 0.10, 0.22, 0.18,
	0.08, 0.05, 0.12, 0.04, 0.10, 0.06, 0.02, 0.09,
}

var sampleDocs = []docEntry{
	{
		id: 1, title: "HNSW Vector Indexing Internals (2024)", category: "vector",
		ageDays: 420, authority: 4.5,
		embedding: []float32{0.94, 0.88, 0.81, 0.60, 0.12, 0.08, 0.18, 0.15, 0.05, 0.04, 0.10, 0.03, 0.08, 0.05, 0.01, 0.07},
	},
	{
		id: 2, title: "WASM SIMD Hybrid Ranker Release Notes", category: "wasm",
		ageDays: 1.5, authority: 3.2,
		embedding: []float32{0.89, 0.82, 0.75, 0.70, 0.18, 0.12, 0.24, 0.20, 0.09, 0.06, 0.11, 0.05, 0.11, 0.07, 0.03, 0.08},
	},
	{
		id: 3, title: "Zero-Alloc Batch ABI for TinyGo UDFs", category: "wasm",
		ageDays: 4.0, authority: 2.8,
		embedding: []float32{0.76, 0.72, 0.84, 0.58, 0.22, 0.15, 0.30, 0.22, 0.12, 0.08, 0.14, 0.06, 0.15, 0.09, 0.04, 0.10},
	},
	{
		id: 4, title: "Cosine Similarity with Host NEON/AVX2", category: "vector",
		ageDays: 12.0, authority: 4.0,
		embedding: []float32{0.88, 0.80, 0.70, 0.62, 0.14, 0.11, 0.20, 0.16, 0.07, 0.05, 0.09, 0.04, 0.09, 0.06, 0.02, 0.07},
	},
	{
		id: 5, title: "Legacy Embedding Prototype (Draft)", category: "vector",
		ageDays: 680, authority: 0.4,
		embedding: []float32{0.85, 0.79, 0.72, 0.55, 0.16, 0.13, 0.21, 0.19, 0.08, 0.06, 0.11, 0.05, 0.10, 0.07, 0.03, 0.08},
	},
	{
		id: 6, title: "Raft Consensus Log Compaction Guide", category: "replication",
		ageDays: 2.0, authority: 4.8,
		embedding: []float32{0.08, 0.05, 0.10, 0.06, 0.92, 0.86, 0.15, 0.12, 0.78, 0.74, 0.20, 0.15, 0.10, 0.08, 0.12, 0.05},
	},
	{
		id: 7, title: "MVCC Snapshot Isolation Benchmarks", category: "storage",
		ageDays: 9.0, authority: 3.5,
		embedding: []float32{0.18, 0.14, 0.20, 0.12, 0.35, 0.28, 0.88, 0.82, 0.25, 0.20, 0.68, 0.62, 0.30, 0.25, 0.18, 0.14},
	},
	{
		id: 8, title: "RaBitQ Quantization for 1536-dim Vectors", category: "vector",
		ageDays: 24.0, authority: 4.2,
		embedding: []float32{0.90, 0.84, 0.74, 0.52, 0.12, 0.09, 0.26, 0.18, 0.06, 0.05, 0.14, 0.04, 0.08, 0.05, 0.02, 0.06},
	},
	{
		id: 9, title: "WAL Group Commit fsync Tuning", category: "storage",
		ageDays: 55.0, authority: 3.0,
		embedding: []float32{0.10, 0.08, 0.12, 0.07, 0.42, 0.38, 0.75, 0.70, 0.30, 0.24, 0.80, 0.76, 0.22, 0.18, 0.15, 0.12},
	},
	{
		id: 10, title: "SQL Cost-Based Join Reordering", category: "planner",
		ageDays: 0.5, authority: 2.5,
		embedding: []float32{0.20, 0.15, 0.22, 0.18, 0.14, 0.10, 0.25, 0.20, 0.12, 0.10, 0.18, 0.14, 0.88, 0.84, 0.79, 0.72},
	},
	{
		id: 11, title: "Quickstart: Hybrid RAG Search in VibeDB", category: "docs",
		ageDays: 3.0, authority: 3.8,
		embedding: []float32{0.84, 0.78, 0.69, 0.64, 0.20, 0.14, 0.28, 0.22, 0.11, 0.08, 0.15, 0.07, 0.18, 0.12, 0.08, 0.12},
	},
	{
		id: 12, title: "TLS Mutual Auth for Wire Protocol", category: "security",
		ageDays: 18.0, authority: 3.1,
		embedding: []float32{0.05, 0.04, 0.07, 0.05, 0.22, 0.18, 0.12, 0.10, 0.40, 0.35, 0.15, 0.12, 0.28, 0.22, 0.85, 0.80},
	},
}

func formatVec(v []float32) string {
	var b strings.Builder
	b.WriteByte('[')
	for i, x := range v {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(strconv.FormatFloat(float64(x), 'f', -1, 32))
	}
	b.WriteByte(']')
	return b.String()
}

func registerSmartRankerFunctions(db *sql.DB, wasmBytes []byte) error {
	b64 := base64.StdEncoding.EncodeToString(wasmBytes)
	ddls := []string{
		fmt.Sprintf(`CREATE OR REPLACE FUNCTION cosine_sim(a VECTOR, b VECTOR) RETURNS DOUBLE LANGUAGE wasm AS '%s' SYMBOL 'vibedb_eval_f32_cosine'`, b64),
		fmt.Sprintf(`CREATE OR REPLACE FUNCTION vec_dot(a VECTOR, b VECTOR) RETURNS DOUBLE LANGUAGE wasm AS '%s' SYMBOL 'vibedb_eval_f32_dot'`, b64),
		fmt.Sprintf(`CREATE OR REPLACE FUNCTION vec_l2(a VECTOR, b VECTOR) RETURNS DOUBLE LANGUAGE wasm AS '%s' SYMBOL 'vibedb_eval_f32_l2'`, b64),
		fmt.Sprintf(`CREATE OR REPLACE FUNCTION recency_decay(age_days DOUBLE) RETURNS DOUBLE LANGUAGE wasm AS '%s' SYMBOL 'vibedb_eval_f64_batch'`, b64),
		fmt.Sprintf(`CREATE OR REPLACE FUNCTION sim_norm(sim REAL) RETURNS DOUBLE LANGUAGE wasm AS '%s' SYMBOL 'vibedb_eval_f32_batch'`, b64),
		fmt.Sprintf(`CREATE OR REPLACE FUNCTION smart_rank(sim DOUBLE, age_days DOUBLE, authority DOUBLE) RETURNS DOUBLE LANGUAGE wasm AS '%s' SYMBOL 'smart_rank'`, b64),
		fmt.Sprintf(`CREATE OR REPLACE FUNCTION hybrid_boost(sim DOUBLE, age_days DOUBLE, authority DOUBLE, half_life DOUBLE) RETURNS DOUBLE LANGUAGE wasm AS '%s' SYMBOL 'hybrid_boost'`, b64),
	}
	for _, ddl := range ddls {
		if _, err := db.Exec(ddl); err != nil {
			return fmt.Errorf("register wasm function: %w", err)
		}
	}
	return nil
}

func seedDocs(db *sql.DB) error {
	if _, err := db.Exec(`CREATE TABLE docs (
		id INTEGER PRIMARY KEY,
		title TEXT NOT NULL,
		category TEXT NOT NULL,
		age_days DOUBLE NOT NULL,
		authority DOUBLE NOT NULL,
		embedding VECTOR(16) NOT NULL
	)`); err != nil {
		return err
	}
	for _, d := range sampleDocs {
		if _, err := db.Exec(
			`INSERT INTO docs (id, title, category, age_days, authority, embedding) VALUES (?, ?, ?, ?, ?, ?)`,
			d.id, d.title, d.category, d.ageDays, d.authority, formatVec(d.embedding),
		); err != nil {
			return err
		}
	}
	return nil
}

func main() {
	dir, err := os.MkdirTemp("", "vibedb-smart-ranker-*")
	if err != nil {
		log.Fatalf("create temp dir: %v", err)
	}
	defer os.RemoveAll(dir)

	db, err := sql.Open("vibedb", filepath.Join(dir, "docs.db"))
	if err != nil {
		log.Fatalf("open vibedb: %v", err)
	}
	defer db.Close()

	if err := registerSmartRankerFunctions(db, SmartRankerWASM); err != nil {
		log.Fatalf("register functions: %v", err)
	}
	if err := seedDocs(db); err != nil {
		log.Fatalf("seed docs: %v", err)
	}

	qVec := formatVec(queryEmbedding)
	fmt.Printf("Loaded smart_ranker.wasm (%d bytes) into VibeDB with %d documents.\n", len(SmartRankerWASM), len(sampleDocs))
	fmt.Println("Query intent: HNSW vector search & WASM SIMD hybrid ranking")
	fmt.Println()

	// 1. Pure semantic similarity ranking (host SIMD cosine_sim).
	fmt.Println("=== Top 5: Pure Semantic Similarity (cosine_sim) ===")
	fmt.Printf("%-4s %-42s %7s %7s\n", "ID", "TITLE", "AGE(d)", "COSINE")
	rows, err := db.Query(fmt.Sprintf(
		`SELECT id, title, age_days, cosine_sim(embedding, '%s') AS sim
		 FROM docs
		 ORDER BY sim DESC
		 LIMIT 5`, qVec))
	if err != nil {
		log.Fatalf("semantic query: %v", err)
	}
	for rows.Next() {
		var id int
		var title string
		var age, sim float64
		if err := rows.Scan(&id, &title, &age, &sim); err != nil {
			log.Fatalf("scan semantic row: %v", err)
		}
		fmt.Printf("%-4d %-42s %7.1f %7.4f\n", id, title, age, sim)
	}
	if err := rows.Err(); err != nil {
		log.Fatalf("semantic rows err: %v", err)
	}
	rows.Close()
	fmt.Println()

	// 2. Hybrid ranking (0.65 * cosine + 0.25 * recency_decay(30d) + 0.10 * auth_norm).
	fmt.Println("=== Top 5: Hybrid Rank (smart_rank, 30d half-life) ===")
	fmt.Printf("%-4s %-42s %7s %6s %7s %7s %7s\n", "ID", "TITLE", "AGE(d)", "AUTH", "COSINE", "DECAY", "SCORE")
	rows, err = db.Query(fmt.Sprintf(
		`SELECT id, title, age_days, authority,
		        cosine_sim(embedding, '%s') AS sim,
		        recency_decay(age_days) AS decay,
		        smart_rank(cosine_sim(embedding, '%s'), age_days, authority) AS score
		 FROM docs
		 ORDER BY score DESC
		 LIMIT 5`, qVec, qVec))
	if err != nil {
		log.Fatalf("hybrid query: %v", err)
	}
	for rows.Next() {
		var id int
		var title string
		var age, auth, sim, decay, score float64
		if err := rows.Scan(&id, &title, &age, &auth, &sim, &decay, &score); err != nil {
			log.Fatalf("scan hybrid row: %v", err)
		}
		fmt.Printf("%-4d %-42s %7.1f %6.1f %7.4f %7.4f %7.4f\n", id, title, age, auth, sim, decay, score)
	}
	if err := rows.Err(); err != nil {
		log.Fatalf("hybrid rows err: %v", err)
	}
	rows.Close()
	fmt.Println()

	// 3. Tuned 7-day half-life boost (freshness-sensitive query).
	fmt.Println("=== Top 5: Freshness-Sensitive Rank (hybrid_boost, 7d half-life) ===")
	fmt.Printf("%-4s %-42s %7s %7s %7s\n", "ID", "TITLE", "AGE(d)", "COSINE", "BOOST")
	rows, err = db.Query(fmt.Sprintf(
		`SELECT id, title, age_days,
		        cosine_sim(embedding, '%s') AS sim,
		        hybrid_boost(cosine_sim(embedding, '%s'), age_days, authority, 7.0) AS score
		 FROM docs
		 ORDER BY score DESC
		 LIMIT 5`, qVec, qVec))
	if err != nil {
		log.Fatalf("boost query: %v", err)
	}
	for rows.Next() {
		var id int
		var title string
		var age, sim, score float64
		if err := rows.Scan(&id, &title, &age, &sim, &score); err != nil {
			log.Fatalf("scan boost row: %v", err)
		}
		fmt.Printf("%-4d %-42s %7.1f %7.4f %7.4f\n", id, title, age, sim, score)
	}
	if err := rows.Err(); err != nil {
		log.Fatalf("boost rows err: %v", err)
	}
	rows.Close()
}
