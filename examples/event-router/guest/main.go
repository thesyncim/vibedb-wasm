// Command event-router demonstrates all four advanced VibeDB Extension ABI v1
// capabilities inside a single zero-unsafe TinyGo .wasm module:
//  1. enrich_event(payload JSON, env TEXT) -> JSON  (multi-arg, broadcast, structured UTF-8 errors)
//  2. authorize_tenant(api_key TEXT, action TEXT) -> BOOLEAN (HostCap StaticKV lookup)
//  3. explode_tags(payload JSON) -> TABLE(tag TEXT, weight DOUBLE) (table-valued function)
//  4. sla_compliance_pct(latency_ms BIGINT, budget_ms BIGINT) -> DOUBLE (parallel aggregate)
package main

import (
	"encoding/binary"

	"github.com/thesyncim/vibedb-wasm/guest"
)

var (
	policyRespBuf [128]byte
	policyAdmin   = []byte("admin")
	envProd       = []byte("prod")
	envStaging    = []byte("staging")
)

func init() {
	guest.Extension("event-router", "1.0.0", "JSON telemetry enrichment, HostCap tenant authz, tag TVF, and SLA compliance aggregate")

	guest.Func("enrich_event", guest.Signature{
		Doc: "Annotate a JSON telemetry event with env tier and SLA budget",
		Params: []guest.ParamSpec{
			{Name: "payload", Type: guest.ColJSON},
			{Name: "env", Type: guest.ColText},
		},
		Result: guest.ParamSpec{Name: "enriched", Type: guest.ColJSON},
	}, func(c *guest.Call) error {
		return enrichEvent(c.ArgBytes(0), c.ArgBytes(1), c.ReturnWriter())
	})

	guest.Func("authorize_tenant", guest.Signature{
		Doc: "Check API key permissions against host capability tenant_policy",
		Params: []guest.ParamSpec{
			{Name: "api_key", Type: guest.ColText},
			{Name: "action", Type: guest.ColText},
		},
		Result: guest.ParamSpec{Name: "allowed", Type: guest.ColBool},
	}, func(c *guest.Call) error {
		n, err := guest.HostCall("tenant_policy", c.ArgBytes(0), policyRespBuf[:])
		if err != nil {
			return err
		}
		if n == 0 {
			c.ReturnBool(false)
			return nil
		}
		action := c.ArgBytes(1)
		policy := policyRespBuf[:n]
		if guest.EqualBytes(policy, policyAdmin) {
			c.ReturnBool(true)
			return nil
		}
		// Comma-separated allowed action list (e.g. "read,ingest").
		start := 0
		for i := 0; i <= len(policy); i++ {
			if i == len(policy) || policy[i] == ',' {
				if guest.EqualBytes(policy[start:i], action) {
					c.ReturnBool(true)
					return nil
				}
				start = i + 1
			}
		}
		c.ReturnBool(false)
		return nil
	})

	guest.TableFunc("explode_tags", guest.TableSignature{
		Doc:    "Expand a JSON object's tags array into (tag, weight) rows",
		Params: []guest.ParamSpec{{Name: "payload", Type: guest.ColJSON}},
		Results: []guest.ParamSpec{
			{Name: "tag", Type: guest.ColText},
			{Name: "weight", Type: guest.ColF64},
		},
	}, func(r *guest.Row, emit *guest.TableEmitter) error {
		doc := r.ArgBytes(0)
		arr, ok := findJSONArray(doc, "tags")
		if !ok {
			return nil
		}
		return iterJSONStrings(arr, func(tok []byte, idx int) error {
			// Earlier tags carry slightly higher weight: 1.0, 0.5, 0.33, ...
			emit.BeginRow()
			if err := emit.SetBytes(0, tok); err != nil {
				return err
			}
			return emit.SetF64(1, 1.0/float64(idx+1))
		})
	})

	guest.Aggregate("sla_compliance_pct", guest.AggSignature{
		Doc: "Percentage of events with latency_ms <= budget_ms (mergeable across shards)",
		Params: []guest.ParamSpec{
			{Name: "latency_ms", Type: guest.ColI64},
			{Name: "budget_ms", Type: guest.ColI64},
		},
		Result:     guest.ParamSpec{Name: "pct", Type: guest.ColF64},
		StateBytes: 16, // [0:8] okCount uint64, [8:16] totalCount uint64
	}, guest.AggHandlers{
		Init: func(s []byte) {
			binary.LittleEndian.PutUint64(s[0:8], 0)
			binary.LittleEndian.PutUint64(s[8:16], 0)
		},
		Step: func(s []byte, r *guest.Row) error {
			okCnt := binary.LittleEndian.Uint64(s[0:8])
			tot := binary.LittleEndian.Uint64(s[8:16])
			if r.ArgI64(0) <= r.ArgI64(1) {
				okCnt++
			}
			tot++
			binary.LittleEndian.PutUint64(s[0:8], okCnt)
			binary.LittleEndian.PutUint64(s[8:16], tot)
			return nil
		},
		Merge: func(dst, src []byte) error {
			okCnt := binary.LittleEndian.Uint64(dst[0:8]) + binary.LittleEndian.Uint64(src[0:8])
			tot := binary.LittleEndian.Uint64(dst[8:16]) + binary.LittleEndian.Uint64(src[8:16])
			binary.LittleEndian.PutUint64(dst[0:8], okCnt)
			binary.LittleEndian.PutUint64(dst[8:16], tot)
			return nil
		},
		Finalize: func(s []byte, out *guest.Call) error {
			okCnt := binary.LittleEndian.Uint64(s[0:8])
			tot := binary.LittleEndian.Uint64(s[8:16])
			if tot == 0 {
				out.ReturnF64(100.0)
				return nil
			}
			out.ReturnF64((float64(okCnt) * 100.0) / float64(tot))
			return nil
		},
	})
}

func trimSpace(b []byte) []byte {
	for len(b) > 0 && (b[0] == ' ' || b[0] == '\t' || b[0] == '\r' || b[0] == '\n') {
		b = b[1:]
	}
	for len(b) > 0 && (b[len(b)-1] == ' ' || b[len(b)-1] == '\t' || b[len(b)-1] == '\r' || b[len(b)-1] == '\n') {
		b = b[:len(b)-1]
	}
	return b
}

func enrichEvent(doc, env []byte, out *guest.BytesWriter) error {
	trimmed := trimSpace(doc)
	if len(trimmed) < 2 || trimmed[0] != '{' || trimmed[len(trimmed)-1] != '}' {
		return guest.Err("invalid JSON event: expected object {...}")
	}
	budget := int64(250)
	tier := "standard"
	if guest.EqualBytes(env, envProd) {
		budget = 50
		tier = "critical"
	} else if guest.EqualBytes(env, envStaging) {
		budget = 150
		tier = "elevated"
	}
	body := trimSpace(trimmed[1 : len(trimmed)-1])
	if err := out.WriteByte('{'); err != nil {
		return err
	}
	if len(body) > 0 {
		if err := out.Write(body); err != nil {
			return err
		}
		if err := out.WriteByte(','); err != nil {
			return err
		}
	}
	if err := out.WriteString(`"env":"`); err != nil {
		return err
	}
	if err := out.Write(env); err != nil {
		return err
	}
	if err := out.WriteString(`","tier":"`); err != nil {
		return err
	}
	if err := out.WriteString(tier); err != nil {
		return err
	}
	if err := out.WriteString(`","sla_ms":`); err != nil {
		return err
	}
	if err := out.WriteInt64(budget); err != nil {
		return err
	}
	return out.WriteByte('}')
}

func findJSONArray(doc []byte, key string) ([]byte, bool) {
	// Zero-alloc scan for "<key>":[...]
	for i := 0; i+len(key)+3 < len(doc); i++ {
		if doc[i] != '"' {
			continue
		}
		if i+1+len(key) >= len(doc) || doc[i+1+len(key)] != '"' {
			continue
		}
		match := true
		for k := 0; k < len(key); k++ {
			if doc[i+1+k] != key[k] {
				match = false
				break
			}
		}
		if !match {
			continue
		}
		j := i + 2 + len(key)
		for j < len(doc) && (doc[j] == ' ' || doc[j] == '\t' || doc[j] == ':') {
			j++
		}
		if j >= len(doc) || doc[j] != '[' {
			return nil, false
		}
		start := j + 1
		for k := start; k < len(doc); k++ {
			if doc[k] == ']' {
				return doc[start:k], true
			}
		}
		return nil, false
	}
	return nil, false
}

func iterJSONStrings(arr []byte, fn func(tok []byte, idx int) error) error {
	idx := 0
	for i := 0; i < len(arr); {
		for i < len(arr) && arr[i] != '"' {
			i++
		}
		if i >= len(arr) {
			break
		}
		i++ // opening quote
		start := i
		for i < len(arr) && arr[i] != '"' {
			i++
		}
		if i >= len(arr) {
			break
		}
		if err := fn(arr[start:i], idx); err != nil {
			return err
		}
		idx++
		i++ // closing quote
	}
	return nil
}

func main() {}
