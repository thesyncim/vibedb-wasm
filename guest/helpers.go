package guest

import (
	"encoding/binary"
	"math"
)

// F32Vec is a zero-copy view over a float32 vector inside the guest arena.
// Passing F32Vec to SimdDotF32, SimdCosineF32, or SimdL2F32 executes native
// host NEON/AVX2 SIMD directly over linear memory with zero copies and zero unsafe.
type F32Vec struct {
	data    []byte
	basePtr int32
	n       int32
}

// Len returns the number of float32 elements in v.
func (v F32Vec) Len() int { return int(v.n) }

// At returns element i of v (or 0 if out of range).
func (v F32Vec) At(i int) float32 {
	if i < 0 || i >= int(v.n) {
		return 0
	}
	off := i * 4
	return math.Float32frombits(binary.LittleEndian.Uint32(v.data[off : off+4]))
}

// SimdDotF32 computes the dot product of a and b using host hardware SIMD.
func SimdDotF32(a, b F32Vec) float32 {
	if a.n != b.n || a.n <= 0 {
		return 0
	}
	return hostSimdDotF32(a.basePtr, b.basePtr, a.n)
}

// SimdCosineF32 computes cosine similarity of a and b using host hardware SIMD.
func SimdCosineF32(a, b F32Vec) float32 {
	if a.n != b.n || a.n <= 0 {
		return 0
	}
	return hostSimdCosineF32(a.basePtr, b.basePtr, a.n)
}

// SimdL2F32 computes squared L2 distance between a and b using host hardware SIMD.
func SimdL2F32(a, b F32Vec) float32 {
	if a.n != b.n || a.n <= 0 {
		return 0
	}
	return hostSimdL2F32(a.basePtr, b.basePtr, a.n)
}

// BytesWriter appends transformed bytes directly into the output batch frame
// with zero heap allocations.
type BytesWriter struct {
	buf []byte
	pos int
}

func (w *BytesWriter) reset(buf []byte) {
	w.buf = buf
	w.pos = 0
}

// Len returns bytes written so far for the current row.
func (w *BytesWriter) Len() int { return w.pos }

// Remaining returns free byte capacity left for the current row.
func (w *BytesWriter) Remaining() int { return len(w.buf) - w.pos }

// Write appends p to w, returning ErrOutputTooSmall if insufficient space remains.
func (w *BytesWriter) Write(p []byte) error {
	if len(p) > len(w.buf)-w.pos {
		return ErrOutputTooSmall
	}
	copy(w.buf[w.pos:], p)
	w.pos += len(p)
	return nil
}

// WriteByte appends one byte to w.
func (w *BytesWriter) WriteByte(b byte) error {
	if w.pos >= len(w.buf) {
		return ErrOutputTooSmall
	}
	w.buf[w.pos] = b
	w.pos++
	return nil
}

// WriteString appends s to w without allocating.
func (w *BytesWriter) WriteString(s string) error {
	if len(s) > len(w.buf)-w.pos {
		return ErrOutputTooSmall
	}
	copy(w.buf[w.pos:], s)
	w.pos += len(s)
	return nil
}

var (
	writeIntBuf  [24]byte
	writeFracBuf [6]byte
)

// WriteInt64 formats v in base 10 directly into w with zero allocations.
func (w *BytesWriter) WriteInt64(v int64) error {
	i := len(writeIntBuf)
	neg := v < 0
	var u uint64
	if neg {
		u = uint64(-v)
	} else {
		u = uint64(v)
	}
	if u == 0 {
		i--
		writeIntBuf[i] = '0'
	} else {
		for u > 0 {
			i--
			writeIntBuf[i] = byte('0' + u%10)
			u /= 10
		}
	}
	if neg {
		i--
		writeIntBuf[i] = '-'
	}
	return w.Write(writeIntBuf[i:])
}

// WriteF64Fixed formats v with prec decimal digits (0..6) without fmt/strconv.
func (w *BytesWriter) WriteF64Fixed(v float64, prec int) error {
	if math.IsNaN(v) {
		return w.WriteString("null")
	}
	if math.IsInf(v, 0) {
		return w.WriteString("null")
	}
	if prec < 0 {
		prec = 0
	}
	if prec > 6 {
		prec = 6
	}
	if v < 0 {
		if err := w.WriteByte('-'); err != nil {
			return err
		}
		v = -v
	}
	scale := 1.0
	for i := 0; i < prec; i++ {
		scale *= 10
	}
	rounded := uint64(v*scale + 0.5)
	intPart := rounded / uint64(scale)
	fracPart := rounded % uint64(scale)
	if err := w.WriteInt64(int64(intPart)); err != nil {
		return err
	}
	if prec == 0 {
		return nil
	}
	if err := w.WriteByte('.'); err != nil {
		return err
	}
	for i := prec - 1; i >= 0; i-- {
		writeFracBuf[i] = byte('0' + fracPart%10)
		fracPart /= 10
	}
	return w.Write(writeFracBuf[:prec])
}

// HostCall invokes a named host capability registered via wasmext.Config.HostCaps.
// It uses the reserved top 16 KiB HostCall region of arena so calling back into
// the host inside a batch loop never disturbs active input or output frames.
func HostCall(capName string, req, dst []byte) (int, error) {
	regionStart := BatchArenaCap
	nameOff := regionStart
	if len(capName) > HostCallRegionBytes/4 {
		return 0, InvalidArg("capability name too long")
	}
	copy(arena[nameOff:], capName)
	reqOff := alignUp(nameOff+len(capName), 8)
	if reqOff+len(req) > len(arena) {
		return 0, ErrOutputTooSmall
	}
	respOff := alignUp(reqOff+len(req), 8)
	respCap := len(arena) - respOff
	if respOff >= len(arena) || respCap <= 0 {
		return 0, ErrOutputTooSmall
	}
	if len(dst) > 0 && len(dst) < respCap {
		respCap = len(dst)
	}
	if len(req) > 0 {
		copy(arena[reqOff:], req)
	}
	n := hostCapCall(
		arenaBase+int32(nameOff), int32(len(capName)),
		arenaBase+int32(reqOff), int32(len(req)),
		arenaBase+int32(respOff), int32(respCap),
	)
	if n == ErrCodeOutputTooSmall {
		return 0, ErrOutputTooSmall
	}
	if n < 0 {
		msg := readErrPayload(arena[respOff : respOff+respCap])
		if msg == "" {
			msg = "host capability error"
		}
		return 0, &Error{Code: n, Msg: msg}
	}
	if int(n) > len(dst) {
		return 0, ErrOutputTooSmall
	}
	if n > 0 {
		copy(dst[:n], arena[respOff:respOff+int(n)])
	}
	return int(n), nil
}

// EqualBytes compares two byte slices without allocating (unlike bytes.Equal in
// TinyGo 0.41.x, which lowers string(a)==string(b) through runtime.alloc).
func EqualBytes(a, b []byte) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func readErrPayload(buf []byte) string {
	if len(buf) < 4 {
		return ""
	}
	n := int(binary.LittleEndian.Uint32(buf[0:4]))
	if n <= 0 || 4+n > len(buf) {
		return ""
	}
	return string(buf[4 : 4+n])
}

func writeErrPayload(dst []byte, msg string) {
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
