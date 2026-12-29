package main

import (
	"pii-guard-guest/piiguard"

	"github.com/thesyncim/vibedb-wasm/guest"
)

var (
	domainTmp    [256]byte
	redactTmp    [1024]byte
	auditCount   int
	activeWriter *guest.BytesWriter
	activeEmit   *guest.TableEmitter
)

func countToken(_, _ []byte, _ int64) error {
	auditCount++
	return nil
}

func writeChunk(b []byte) error {
	return activeWriter.Write(b)
}

func emitToken(kind, masked []byte, offset int64) error {
	activeEmit.BeginRow()
	if err := activeEmit.SetBytes(0, kind); err != nil {
		return err
	}
	if err := activeEmit.SetBytes(1, masked); err != nil {
		return err
	}
	return activeEmit.SetI64(2, offset)
}

var (
	modeStrict    = []byte("strict")
	modeMaskLast4 = []byte("mask_last4")
	modeAudit     = []byte("audit")
)

func init() {
	guest.Extension("pii-guard", "2.0.0", "Single-module PII redaction, email domain extraction, Luhn predicate, and token TVF")

	guest.Text("redact_pii", "Redact emails, SSNs, Luhn-valid cards, Bearer tokens, and sk_ secrets", func(in []byte, out *guest.BytesWriter) error {
		return redactWithWriter(in, modeStrict, out)
	})

	guest.Func("redact_pii_mode", guest.Signature{
		Doc: "Redact PII using mode: strict | mask_last4 | audit",
		Params: []guest.ParamSpec{
			{Name: "body", Type: guest.ColText},
			{Name: "mode", Type: guest.ColText},
		},
		Result: guest.ParamSpec{Name: "redacted", Type: guest.ColText},
	}, func(c *guest.Call) error {
		return redactWithWriter(c.ArgBytes(0), c.ArgBytes(1), c.ReturnWriter())
	})

	guest.Text("extract_domain", "Extract lowercase domain of the first valid email address", func(in []byte, out *guest.BytesWriter) error {
		n := piiguard.ExtractDomain(in, domainTmp[:])
		if n < 0 {
			return guest.ErrOutputTooSmall
		}
		return out.Write(domainTmp[:n])
	})

	guest.TextToBool("luhn_valid", "Return true if text contains a Luhn-valid card number", piiguard.LuhnValid)

	guest.TableFunc("extract_pii_tokens", guest.TableSignature{
		Doc:    "Emit each detected PII token with kind, masked preview, and byte offset",
		Params: []guest.ParamSpec{{Name: "body", Type: guest.ColText}},
		Results: []guest.ParamSpec{
			{Name: "kind", Type: guest.ColText},
			{Name: "masked", Type: guest.ColText},
			{Name: "offset", Type: guest.ColI64},
		},
	}, func(r *guest.Row, emit *guest.TableEmitter) error {
		activeEmit = emit
		return piiguard.ScanTokens(r.ArgBytes(0), emitToken)
	})
}

func redactWithWriter(in, mode []byte, out *guest.BytesWriter) error {
	switch {
	case guest.EqualBytes(mode, modeStrict):
		if len(in) <= 768 {
			n := piiguard.RedactPII(in, redactTmp[:])
			if n < 0 {
				return guest.ErrOutputTooSmall
			}
			return out.Write(redactTmp[:n])
		}
		buf := make([]byte, len(in)+256)
		n := piiguard.RedactPII(in, buf)
		if n < 0 {
			return guest.ErrOutputTooSmall
		}
		return out.Write(buf[:n])
	case guest.EqualBytes(mode, modeMaskLast4):
		activeWriter = out
		return piiguard.RedactLast4(in, writeChunk)
	case guest.EqualBytes(mode, modeAudit):
		auditCount = 0
		if err := piiguard.ScanTokens(in, countToken); err != nil {
			return err
		}
		if err := out.WriteString("pii_count="); err != nil {
			return err
		}
		return out.WriteInt64(int64(auditCount))
	default:
		return guest.Err("unknown redact mode (expected strict, mask_last4, or audit)")
	}
}

// Optional zero-unsafe classic VibeDB SQL export bound to redact_pii.
//
//export vibedb_eval_bytes_batch
func exportEvalBytesBatch(inDataPtr, inOffsetsPtr, count, outDataPtr, outOffsetsPtr, outCap int32) int32 {
	return guest.RunClassicBytes("redact_pii", inDataPtr, inOffsetsPtr, count, outDataPtr, outOffsetsPtr, outCap)
}

func main() {}
