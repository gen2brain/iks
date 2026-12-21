package proto

import (
	"encoding/binary"
	"fmt"
	"math/bits"
)

const EvGeneric = 35

type Error struct {
	Code uint8
	Bad  uint32
}

func (e *Error) Error() string {
	return fmt.Sprintf("x11: error %d (value 0x%x)", e.Code, e.Bad)
}

var ErrLength = &Error{Code: BadLength}

type Order interface {
	binary.ByteOrder
	binary.AppendByteOrder
}

type Reader struct {
	Order Order
	b     []byte
	pos   int
	bad   bool
}

func NewReader(order Order, b []byte) *Reader {
	return &Reader{Order: order, b: b}
}

func (r *Reader) Reset(b []byte) {
	r.b, r.pos, r.bad = b, 0, false
}

func (r *Reader) Bad() bool { return r.bad }

func (r *Reader) Rest() int64 { return int64(len(r.b) - r.pos) }

func (r *Reader) Done() bool {
	return !r.bad && (len(r.b)-r.pos) < 4 && (r.pos+3)&^3 >= len(r.b)
}

func (r *Reader) take(n int64) []byte {
	if r.bad || n < 0 || n > int64(len(r.b)-r.pos) {
		r.bad = true
		return nil
	}

	p := r.b[r.pos : r.pos+int(n) : r.pos+int(n)]
	r.pos += int(n)

	return p
}

func (r *Reader) U8() uint8 {
	if p := r.take(1); p != nil {
		return p[0]
	}

	return 0
}

func (r *Reader) U16() uint16 {
	if p := r.take(2); p != nil {
		return r.Order.Uint16(p)
	}

	return 0
}

func (r *Reader) U32() uint32 {
	if p := r.take(4); p != nil {
		return r.Order.Uint32(p)
	}

	return 0
}

func (r *Reader) U64() uint64 {
	if p := r.take(8); p != nil {
		return r.Order.Uint64(p)
	}

	return 0
}

func (r *Reader) Bytes(n int64) []byte { return r.take(n) }

func (r *Reader) String(n int64) string { return string(r.take(n)) }

func (r *Reader) Skip(n int64) { r.take(n) }

func (r *Reader) Align(n int) {
	r.take(int64((r.pos+n-1)/n*n - r.pos))
}

func (r *Reader) Mark() int { return r.pos }

func (r *Reader) Limit(start int, n int64) {
	if r.bad || n < int64(r.pos-start) || n > int64(len(r.b)-start) {
		r.bad = true
		return
	}

	r.pos = start + int(n)
}

func (r *Reader) Count(n, size int64) int {
	if r.bad || n < 0 || n > r.Rest()/size {
		r.bad = true
		return 0
	}

	return int(n)
}

type Writer struct {
	Order Order
	B     []byte
	base  int
}

func NewWriter(order Order) *Writer {
	return &Writer{Order: order}
}

func (w *Writer) U8(v uint8) { w.B = append(w.B, v) }

func (w *Writer) U16(v uint16) { w.B = w.Order.AppendUint16(w.B, v) }

func (w *Writer) U32(v uint32) { w.B = w.Order.AppendUint32(w.B, v) }

func (w *Writer) U64(v uint64) { w.B = w.Order.AppendUint64(w.B, v) }

func (w *Writer) Bool(v bool) {
	if v {
		w.B = append(w.B, 1)
	} else {
		w.B = append(w.B, 0)
	}
}

func (w *Writer) Bytes(p []byte) { w.B = append(w.B, p...) }

func (w *Writer) String(s string) { w.B = append(w.B, s...) }

func (w *Writer) Zero(n int) {
	for range n {
		w.B = append(w.B, 0)
	}
}

func (w *Writer) Align(n int) {
	w.Zero((len(w.B)-w.base+n-1)/n*n - (len(w.B) - w.base))
}

func (w *Writer) Begin() int {
	w.base = len(w.B)
	return w.base
}

func (w *Writer) BeginRequest(opcode, data uint8) int {
	start := w.Begin()
	w.B = append(w.B, opcode, data, 0, 0)

	return start
}

func (w *Writer) EndRequest(start int) {
	w.Align(4)

	words := (len(w.B) - start) / 4
	if words <= 0xffff {
		w.Order.PutUint16(w.B[start+2:], uint16(words))
		return
	}

	w.B = append(w.B, 0, 0, 0, 0)
	copy(w.B[start+8:], w.B[start+4:])
	w.Order.PutUint32(w.B[start+4:], uint32(words+1))
}

func (w *Writer) BeginReply(data uint8, seq uint16) int {
	start := w.Begin()
	w.B = append(w.B, 1, data)
	w.U16(seq)
	w.U32(0)

	return start
}

func (w *Writer) EndReply(start int) {
	w.Align(4)

	if n := len(w.B) - start; n < 32 {
		w.Zero(32 - n)
	}

	w.Order.PutUint32(w.B[start+4:], uint32((len(w.B)-start-32)/4))
}

func (w *Writer) BeginEvent(code, data uint8, seq uint16) int {
	start := w.Begin()
	w.B = append(w.B, code, data)
	w.U16(seq)

	return start
}

func (w *Writer) BeginEventRaw(code uint8) int {
	start := w.Begin()
	w.B = append(w.B, code)

	return start
}

func (w *Writer) EndEvent(start int) {
	if n := len(w.B) - start; n < 32 {
		w.Zero(32 - n)
	}
}

func (w *Writer) BeginGeneric(extension uint8, kind, seq uint16) int {
	start := w.Begin()
	w.B = append(w.B, EvGeneric, extension)
	w.U16(seq)
	w.U32(0)
	w.U16(kind)

	return start
}

func (w *Writer) EndGeneric(start int) {
	w.Align(4)
	w.EndEvent(start)
	w.Order.PutUint32(w.B[start+4:], uint32((len(w.B)-start-32)/4))
}

func (w *Writer) PutU16(at int, v uint16) {
	w.Order.PutUint16(w.B[at:], v)
}

func popcount(v uint32) int64 { return int64(bits.OnesCount32(v)) }

func (e *Error) Encode(w *Writer, seq uint16, major uint8, minor uint16) {
	w.Begin()
	w.B = append(w.B, 0, e.Code)
	w.U16(seq)
	w.U32(e.Bad)
	w.U16(minor)
	w.U8(major)
	w.Zero(21)
}

type Request interface {
	Opcode() uint8
	Encode(w *Writer)
	Decode(r *Reader, data uint8)
}

type Reply interface {
	Encode(w *Writer, seq uint16)
	Decode(r *Reader)
}

type Event interface {
	Code() uint8
	Encode(w *Writer, seq uint16)
	Decode(r *Reader)
}
