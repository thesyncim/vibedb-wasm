package guest

import (
	"encoding/binary"
	"math"
)

// inColView describes one decoded input column inside inBuf (zero-copy).
type inColView struct {
	typ       ColType
	broadcast bool
	nulls     []byte
	data      []byte // fixed-width payload OR varlen byte payload
	offs      []byte // uint32 LE offsets (for Text/Bytes/JSON/VecF32)
	vecData   []byte // float32 LE payload (for VecF32)
	vecBase   int32  // linear-memory address of vecData[0]
}

func (c *inColView) isNull(row int) bool {
	if len(c.nulls) == 0 {
		return false
	}
	if c.broadcast {
		row = 0
	}
	byteIdx := row >> 3
	if byteIdx >= len(c.nulls) {
		return false
	}
	return c.nulls[byteIdx]&(1<<uint(row&7)) != 0
}

func (c *inColView) rowIndex(row int) int {
	if c.broadcast {
		return 0
	}
	return row
}

// Row provides typed zero-copy access to the current input row.
type Row struct {
	cols   []inColView
	rowIdx int
}

// NumArgs returns the number of input columns.
func (r *Row) NumArgs() int { return len(r.cols) }

// IsNull reports whether argument col is SQL NULL for the current row.
func (r *Row) IsNull(col int) bool {
	if col < 0 || col >= len(r.cols) {
		return true
	}
	return r.cols[col].isNull(r.rowIdx)
}

// ArgI64 returns argument col as int64.
func (r *Row) ArgI64(col int) int64 {
	c := &r.cols[col]
	off := c.rowIndex(r.rowIdx) * 8
	return int64(binary.LittleEndian.Uint64(c.data[off : off+8]))
}

// ArgF64 returns argument col as float64.
func (r *Row) ArgF64(col int) float64 {
	c := &r.cols[col]
	off := c.rowIndex(r.rowIdx) * 8
	return math.Float64frombits(binary.LittleEndian.Uint64(c.data[off : off+8]))
}

// ArgF32 returns argument col as float32.
func (r *Row) ArgF32(col int) float32 {
	c := &r.cols[col]
	off := c.rowIndex(r.rowIdx) * 4
	return math.Float32frombits(binary.LittleEndian.Uint32(c.data[off : off+4]))
}

// ArgBool returns argument col as bool.
func (r *Row) ArgBool(col int) bool {
	c := &r.cols[col]
	return c.data[c.rowIndex(r.rowIdx)] != 0
}

// ArgBytes returns argument col as a zero-copy byte slice (valid for Text/Bytes/JSON).
func (r *Row) ArgBytes(col int) []byte {
	c := &r.cols[col]
	i := c.rowIndex(r.rowIdx)
	start := binary.LittleEndian.Uint32(c.offs[i*4 : i*4+4])
	end := binary.LittleEndian.Uint32(c.offs[i*4+4 : i*4+8])
	return c.data[start:end]
}

// ArgVecF32 returns argument col as a zero-copy, 16-byte-aligned F32Vec.
func (r *Row) ArgVecF32(col int) F32Vec {
	c := &r.cols[col]
	i := c.rowIndex(r.rowIdx)
	start := binary.LittleEndian.Uint32(c.offs[i*4 : i*4+4])
	end := binary.LittleEndian.Uint32(c.offs[i*4+4 : i*4+8])
	byteStart := int(start) * 4
	byteEnd := int(end) * 4
	return F32Vec{
		data:    c.vecData[byteStart:byteEnd],
		basePtr: c.vecBase + int32(byteStart),
		n:       int32(end - start),
	}
}

// Call carries both the current input Row and typed return setters for Func
// and Aggregate.Finalize.
type Call struct {
	Row
	retType   ColType
	hasNull   bool
	retI64    int64
	retF64    float64
	retF32    float32
	retBool   bool
	retWriter BytesWriter
	retBytes  []byte
	wroteW    bool
}

func (c *Call) resetResult(retType ColType, outScratch []byte) {
	c.retType = retType
	c.hasNull = false
	c.retI64 = 0
	c.retF64 = 0
	c.retF32 = 0
	c.retBool = false
	c.retBytes = nil
	c.wroteW = false
	c.retWriter.reset(outScratch)
}

// ReturnNull sets the current row's result to SQL NULL.
func (c *Call) ReturnNull() { c.hasNull = true }

// ReturnI64 sets a BIGINT result.
func (c *Call) ReturnI64(v int64) { c.retI64 = v; c.hasNull = false }

// ReturnF64 sets a DOUBLE result.
func (c *Call) ReturnF64(v float64) { c.retF64 = v; c.hasNull = false }

// ReturnF32 sets a REAL result.
func (c *Call) ReturnF32(v float32) { c.retF32 = v; c.hasNull = false }

// ReturnBool sets a BOOLEAN result.
func (c *Call) ReturnBool(v bool) { c.retBool = v; c.hasNull = false }

// ReturnBytes copies p into the output frame for TEXT/BYTEA/JSON results.
func (c *Call) ReturnBytes(p []byte) error {
	c.hasNull = false
	c.wroteW = true
	return c.retWriter.Write(p)
}

// ReturnWriter exposes the zero-alloc BytesWriter directly backed by the output frame.
func (c *Call) ReturnWriter() *BytesWriter {
	c.hasNull = false
	c.wroteW = true
	return &c.retWriter
}

// TableEmitter collects output rows emitted by a TableFunc.
// Results are buffered directly inside the output slice region without heap allocations.
const maxTVFRows = 2048

type tvfColBuf struct {
	typ     ColType
	vals    []byte
	offs    []uint32
	nulls   [maxTVFRows/8 + 1]byte
	hasNull bool
}

// TableEmitter emits 0..K multi-column output rows per input row for TableFunc.
type TableEmitter struct {
	spec     []ParamSpec
	inputRow uint32
	rowMap   []uint32
	rowCount int
	cols     [MaxOpResults]tvfColBuf
	err      error
}

func (e *TableEmitter) reset(spec []ParamSpec, scratch []byte) {
	e.spec = spec
	e.rowCount = 0
	e.err = nil
	nCols := len(spec)
	// Note: caller checks out of memory cleanly; never heap-allocate inside TinyGo hot loops.
	rowMapCap := min(maxTVFRows, len(scratch)/16)
	if cap(e.rowMap) < rowMapCap {
		e.rowMap = make([]uint32, 0, rowMapCap)
	} else {
		e.rowMap = e.rowMap[:0]
	}
	perCol := 0
	if nCols > 0 {
		perCol = len(scratch) / nCols
	}
	for i := 0; i < nCols; i++ {
		c := &e.cols[i]
		c.typ = spec[i].Type
		c.vals = scratch[i*perCol : i*perCol : (i+1)*perCol]
		c.hasNull = false
		for j := range c.nulls {
			c.nulls[j] = 0
		}
		if isVarBytesCol(c.typ) {
			if cap(c.offs) < maxTVFRows+1 {
				c.offs = make([]uint32, 1, 65)
			} else {
				c.offs = c.offs[:1]
			}
			c.offs[0] = 0
		}
	}
}

// EmitRow begins a new output row mapped to the current input row and returns
// its output row index. Populate columns via Set* before calling EmitRow again
// or returning.
func (e *TableEmitter) Emit(vals ...any) error {
	if e.err != nil {
		return e.err
	}
	if e.rowCount >= maxTVFRows {
		e.err = ErrOutputTooSmall
		return e.err
	}
	if len(vals) != len(e.spec) {
		e.err = InvalidArg("tvf emit column count mismatch")
		return e.err
	}
	r := e.rowCount
	e.rowMap = append(e.rowMap, e.inputRow)
	for i, sp := range e.spec {
		c := &e.cols[i]
		if vals[i] == nil {
			c.hasNull = true
			c.nulls[r>>3] |= 1 << uint(r&7)
			appendZeroCol(c)
			continue
		}
		switch sp.Type {
		case ColI64:
			v, ok := vals[i].(int64)
			if !ok {
				e.err = InvalidArg("tvf expected int64")
				return e.err
			}
			var tmp [8]byte
			binary.LittleEndian.PutUint64(tmp[:], uint64(v))
			if len(c.vals)+8 > cap(c.vals) {
				return ErrOutputTooSmall
			}
			c.vals = append(c.vals, tmp[:]...)
		case ColF64:
			v, ok := vals[i].(float64)
			if !ok {
				e.err = InvalidArg("tvf expected float64")
				return e.err
			}
			var tmp [8]byte
			binary.LittleEndian.PutUint64(tmp[:], math.Float64bits(v))
			if len(c.vals)+8 > cap(c.vals) {
				return ErrOutputTooSmall
			}
			c.vals = append(c.vals, tmp[:]...)
		case ColF32:
			v, ok := vals[i].(float32)
			if !ok {
				e.err = InvalidArg("tvf expected float32")
				return e.err
			}
			var tmp [4]byte
			binary.LittleEndian.PutUint32(tmp[:], math.Float32bits(v))
			if len(c.vals)+4 > cap(c.vals) {
				return ErrOutputTooSmall
			}
			c.vals = append(c.vals, tmp[:]...)
		case ColBool:
			v, ok := vals[i].(bool)
			if !ok {
				e.err = InvalidArg("tvf expected bool")
				return e.err
			}
			if len(c.vals)+1 > cap(c.vals) {
				return ErrOutputTooSmall
			}
			if v {
				c.vals = append(c.vals, 1)
			} else {
				c.vals = append(c.vals, 0)
			}
		case ColText, ColBytes, ColJSON:
			var b []byte
			switch tv := vals[i].(type) {
			case []byte:
				b = tv
			case string:
				if len(c.vals)+len(tv) > cap(c.vals) {
					return ErrOutputTooSmall
				}
				c.vals = append(c.vals, tv...)
				c.offs = append(c.offs, uint32(len(c.vals)))
				continue
			default:
				e.err = InvalidArg("tvf expected bytes or string")
				return e.err
			}
			if len(c.vals)+len(b) > cap(c.vals) {
				return ErrOutputTooSmall
			}
			c.vals = append(c.vals, b...)
			c.offs = append(c.offs, uint32(len(c.vals)))
		}
	}
	e.rowCount++
	return nil
}

// EmitBytesRow is a zero-boxing helper that emits a row directly from typed
// values (avoiding interface allocations in hot TinyGo TVFs).
func (e *TableEmitter) BeginRow() int {
	if e.rowCount >= maxTVFRows {
		e.err = ErrOutputTooSmall
		return -1
	}
	r := e.rowCount
	e.rowMap = append(e.rowMap, e.inputRow)
	e.rowCount++
	return r
}

func (e *TableEmitter) SetI64(col int, v int64) error {
	if e.err != nil {
		return e.err
	}
	c := &e.cols[col]
	if len(c.vals)+8 > cap(c.vals) {
		return ErrOutputTooSmall
	}
	n := len(c.vals)
	c.vals = c.vals[:n+8]
	binary.LittleEndian.PutUint64(c.vals[n:n+8], uint64(v))
	return nil
}

func (e *TableEmitter) SetF64(col int, v float64) error {
	if e.err != nil {
		return e.err
	}
	c := &e.cols[col]
	if len(c.vals)+8 > cap(c.vals) {
		return ErrOutputTooSmall
	}
	n := len(c.vals)
	c.vals = c.vals[:n+8]
	binary.LittleEndian.PutUint64(c.vals[n:n+8], math.Float64bits(v))
	return nil
}

func (e *TableEmitter) SetBool(col int, v bool) error {
	if e.err != nil {
		return e.err
	}
	c := &e.cols[col]
	if len(c.vals)+1 > cap(c.vals) {
		return ErrOutputTooSmall
	}
	if v {
		c.vals = append(c.vals, 1)
	} else {
		c.vals = append(c.vals, 0)
	}
	return nil
}

func (e *TableEmitter) SetBytes(col int, b []byte) error {
	if e.err != nil {
		return e.err
	}
	c := &e.cols[col]
	if len(c.vals)+len(b) > cap(c.vals) {
		return ErrOutputTooSmall
	}
	c.vals = append(c.vals, b...)
	c.offs = append(c.offs, uint32(len(c.vals)))
	return nil
}

func (e *TableEmitter) SetString(col int, s string) error {
	if e.err != nil {
		return e.err
	}
	c := &e.cols[col]
	if len(c.vals)+len(s) > cap(c.vals) {
		return ErrOutputTooSmall
	}
	c.vals = append(c.vals, s...)
	c.offs = append(c.offs, uint32(len(c.vals)))
	return nil
}

func appendZeroCol(c *tvfColBuf) {
	switch c.typ {
	case ColI64, ColF64:
		var z [8]byte
		c.vals = append(c.vals, z[:]...)
	case ColF32:
		var z [4]byte
		c.vals = append(c.vals, z[:]...)
	case ColBool:
		c.vals = append(c.vals, 0)
	case ColText, ColBytes, ColJSON:
		c.offs = append(c.offs, uint32(len(c.vals)))
	}
}

func isVarBytesCol(t ColType) bool {
	return t == ColText || t == ColBytes || t == ColJSON
}
