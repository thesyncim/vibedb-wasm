//go:build !nowasm

package wasmext

import (
	"context"
	"encoding/binary"
	"errors"

	"github.com/tetratelabs/wazero/api"
)

type hostCapDispatch struct {
	caps map[string]func(ctx context.Context, req, dst []byte) (int, error)
}

func newHostCapDispatch(caps []HostCap) *hostCapDispatch {
	m := make(map[string]func(ctx context.Context, req, dst []byte) (int, error), len(caps))
	for _, c := range caps {
		if c.Name != "" && c.Fn != nil {
			m[c.Name] = c.Fn
		}
	}
	return &hostCapDispatch{caps: m}
}

func writeHostCapErr(dst []byte, msg string) {
	if len(dst) < 4 {
		return
	}
	n := len(msg)
	if 4+n > len(dst) {
		n = len(dst) - 4
	}
	binary.LittleEndian.PutUint32(dst[0:4], uint32(n))
	copy(dst[4:4+n], msg[:n])
}

func encodeStatus(code int32) uint64 {
	return uint64(uint32(code))
}

// call implements vibedb.vibedb_host_call(namePtr, nameLen, reqPtr, reqLen, respPtr, respCap) -> i32.
func (d *hostCapDispatch) call(ctx context.Context, mod api.Module, stack []uint64) {
	namePtr := uint32(stack[0])
	nameLen := uint32(stack[1])
	reqPtr := uint32(stack[2])
	reqLen := uint32(stack[3])
	respPtr := uint32(stack[4])
	respCap := uint32(stack[5])

	mem := mod.Memory()
	if mem == nil {
		stack[0] = encodeStatus(GuestErrInvalidArg)
		return
	}
	nameBytes, ok := mem.Read(namePtr, nameLen)
	if !ok {
		stack[0] = encodeStatus(GuestErrInvalidArg)
		return
	}
	var reqBytes []byte
	if reqLen > 0 {
		reqBytes, ok = mem.Read(reqPtr, reqLen)
		if !ok {
			stack[0] = encodeStatus(GuestErrInvalidArg)
			return
		}
	}
	var respBytes []byte
	if respCap > 0 {
		respBytes, ok = mem.Read(respPtr, respCap)
		if !ok {
			stack[0] = encodeStatus(GuestErrInvalidArg)
			return
		}
	}

	// Go compiler avoids allocating when indexing a map with string([]byte).
	fn, found := d.caps[string(nameBytes)]
	if !found {
		writeHostCapErr(respBytes, "unknown host capability")
		stack[0] = encodeStatus(GuestErrInvalidArg)
		return
	}

	n, err := fn(ctx, reqBytes, respBytes)
	if err != nil {
		if errors.Is(err, ErrOutputBufferTooSmall) {
			stack[0] = encodeStatus(GuestErrOutputTooSmall)
			return
		}
		writeHostCapErr(respBytes, err.Error())
		stack[0] = encodeStatus(GuestErrFault)
		return
	}
	if n < 0 || uint64(n) > uint64(respCap) {
		writeHostCapErr(respBytes, "host capability returned invalid length")
		stack[0] = encodeStatus(GuestErrFault)
		return
	}
	stack[0] = uint64(uint32(n))
}
