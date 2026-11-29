// Package body is an encoded request body: an immutable list of segments, each the bytes of a buffer
// as they are, a lazy base64 encoding of them, or a span of an io.ReaderAt (a body the caller keeps on
// disk), read any number of times, concurrently, without copying the buffers or holding an encoded copy.
//
// A codec that writes a file into a JSON body as base64 (multipart in, Gemini inlineData out) makes the
// JSON around the file one segment each and the file one Base64 segment: the body's bytes are the JSON
// and the file's encoding, made while the body is read, a few bytes at a time, into the reader's buffer.
// Nothing is allocated per read and nothing is held between reads beyond the reader's position.
//
// A span of an io.ReaderAt (At) is read from it at the reader's position, straight into the buffer Read is
// given (WriteTo goes through a pooled scratch buffer): a body patched from a file holds only the bytes
// the patch changed.
//
// Ownership: a Body aliases the buffers and readers it was made of and never writes them. They must stay
// unchanged (and a reader readable) while any reader of the body is in use: for a request, until its HTTP
// exchange is over, including any replay through GetBody (a redirect, a retry, a signer reading the body
// to hash it).
package body

import (
	"encoding/base64"
	"errors"
	"io"
	"net/http"
	"sync"
)

type kind uint8

const (
	kindRaw kind = iota // the bytes as they are
	kindStd             // base64.StdEncoding of the bytes, padded
	kindURL             // base64.URLEncoding of the bytes, padded
	kindAt              // a span of an io.ReaderAt
)

// Segment is one piece of a body: a buffer's bytes as they are (Raw), their base64 encoding made while
// read (Base64, Base64URL), or a span of an io.ReaderAt (At). The buffer is not copied.
type Segment struct {
	b []byte
	// how is how b is read, nil for its bytes as they are: one of the shared base64 markers, or the span
	// of an At segment (a pointer, so that a segment stays three words: a body's segment list is copied)
	how *span
}

// span is how a segment reads: a base64 encoding of b (src nil), or the bytes [off, off+n) of src.
type span struct {
	kind   kind
	src    io.ReaderAt
	off, n int64
}

// The markers of the base64 segments.
var stdSpan, urlSpan = &span{kind: kindStd}, &span{kind: kindURL}

// kind is how the segment reads.
func (s *Segment) kind() kind {
	if s.how == nil {
		return kindRaw
	}
	return s.how.kind
}

// Raw is the segment of b's bytes as they are.
func Raw(b []byte) Segment { return Segment{b: b} }

// Base64 is the segment of src's standard base64 encoding (RFC 4648 §4, padded): the bytes
// base64.StdEncoding.EncodeToString(src) would make, made while read. A Base64 segment pads on its own:
// two of them back to back read as two encodings, as two fields encoded separately do.
func Base64(src []byte) Segment { return Segment{b: src, how: stdSpan} }

// Base64URL is the segment of src's URL-safe base64 encoding (RFC 4648 §5, padded:
// base64.URLEncoding), made while read.
func Base64URL(src []byte) Segment { return Segment{b: src, how: urlSpan} }

// At is the segment of the n bytes of src from off, read from src each time the segment is read (src's
// ReadAt may be called concurrently, as io.ReaderAt allows). A src that has fewer bytes there makes the
// read fail with io.ErrUnexpectedEOF.
func At(src io.ReaderAt, off, n int64) Segment {
	if n <= 0 {
		return Segment{}
	}
	return Segment{how: &span{kind: kindAt, src: src, off: off, n: n}}
}

// Len is the number of bytes the segment reads as.
func (s Segment) Len() int64 {
	switch s.kind() {
	case kindRaw:
		return int64(len(s.b))
	case kindAt:
		return s.how.n
	}
	return int64(len(s.b)+2) / 3 * 4
}

func (s Segment) encoding() *base64.Encoding {
	if s.how == urlSpan {
		return base64.URLEncoding
	}
	return base64.StdEncoding
}

// Body is an encoded body: a sequence of segments, immutable once made. Every reader reads the same
// bytes from the start; any number of readers may read it at once. The zero Body is empty. A Body is a
// small value: copying it copies no bytes.
type Body struct {
	// first is the first segment and rest the others, so that a body of one buffer (Bytes) allocates
	// nothing; no segment is empty, so first is empty only for the empty body.
	first Segment
	rest  []Segment
	n     int64
}

// empty reports whether s has no bytes.
func (s Segment) empty() bool { return s.Len() == 0 }

// Bytes is the body of b's bytes, one segment; b is not copied.
func Bytes(b []byte) Body {
	if len(b) == 0 {
		return Body{}
	}
	return Body{first: Raw(b), n: int64(len(b))}
}

// New is the body of the segments, in order. It takes segs: the slice is kept (empty segments are
// dropped from it, in place), so the caller must not use it after. The segments' buffers are not
// copied.
func New(segs ...Segment) Body {
	var b Body
	k := 0
	for _, s := range segs {
		if n := s.Len(); n > 0 {
			segs[k] = s
			k++
			b.n += n
		}
	}
	if k == 0 {
		return Body{}
	}
	b.first = segs[0]
	if k > 1 {
		b.rest = segs[1:k]
	}
	return b
}

// Len is the body's length in bytes, exact: the sum of its byte segments' lengths and of its base64
// segments' encoded lengths.
func (b Body) Len() int64 { return b.n }

// count is the number of segments.
func (b Body) count() int {
	if b.first.empty() {
		return 0
	}
	return 1 + len(b.rest)
}

// seg is segment i.
func (b *Body) seg(i int) *Segment {
	if i == 0 {
		return &b.first
	}
	return &b.rest[i-1]
}

// Reader is a reader of the body from its start, independent of every other.
func (b Body) Reader() *Reader { return &Reader{b: b} }

// WriteTo writes the body to w: byte segments as they are, base64 segments encoded through a pooled
// scratch buffer. A write that reports fewer bytes than given without an error stops it with
// io.ErrShortWrite. The count is the bytes w took, exactly.
func (b Body) WriteTo(w io.Writer) (int64, error) {
	r := Reader{b: b}
	return r.WriteTo(w)
}

// AppendTo appends the body to dst, growing it at most once, and returns it: one copy, for a codec or a
// test that needs the body contiguous. It fails only where an At segment's reader does.
func (b Body) AppendTo(dst []byte) ([]byte, error) {
	if free := cap(dst) - len(dst); int64(free) < b.n {
		grown := make([]byte, len(dst), int64(len(dst))+b.n)
		copy(grown, dst)
		dst = grown
	}
	for i := range b.count() {
		s := b.seg(i)
		l := len(dst)
		dst = dst[:l+int(s.Len())]
		switch s.kind() {
		case kindRaw:
			copy(dst[l:], s.b)
		case kindAt:
			if _, err := s.read(dst[l:], 0); err != nil {
				return dst[:l], err
			}
		default:
			s.encoding().Encode(dst[l:], s.b)
		}
	}
	return dst, nil
}

// Flat is the body's bytes, contiguous: the buffer itself for a body of one byte segment (Bytes), not
// copied, so it must not be changed; otherwise one copy (AppendTo). For a codec that wraps another's
// encoding (a JSON body re-framed for another path), and for tests: it takes the bodies codecs make, of
// bytes and base64 segments only. A body with an At segment (a request patched from a file) is never
// made contiguous by accident: Flat panics on one without reading it, and AppendTo or a Reader reads it
// when that is meant.
func (b Body) Flat() []byte {
	if len(b.rest) == 0 && b.first.how == nil {
		return b.first.b
	}
	for i := range b.count() {
		if b.seg(i).kind() == kindAt {
			panic("body: Flat of a body with an At segment (read it with AppendTo or a Reader)")
		}
	}
	out, _ := b.AppendTo(nil) // no At segment: nothing to fail
	return out
}

// SetBody makes the body r's: Body a new Reader, GetBody one more for each call (a redirect, a retry, a
// signer hashing the body), ContentLength the body's length; the empty body is http.NoBody.
func (b Body) SetBody(r *http.Request) {
	r.ContentLength = b.n
	if b.n == 0 {
		r.Body = http.NoBody
		r.GetBody = func() (io.ReadCloser, error) { return http.NoBody, nil }
		return
	}
	r.Body = b.Reader()
	r.GetBody = func() (io.ReadCloser, error) { return b.Reader(), nil }
}

// Reader reads a body from its start. Its state is its position: which segment, and how far into it;
// a base64 segment is encoded straight into the buffer Read is given, from the source bytes at the
// position (a quantum cut by the end of the buffer is encoded into four bytes on the stack and the part
// that fits copied), so a Read allocates nothing and nothing is carried between reads.
type Reader struct {
	b   Body
	i   int   // the segment being read
	off int64 // bytes of segment i read
}

// Read reads up to len(p) bytes. A zero-length p reads nothing and returns 0, nil, at the end too; at
// the end of the body, Read returns 0, io.EOF. An At segment's failed read is returned with the bytes
// read before it, and the reader stays where it failed.
func (r *Reader) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	n := 0
	count := r.b.count()
	for n < len(p) && r.i < count {
		s := r.b.seg(r.i)
		k, err := s.read(p[n:], r.off)
		n += k
		r.off += int64(k)
		if r.off == s.Len() {
			r.i, r.off = r.i+1, 0
		}
		if err != nil {
			return n, err
		}
	}
	if n == 0 {
		return 0, io.EOF
	}
	return n, nil
}

// Close does nothing: a Reader serves as an *http.Request's Body.
func (r *Reader) Close() error { return nil }

// Len is the number of bytes left to read.
func (r *Reader) Len() int64 {
	left := r.b.n
	for i := range r.i {
		left -= r.b.seg(i).Len()
	}
	return left - r.off
}

// scratchSize is the size of the buffer WriteTo encodes base64 into: a multiple of 4.
const scratchSize = 32 << 10

var scratch = sync.Pool{New: func() any { return new([scratchSize]byte) }}

// WriteTo writes what is left of the body to w (io.Copy uses it): byte segments are written as they are,
// base64 segments are encoded into a pooled scratch buffer and written from it. A write that reports
// fewer bytes than given without an error stops it with io.ErrShortWrite; the count is the bytes w took,
// and the reader stands after them.
func (r *Reader) WriteTo(w io.Writer) (int64, error) {
	var total int64
	var buf *[scratchSize]byte
	defer func() {
		if buf != nil {
			scratch.Put(buf)
		}
	}()
	count := r.b.count()
	for r.i < count {
		s := r.b.seg(r.i)
		var chunk []byte
		if s.how == nil {
			chunk = s.b[r.off:]
		} else {
			if buf == nil {
				buf = scratch.Get().(*[scratchSize]byte)
			}
			k, err := s.read(buf[:], r.off)
			if err != nil {
				return total, err
			}
			chunk = buf[:k]
		}
		k, err := w.Write(chunk)
		if k < 0 || k > len(chunk) {
			k = 0
			if err == nil {
				err = errInvalidWrite
			}
		}
		total += int64(k)
		r.off += int64(k)
		if r.off == s.Len() {
			r.i, r.off = r.i+1, 0
		}
		if err != nil {
			return total, err
		}
		if k < len(chunk) {
			return total, io.ErrShortWrite
		}
	}
	return total, nil
}

// errInvalidWrite is a writer's count outside 0..len(p).
var errInvalidWrite = errors.New("body: invalid write result")

// read reads the segment from off into p and returns how many bytes it read: as many as p holds, or the
// rest of the segment. Only an At segment's read can fail.
func (s *Segment) read(p []byte, off int64) (int, error) {
	switch s.kind() {
	case kindRaw:
		return copy(p, s.b[off:]), nil
	case kindAt:
		want := min(int64(len(p)), s.how.n-off)
		k, err := s.how.src.ReadAt(p[:want], s.how.off+off)
		if int64(k) == want {
			return k, nil
		}
		if err == nil || err == io.EOF {
			err = io.ErrUnexpectedEOF
		}
		return k, err
	}
	return s.encode(p, int(off)), nil
}

// encode writes the base64 segment's encoding from off into p and returns how many bytes it wrote.
func (s *Segment) encode(p []byte, off int) int {
	enc := s.encoding()
	src := s.b
	q, in := off/4, off%4 // the quantum off is in, and how far into it
	n := 0
	if in != 0 {
		// the rest of a quantum a previous read cut
		var t [4]byte
		enc.Encode(t[:], src[q*3:min(q*3+3, len(src))])
		n = copy(p, t[in:])
		if in+n < 4 {
			return n
		}
		q++
	}
	// whole quanta, encoded straight into p: as many groups of 3 as p has room for 4 bytes of, or the
	// rest of the source (its last group padded) where p has room for all of it
	at := q * 3
	room := (len(p) - n) / 4
	take := len(src) - at
	if take > room*3 {
		take = room * 3
	}
	if take > 0 {
		enc.Encode(p[n:], src[at:at+take])
		n += (take + 2) / 3 * 4
		at += take
	}
	if at < len(src) && n < len(p) {
		// a quantum p has room for only part of
		var t [4]byte
		enc.Encode(t[:], src[at:min(at+3, len(src))])
		n += copy(p[n:], t[:])
	}
	return n
}
